package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

const maxAnswer = 4 << 10

var errNoMail = errors.New("mail is not set up")

type statusError int

func (e statusError) Error() string { return "status " + strconv.Itoa(int(e)) }

// send makes one attempt.
//
// Webhooks receive a POST with the JSON body
//
//	{"id","event","severity","title","message","appId","link","at","panel"}
//
// and the header
//
//	X-Gocker-Signature: sha256=<hex HMAC-SHA256 of the exact body, keyed with the channel's secret>
//
// so the receiver can check that the message really comes from this panel. "id" and "at" (when it happened)
// are the same in every attempt: receivers should ignore an id they have seen, and very old messages. "panel"
// is the name of the machine; "link" is empty when the panel can only be opened on the machine itself.
func (s *Service) send(ctx context.Context, c channel, m message, locale string) error {
	e := m.Event
	title, body, link := clip(e.Title.In(locale), 200), clip(e.Body.In(locale), 1500), s.link(e.Link)
	first := title
	if s.machine != "" {
		first += " · " + s.machine // people with several servers read them all in one chat
	}
	text := strings.TrimSpace(first + "\n" + body + "\n" + link)
	switch c.kind {
	case kindMail:
		if s.mail == nil || !s.mail.Configured() {
			return errNoMail
		}
		letter := s.asMail(e, c.config.To, locale)
		letter.Until = m.At + newsLife.Milliseconds()
		return s.mail.Send(ctx, letter)
	case kindWebhook:
		raw, err := json.Marshal(map[string]any{"id": m.ID, "event": e.Kind, "severity": e.Severity, "title": title, "message": body,
			"appId": e.AppID, "link": link, "at": m.At, "panel": s.machine})
		if err != nil {
			return err
		}
		mac := hmac.New(sha256.New, []byte(c.config.Secret))
		mac.Write(raw)
		return s.post(ctx, c.config.URL, raw, "sha256="+hex.EncodeToString(mac.Sum(nil)))
	case kindSlack:
		// Slack reads <…> as markup, for example to mention everybody.
		escaped := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
		return s.postJSON(ctx, c.config.URL, map[string]any{"text": escaped})
	case kindDiscord:
		return s.postJSON(ctx, c.config.URL, map[string]any{"content": clip(text, 2000), "allowed_mentions": map[string]any{"parse": []string{}}})
	case kindTelegram:
		return s.postJSON(ctx, s.telegram+"/bot"+c.config.BotToken+"/sendMessage", map[string]any{"chat_id": c.config.ChatID, "text": clip(text, 4000)})
	}
	return errors.New("unknown channel kind")
}

// clip shortens s to at most limit characters.
func clip(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

func (s *Service) postJSON(ctx context.Context, url string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.post(ctx, url, raw, "")
}

func (s *Service) post(ctx context.Context, url string, body []byte, signature string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Gocker")
	if signature != "" {
		req.Header.Set("X-Gocker-Signature", signature)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxAnswer))
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return statusError(res.StatusCode)
	}
	return nil
}

// explain puts a failed delivery into plain words, without addresses or tokens.
func explain(err error) core.Text {
	var (
		status statusError
		dns    *net.DNSError
		netErr net.Error
	)
	switch {
	case errors.Is(err, errNoMail):
		return core.T("Mail is not set up yet. Add a mail account first.", "E-posta henüz ayarlanmadı. Önce bir e-posta hesabı ekleyin.")
	case errors.Is(err, errBlocked):
		return core.T("This address is on your own machine or private network. Gocker only sends to public addresses.",
			"Bu adres kendi makinenizde ya da özel ağınızda. Gocker yalnızca herkese açık adreslere gönderir.")
	case errors.As(err, &status):
		return core.Tf("The service answered with code %[1]d. Check that the address or bot key is still valid.",
			"Servis %[1]d koduyla yanıt verdi. Adresin ya da bot anahtarının hâlâ geçerli olduğunu kontrol edin.", int(status))
	case errors.As(err, &dns):
		return core.T("We could not find the server of this address. Check it for typing mistakes.",
			"Bu adresin sunucusunu bulamadık. Yazım hatası olup olmadığını kontrol edin.")
	case errors.As(err, &netErr) && netErr.Timeout():
		return core.T("The service did not answer in time. Try again later.", "Servis zamanında yanıt vermedi. Daha sonra yeniden deneyin.")
	}
	return core.T("We could not reach the service. Check the address.", "Servise ulaşamadık. Adresi kontrol edin.")
}
