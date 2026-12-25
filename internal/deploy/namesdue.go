package deploy

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The company that keeps the DNS of a name can be away when its record has to change. So the name is written down
// first, and tried again until the record follows.

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// dueAgain keeps a name that is noted while its record is being changed: that change came too early.
const dueAgain = `ON CONFLICT (host) DO UPDATE SET turn=names_due.turn+1`

// due notes the names of an app whose records Gocker makes.
func (s *Service) due(ctx context.Context, db execer, appID string) error {
	_, err := db.ExecContext(ctx, `INSERT INTO names_due (host) SELECT host FROM domains WHERE app_id=? AND via=? `+dueAgain, appID, core.ViaRecord)
	return err
}

// leadDue brings the records of all these names in line.
func (s *Service) leadDue() {
	if s.o.Names == nil {
		return
	}
	s.leading.Lock()
	defer s.leading.Unlock()
	hosts, err := s.ids(s.base, `SELECT host FROM names_due ORDER BY host`)
	if err != nil && s.base.Err() == nil {
		slog.Error("names to be led again not read", "err", err)
	}
	if len(hosts) == 0 {
		return
	}
	for _, host := range hosts {
		err := s.settleName(host)
		if s.base.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("a DNS record could not be changed, trying again later", "host", host, "err", err)
		}
	}
}

// settleName leads one of them to its app, or removes its record when no app has it any more.
func (s *Service) settleName(host string) error {
	ctx, cancel := context.WithTimeout(s.base, time.Minute)
	defer cancel()
	var turn int64
	if err := s.st.DB.QueryRowContext(ctx, `SELECT turn FROM names_due WHERE host=?`, host).Scan(&turn); err != nil {
		return err
	}
	d, used, err := s.user(ctx, host)
	if err == nil && !used && !s.panelName(host) {
		if err = s.o.Names.Forget(ctx, host); err == nil {
			d, used, err = s.user(ctx, host) // an app that got it meanwhile needs the record
		}
	}
	if err == nil && used {
		err = s.leadOne(ctx, d)
	}
	if err != nil && !isCode(err, "record_exists") { // that one a person has changed, and only a person may change it back
		return err
	}
	_, err = s.st.DB.ExecContext(ctx, `DELETE FROM names_due WHERE host=? AND turn=?`, host, turn)
	return err
}

// user is the name as an app has it.
func (s *Service) user(ctx context.Context, host string) (d core.Domain, used bool, err error) {
	names, err := s.st.Domains(ctx, "")
	i := slices.IndexFunc(names, func(d core.Domain) bool { return d.Host == host })
	if i < 0 {
		return d, false, err
	}
	return names[i], true, err
}

func (s *Service) leadOne(ctx context.Context, d core.Domain) error {
	if d.Via != core.ViaRecord {
		return nil
	}
	app, err := s.st.App(ctx, d.AppID)
	if err != nil {
		return err
	}
	keep := func(problem core.Text) {
		s.changeDomain(s.base, d.Host, func(now string) (string, core.Text) { return now, problem })
	}
	if err := s.lead(ctx, app, d, false); isCode(err, "record_exists") {
		keep(messageOf(err))
		return err
	} else if err != nil {
		keep(join(core.T("The DNS record of this name could not be changed, so it may still lead to the old machine. Gocker keeps trying.",
			"Bu adın DNS kaydı değiştirilemedi, bu yüzden ad hâlâ eski makineye götürüyor olabilir. Gocker denemeye devam ediyor."), messageOf(err)))
		return err
	}
	if d.LastError != "" {
		keep(core.Text{})
	}
	s.spawn(func() { s.awaitLock(app, d) })
	return nil
}

func isCode(err error, code string) bool {
	var e *core.Error
	return errors.As(err, &e) && e.Code == code
}

// lookAtNames asks for names that did not lead here yet, as long as they are new. Those with a certificate are told by
// that one.
func (s *Service) lookAtNames() {
	names, err := s.st.Domains(s.base, "")
	if err != nil {
		return
	}
	for _, d := range names {
		if d.HTTPS || d.Via == core.ViaTunnel || d.Status == domainActive || core.Now()-d.CreatedAt > waitForDNS.Milliseconds() || s.base.Err() != nil {
			continue
		}
		app, err := s.st.App(s.base, d.AppID)
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(s.base, 20*time.Second)
		s.noteDNS(ctx, app, d.ID, s.checkDNSOf(ctx, app, d))
		cancel()
	}
}

const waitForDNS = 7 * 24 * time.Hour
