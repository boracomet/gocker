package mail

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/mail"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Row states. A mail is marked before it is handed to the server, so after a crash Gocker knows
// it may have gone out already and repeats it only once.
const (
	statusQueued    = "queued"
	statusSending   = "sending"
	statusRecovered = "recovered" // was being sent when Gocker stopped: one more chance
	statusResending = "resending"
	statusSent      = "sent"
	statusFailed    = "failed"
)

const (
	keepRows      = 30 * 24 * time.Hour
	maxWaiting    = 1000 // a runaway source must not fill the disk
	maxPerAddress = 50   // one recipient must not push out everybody else's mail
	idleWait      = time.Hour
)

// retryDelays are the pauses after a failed attempt; after the last one the mail has failed.
var retryDelays = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 6 * time.Hour}

var errNotConfigured = core.Unavailable("mail_not_configured", core.T(
	"Mail is not set up yet. Add a mail account under Mail and alerts.",
	"E-posta henüz ayarlanmadı. E-posta ve bildirimler bölümünden bir e-posta hesabı ekleyin."))

var errTooLate = errors.New("the mail waited longer than it makes sense")

// failure is what outbox.last_error holds, so the panel can show it in the reader's language.
type failure struct {
	Text   core.Text `json:"text"`
	Detail string    `json:"detail,omitempty"`
}

func (f failure) encode() string {
	b, _ := json.Marshal(f) // strings only: cannot fail
	return string(b)
}

func decodeFailure(raw, locale string) string {
	var f failure
	if raw == "" || json.Unmarshal([]byte(raw), &f) != nil {
		return ""
	}
	if f.Detail == "" {
		return f.Text.In(locale)
	}
	return f.Text.In(locale) + " (" + f.Detail + ")"
}

func bodyScope(id string) string { return "outbox:" + id + ":body_enc" }

// Send queues one mail; Run delivers it.
func (s *Service) Send(ctx context.Context, m core.Mail) error {
	if !s.Configured() {
		return errNotConfigured
	}
	l := letter{Locale: m.Locale, Subject: m.Subject.In(m.Locale), Heading: m.Heading.In(m.Locale),
		Body: m.Body.In(m.Locale), Button: m.Button.In(m.Locale), Link: m.Link, Until: m.Until}
	if !ValidAddress(m.To) || l.Subject == "" || strings.ContainsAny(l.Subject+l.Heading+l.Button+l.Link, "\r\n\x00") {
		return core.Bad("to", "bad_mail", core.T("This mail cannot be sent. Check the address.", "Bu ileti gönderilemiyor. Adresi kontrol edin.")).With(errHeader)
	}
	var waiting, same int
	if err := s.store.DB.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE to_addr = ? COLLATE NOCASE) FROM outbox WHERE status IN (?,?)`,
		m.To, statusQueued, statusRecovered).Scan(&waiting, &same); err != nil {
		return err
	}
	if waiting >= maxWaiting || same >= maxPerAddress {
		return core.Unavailable("outbox_full", core.T("Too many mails are waiting. Fix the mail account first.", "Bekleyen çok fazla ileti var. Önce e-posta hesabını düzeltin."))
	}
	raw, err := json.Marshal(l)
	if err != nil {
		return err
	}
	id, now := core.NewID("mail"), s.now().UnixMilli()
	_, err = s.store.DB.ExecContext(ctx, `INSERT INTO outbox (id, to_addr, subject, body_enc, status, next_at, created_at) VALUES (?,?,?,?,?,?,?)`,
		id, m.To, l.Subject, s.store.Box.Seal(bodyScope(id), string(raw)), statusQueued, now, now)
	if err != nil {
		return err
	}
	s.wakeUp()
	return nil
}

// Run delivers queued mails, one at a time, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	if err := s.recover(ctx); err != nil {
		slog.Error("mail outbox could not be recovered", "err", err)
	}
	var purged time.Time
	for ctx.Err() == nil {
		if s.now().Sub(purged) >= idleWait {
			if err := s.purge(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("old mails could not be removed", "err", err)
			}
			purged = s.now()
		}
		wait, err := s.step(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("mail outbox", "err", err)
			wait = 30 * time.Second
		}
		if wait <= 0 {
			continue
		}
		timer := time.NewTimer(min(wait, idleWait))
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

// recover handles mails that were on their way when Gocker stopped.
func (s *Service) recover(ctx context.Context) error {
	unsure := failure{Text: core.T("Gocker stopped twice while sending this mail, so it may already have arrived. Send it again only if it did not.",
		"Gocker bu iletiyi gönderirken iki kez durdu, ileti ulaşmış olabilir. Yalnızca ulaşmadıysa yeniden gönderin.")}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE outbox SET status=?, last_error=? WHERE status=?`, statusFailed, unsure.encode(), statusResending); err != nil {
		return err
	}
	_, err := s.store.DB.ExecContext(ctx, `UPDATE outbox SET status=?, next_at=? WHERE status=?`, statusRecovered, s.now().UnixMilli(), statusSending)
	return err
}

// purge deletes old rows, waiting ones too: they hold links, and nobody wants months of old mail to leave on
// the day mail is turned on again.
func (s *Service) purge(ctx context.Context) error {
	old := s.now().Add(-keepRows).UnixMilli()
	_, err := s.store.DB.ExecContext(ctx, `DELETE FROM outbox WHERE (status=? AND sent_at<?) OR (status IN (?,?,?) AND created_at<?)`,
		statusSent, old, statusFailed, statusQueued, statusRecovered, old)
	return err
}

type row struct {
	id, to, sealed, status string
	attempts               int
	nextAt, createdAt      int64
}

// step delivers the mail that is due, if there is one, and says how long to sleep.
func (s *Service) step(ctx context.Context) (time.Duration, error) {
	settings := s.cfg.Load()
	c := *settings
	if !c.ready() {
		return idleWait, nil
	}
	if wait := s.hold.left(s.now()); wait > 0 {
		return wait, nil
	}
	var r row
	err := s.store.DB.QueryRowContext(ctx, `SELECT id, to_addr, body_enc, status, attempts, next_at, created_at FROM outbox WHERE status IN (?,?) ORDER BY next_at, created_at LIMIT 1`,
		statusQueued, statusRecovered).Scan(&r.id, &r.to, &r.sealed, &r.status, &r.attempts, &r.nextAt, &r.createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return idleWait, nil
	}
	if err != nil {
		return 0, err
	}
	if wait := time.UnixMilli(r.nextAt).Sub(s.now()); wait > 0 {
		return wait, nil
	}
	claimed := statusSending
	if r.status == statusRecovered {
		claimed = statusResending
	}
	res, err := s.store.DB.ExecContext(ctx, `UPDATE outbox SET status=?, attempts=attempts+1 WHERE id=? AND status=?`, claimed, r.id, r.status)
	if err != nil {
		return 0, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return 0, err
	}
	password, maybeSent, sendErr := s.deliver(ctx, c, r)

	// The outcome must be written even when Gocker is shutting down.
	done := context.WithoutCancel(ctx)
	update := func(query string, args ...any) (time.Duration, error) {
		_, err := s.store.DB.ExecContext(done, `UPDATE outbox SET `+query+` WHERE id=? AND status=?`, append(args, r.id, claimed)...)
		return 0, err
	}
	now := s.now()
	switch {
	case sendErr == nil:
		s.hold.release()
		// The body may hold a password reset link: erase it as soon as it is not needed.
		return update(`status=?, sent_at=?, body_enc='', last_error=''`, statusSent, now.UnixMilli())
	case errors.Is(sendErr, errTooLate):
		return update(`status=?, attempts=attempts-1, last_error=?`, statusFailed, failure{Text: explain(sendErr, c)}.encode())
	case ctx.Err() != nil && maybeSent:
		return 0, nil // left as it is; recover deals with it on the next start
	case ctx.Err() != nil:
		return update(`status=?, attempts=attempts-1`, r.status)
	case maybeSent && claimed == statusResending:
		return update(`status=?, last_error=?`, statusFailed, failure{Text: core.T(
			"The server took this mail twice without confirming it, so it may already have arrived. Send it again only if it did not.",
			"Sunucu bu iletiyi iki kez aldı ama onaylamadı, ileti ulaşmış olabilir. Yalnızca ulaşmadıysa yeniden gönderin.")}.encode())
	}
	why := failure{Text: explain(sendErr, c), Detail: detail(sendErr, c.Username, password)}
	if maybeSent {
		// Like after a crash: the mail may have arrived, so there is only one more chance.
		return update(`status=?, last_error=?, next_at=?`, statusRecovered, why.encode(), now.Add(retryDelays[0]).UnixMilli())
	}
	if aboutAccount(sendErr) {
		// The mail keeps its tries and waits until the account works again, but not beyond its Until.
		next := now.Add(backoff(now.Sub(time.UnixMilli(r.createdAt))))
		if s.cfg.Load() != settings {
			next = now // new settings were saved in the meantime
		} else if refused(sendErr) {
			next = s.hold.start(now, why.Text)
		}
		return update(`status=?, attempts=attempts-1, last_error=?, next_at=?`, r.status, why.encode(), next.UnixMilli())
	}
	s.hold.release()
	attempt := r.attempts + 1
	if permanent(sendErr) || attempt > len(retryDelays) {
		return update(`status=?, last_error=?`, statusFailed, why.encode())
	}
	return update(`status=?, last_error=?, next_at=?`, r.status, why.encode(), now.Add(retryDelays[attempt-1]).UnixMilli())
}

// deliver opens the sealed mail and hands it to the server. It also returns the password it
// used, so that it can be removed from the server's answer.
func (s *Service) deliver(ctx context.Context, c config, r row) (password string, maybeSent bool, err error) {
	raw, err := s.store.Box.Open(bodyScope(r.id), r.sealed)
	if err != nil {
		return "", false, err
	}
	var l letter
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		return "", false, err
	}
	if l.Until > 0 && s.now().UnixMilli() >= l.Until {
		return "", false, errTooLate
	}
	if password, err = s.password(c); err != nil {
		return "", false, accountError{err}
	}
	// Every attempt has the same Message-ID and date, so receivers can recognise a copy and see how old it is.
	msg, err := s.compose(c, r.to, l, r.id, time.UnixMilli(r.createdAt))
	if err != nil {
		return password, false, err
	}
	maybeSent, err = s.transmit(ctx, c, password, r.to, msg, s.queue)
	return password, maybeSent, err
}

func (s *Service) password(c config) (string, error) {
	if c.PasswordEnc == "" {
		return "", nil
	}
	return s.store.Box.Open(passwordScope, c.PasswordEnc)
}

func (s *Service) compose(c config, to string, l letter, id string, at time.Time) ([]byte, error) {
	panel := ""
	if s.panelURL != nil {
		panel = s.panelURL()
	}
	text, html, err := render(l, panel, s.machine)
	if err != nil {
		return nil, err
	}
	name := c.FromName
	if name == "" {
		name = "Gocker"
	}
	return build(mail.Address{Name: name, Address: c.FromAddress}, to, l.Subject, text, html, id, at)
}
