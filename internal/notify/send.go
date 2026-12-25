package notify

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	first, plain := title, body
	if s.machine != "" {
		first += " · " + s.machine // people with several servers read them all in one chat
	}
	if at := time.UnixMilli(m.At); s.now().Sub(at) > late {
		body = strings.TrimSpace(body + "\n" + core.Tf("This happened at %s.", "Bu olayın zamanı: %s.", at.Format("2006-01-02 15:04 MST")).In(locale))
	}
	text := strings.TrimSpace(first + "\n" + body + "\n" + link)
	said := cmp.Or(body, first) // some services refuse a message without words
	post := func(url string, v any, header ...string) error { return s.postJSON(ctx, c.config, url, v, header...) }
	switch c.kind {
	case kindMail:
		if s.mail == nil || !s.mail.Configured() {
			return errNoMail
		}
		letter := s.asMail(e, c.config.To, locale)
		letter.Until = m.At + newsLife.Milliseconds()
		return s.mail.Send(ctx, letter)
	case kindWebhook:
		raw, err := json.Marshal(map[string]any{"id": m.ID, "event": e.Kind, "severity": e.Severity, "title": title, "message": plain,
			"appId": e.AppID, "link": link, "at": m.At, "panel": s.machine})
		if err != nil {
			return err
		}
		mac := hmac.New(sha256.New, []byte(c.config.Secret))
		mac.Write(raw)
		return s.post(ctx, c.config, c.config.URL, raw, "X-Gocker-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	case kindSlack, kindMattermost:
		// Slack reads <…> as markup, for example to mention everybody.
		escaped := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(text)
		return post(c.config.URL, map[string]any{"text": escaped})
	case kindDiscord:
		return post(c.config.URL, map[string]any{"content": clip(text, 2000), "allowed_mentions": map[string]any{"parse": []string{}}})
	case kindTelegram:
		return post(s.telegram+"/bot"+c.config.BotToken+"/sendMessage", map[string]any{"chat_id": c.config.ChatID, "text": clip(text, 4000)})
	case kindTeams:
		block := func(text string, more map[string]any) map[string]any {
			b := map[string]any{"type": "TextBlock", "text": text, "wrap": true}
			maps.Copy(b, more)
			return b
		}
		card := map[string]any{"$schema": "http://adaptivecards.io/schemas/adaptive-card.json", "type": "AdaptiveCard", "version": "1.2",
			"body": []any{block(first, map[string]any{"weight": "Bolder"}), block(said, nil)}}
		if link != "" {
			card["actions"] = []any{map[string]any{"type": "Action.OpenUrl", "title": openPanel.In(locale), "url": link}}
		}
		return post(c.config.URL, map[string]any{"type": "message", "attachments": []any{
			map[string]any{"contentType": "application/vnd.microsoft.card.adaptive", "content": card}}})
	case kindNtfy:
		server, topic, _ := cutTopic(c.config.URL)
		v := map[string]any{"topic": topic, "title": first, "message": said, "priority": urgency(e, 3, 4, 5)}
		if link != "" {
			v["click"] = link
		}
		if c.config.Token == "" {
			return post(server, v)
		}
		return post(server, v, "Authorization", "Bearer "+c.config.Token)
	case kindGotify:
		return post(strings.TrimRight(c.config.URL, "/")+"/message", map[string]any{"title": first,
			"message": strings.TrimSpace(said + "\n" + link), "priority": urgency(e, 2, 5, 8)}, "X-Gotify-Key", c.config.Token)
	case kindPushover:
		v := map[string]any{"token": c.config.Token, "user": c.config.User, "title": clip(first, 250), "message": clip(said, 1000), "priority": urgency(e, -1, 0, 1)}
		if link != "" {
			v["url"] = link
		}
		return post(s.pushover+"/1/messages.json", v)
	case kindPagerDuty:
		return s.page(post, c, e, first, body, link)
	}
	return errors.New("unknown channel kind")
}

// page tells an on-call service. Good news closes the incident that the bad news about the same thing opened, and
// opens none itself.
func (s *Service) page(post func(string, any, ...string) error, c channel, e core.Event, title, body, link string) error {
	family, _, _ := strings.Cut(e.Kind, ".") // site.down and site.up are about the same
	if e.Key == "" {
		family = e.Kind
	}
	v := map[string]any{"routing_key": c.config.Token, "dedup_key": clip(strings.Join([]string{"gocker", s.machine, family, e.AppID, e.Key}, "/"), 255)}
	url := cmp.Or(c.config.URL, s.pagerduty) + "/v2/enqueue"
	if e.Severity != core.SeverityInfo || e.Kind == testKind {
		v["event_action"] = "trigger"
		v["payload"] = map[string]any{"summary": title, "source": cmp.Or(s.machine, "Gocker"), "severity": cmp.Or(e.Severity, core.SeverityWarning),
			"custom_details": map[string]any{"message": body}}
		if link != "" {
			v["links"] = []any{map[string]any{"href": link, "text": "Gocker"}}
		}
		if err := post(url, v); err != nil || e.Kind != testKind {
			return err
		}
	}
	v["event_action"] = "resolve"
	return post(url, v)
}

// urgency picks how loudly a phone rings for e.
func urgency(e core.Event, info, warning, critical int) int {
	switch e.Severity {
	case core.SeverityCritical:
		return critical
	case core.SeverityWarning:
		return warning
	}
	return info
}

// clip shortens s to at most limit characters.
func clip(s string, limit int) string {
	if r := []rune(s); len(r) > limit {
		return string(r[:limit-1]) + "…"
	}
	return s
}

func (s *Service) postJSON(ctx context.Context, c config, url string, v any, header ...string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.post(ctx, c, url, raw, header...)
}

// post sends body with the names and values in header.
func (s *Service) post(ctx context.Context, c config, url string, body []byte, header ...string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Gocker")
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := s.reach(c).Do(req)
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
		return core.T("This address is on your own machine or private network. Gocker only sends there when an owner allows it for this channel.",
			"Bu adres kendi makinenizde ya da özel ağınızda. Gocker oraya ancak bir sahip bu kanal için izin verirse gönderir.")
	case errors.Is(err, errPlain):
		return core.T("This address leads to the open internet. There it has to start with https://.",
			"Bu adres açık internete gidiyor. Orada https:// ile başlaması gerekir.")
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
