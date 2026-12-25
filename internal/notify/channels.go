package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/mail"
)

const (
	kindMail       = "mail"
	kindWebhook    = "webhook"
	kindSlack      = "slack"
	kindDiscord    = "discord"
	kindTelegram   = "telegram"
	kindTeams      = "teams"
	kindMattermost = "mattermost"
	kindNtfy       = "ntfy"
	kindGotify     = "gotify"
	kindPushover   = "pushover"
	kindPagerDuty  = "pagerduty"

	maxChannels = 50
)

var kindNames = map[string]string{kindMail: "E-mail", kindWebhook: "Webhook", kindSlack: "Slack", kindDiscord: "Discord", kindTelegram: "Telegram",
	kindTeams: "Microsoft Teams", kindMattermost: "Mattermost", kindNtfy: "ntfy", kindGotify: "Gotify", kindPushover: "Pushover", kindPagerDuty: "PagerDuty"}

// atHome are the services that people run themselves, so they may be in the own network.
var atHome = []string{kindWebhook, kindMattermost, kindNtfy, kindGotify}

// config is sealed as a whole: webhook addresses and bot keys are secrets.
type config struct {
	To       string `json:"to,omitempty"`
	URL      string `json:"url,omitempty"`
	BotToken string `json:"botToken,omitempty"`
	ChatID   string `json:"chatId,omitempty"`
	Secret   string `json:"secret,omitempty"` // signs webhooks
	Token    string `json:"token,omitempty"`  // of ntfy, Gotify and Pushover; the integration key of PagerDuty
	User     string `json:"user,omitempty"`   // of Pushover
	Inside   bool   `json:"inside,omitempty"` // an owner said that the address is in the own network
}

type channel struct {
	id, kind, name, lastError string
	config                    config
	events                    []string
	enabled                   bool
}

func scope(id string) string { return "channels:" + id + ":config_enc" }

const columns = `id, kind, name, config_enc, events, enabled, last_error`

func (s *Service) scan(r interface{ Scan(...any) error }) (c channel, err error) {
	var sealed, events string
	if err := r.Scan(&c.id, &c.kind, &c.name, &sealed, &events, &c.enabled, &c.lastError); err != nil {
		return c, err
	}
	raw, err := s.store.Box.Open(scope(c.id), sealed)
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal([]byte(raw), &c.config); err != nil {
		return c, err
	}
	return c, json.Unmarshal([]byte(events), &c.events)
}

func (s *Service) channel(ctx context.Context, id string) (channel, error) {
	c, err := s.scan(s.store.DB.QueryRowContext(ctx, `SELECT `+columns+` FROM channels WHERE id=?`, id))
	if err == sql.ErrNoRows {
		return c, core.ErrNotFound
	}
	return c, err
}

func (s *Service) channels(ctx context.Context) ([]channel, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT `+columns+` FROM channels ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []channel{}
	for rows.Next() {
		c, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

// save inserts or replaces a channel. A saved change clears the old error.
func (s *Service) save(ctx context.Context, c channel) error {
	raw, err := json.Marshal(c.config)
	if err != nil {
		return err
	}
	events, err := json.Marshal(c.events)
	if err != nil {
		return err
	}
	_, err = s.store.DB.ExecContext(ctx, `INSERT INTO channels (id, kind, name, config_enc, events, enabled, created_at) VALUES (?,?,?,?,?,?,?)
		ON CONFLICT (id) DO UPDATE SET kind=excluded.kind, name=excluded.name, config_enc=excluded.config_enc,
		events=excluded.events, enabled=excluded.enabled, last_error=''`,
		c.id, c.kind, c.name, s.store.Box.Seal(scope(c.id), string(raw)), string(events), c.enabled, s.now().UnixMilli())
	return err
}

// remember keeps the outcome of the last delivery.
func (s *Service) remember(ctx context.Context, id string, failure error) {
	text := ""
	if failure != nil {
		b, _ := json.Marshal(explain(failure)) // two strings: cannot fail
		text = string(b)
	}
	if _, err := s.store.DB.ExecContext(ctx, `UPDATE channels SET last_error=? WHERE id=?`, text, id); err != nil {
		slog.Warn("channel state not saved", "channel", id, "err", err)
	}
}

var (
	botToken = lazyre.New(`^[0-9]{3,20}:[A-Za-z0-9_-]{10,100}$`)
	chatID   = lazyre.New(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{4,64})$`)
	appToken = lazyre.New(`^[A-Za-z0-9._~+/=-]{5,200}$`)
	longKey  = lazyre.New(`^[A-Za-z0-9]{30,32}$`) // Pushover has 30 characters, PagerDuty 32
	topic    = lazyre.New(`^[A-Za-z0-9_-]{1,64}$`)
)

// merge fills c from the request. Empty fields keep what was saved, because the page never
// gets the saved values back. It reports problems in words for the form.
func (s *Service) merge(c *channel, in channelInput) error {
	if in.Kind != c.kind {
		c.config = config{}
	}
	c.kind, c.enabled = in.Kind, in.Enabled
	label, known := kindNames[c.kind]
	if !known {
		return core.Bad("kind", "bad_kind", core.T("Choose where the alerts should go.", "Uyarıların nereye gideceğini seçin."))
	}
	c.name = strings.TrimSpace(in.Name)
	if c.name == "" {
		c.name = label
	}
	if utf8.RuneCountInString(c.name) > 60 || strings.ContainsFunc(c.name, unicode.IsControl) {
		return core.Bad("name", "bad_name", core.T("Choose a shorter name, up to 60 characters.", "En çok 60 karakterlik daha kısa bir ad seçin."))
	}
	c.events = []string{}
	for _, e := range in.Events {
		if !isOffered(e) {
			return core.Bad("events", "bad_event", core.T("One of the chosen events does not exist. Reload the page.", "Seçilen olaylardan biri yok. Sayfayı yenileyin."))
		}
		if !slices.Contains(c.events, e) {
			c.events = append(c.events, e)
		}
	}
	pick := func(dst *string, v string) {
		if v = strings.TrimSpace(v); v != "" {
			*dst = v
		}
	}
	next, given := c.config, in.Config
	switch c.kind {
	case kindMail:
		pick(&next.To, given.To)
		if !mail.ValidAddress(next.To) {
			return core.Bad("to", "bad_address", core.T("Write the address like name@example.com.", "Adresi ad@example.com biçiminde yazın."))
		}
		next = config{To: next.To}
	case kindTelegram:
		pick(&next.BotToken, given.BotToken)
		pick(&next.ChatID, given.ChatID)
		if !botToken.MatchString(next.BotToken) {
			return core.Bad("botToken", "bad_bot_token", core.T("Copy the whole bot key that @BotFather gave you.", "@BotFather'ın verdiği bot anahtarının tamamını kopyalayın."))
		}
		if !chatID.MatchString(next.ChatID) {
			return core.Bad("chatId", "bad_chat_id", core.T("Write the chat number, or the @name of a channel.", "Sohbet numarasını ya da kanalın @adını yazın."))
		}
		next = config{BotToken: next.BotToken, ChatID: next.ChatID}
	case kindPushover:
		pick(&next.Token, given.Token)
		pick(&next.User, given.User)
		if !longKey.MatchString(next.Token) {
			return core.Bad("token", "bad_token", core.T("Copy the whole key of your application from Pushover.", "Uygulamanızın anahtarının tamamını Pushover'dan kopyalayın."))
		}
		if !longKey.MatchString(next.User) {
			return core.Bad("user", "bad_user", core.T("Copy your whole user key from Pushover.", "Kullanıcı anahtarınızın tamamını Pushover'dan kopyalayın."))
		}
		next = config{Token: next.Token, User: next.User}
	case kindPagerDuty:
		pick(&next.Token, given.Token)
		pick(&next.URL, given.URL)
		if !longKey.MatchString(next.Token) {
			return core.Bad("token", "bad_token", core.T("Copy the whole integration key of the service from PagerDuty.", "Servisin entegrasyon anahtarının (integration key) tamamını PagerDuty'den kopyalayın."))
		}
		if next.URL != "" && !slices.Contains(pagerDutyPlaces, next.URL) {
			return core.Bad("url", "bad_url", core.T("Choose where your PagerDuty account is.", "PagerDuty hesabınızın nerede olduğunu seçin."))
		}
		next = config{Token: next.Token, URL: next.URL}
	default:
		pick(&next.URL, given.URL)
		if next.URL != c.config.URL {
			next.Token = "" // somebody who may change the address must not get the saved key sent there
		}
		pick(&next.Token, given.Token)
		if given.Inside != nil {
			next.Inside = *given.Inside
		}
		next = config{URL: next.URL, Secret: next.Secret, Token: next.Token, Inside: next.Inside && slices.Contains(atHome, c.kind)}
		if err := s.checkURL(c.kind, next); err != nil {
			return err
		}
		switch c.kind {
		case kindNtfy:
			if _, _, ok := cutTopic(next.URL); !ok {
				return core.Bad("url", "bad_url", core.T("Write the address with the topic at the end, like https://ntfy.sh/my-topic.", "Adresi sonunda konu adıyla yazın, örneğin https://ntfy.sh/konu-adim."))
			}
			if next.Token != "" && !appToken.MatchString(next.Token) {
				return core.Bad("token", "bad_token", core.T("Copy the whole access key.", "Erişim anahtarının tamamını kopyalayın."))
			}
		case kindGotify:
			if !appToken.MatchString(next.Token) {
				return core.Bad("token", "bad_token", core.T("Copy the whole key of the application from Gotify.", "Uygulamanın anahtarının tamamını Gotify'dan kopyalayın."))
			}
		default:
			next.Token = ""
		}
		if c.kind != kindWebhook {
			next.Secret = ""
		} else {
			pick(&next.Secret, given.Secret)
			if next.Secret == "" {
				next.Secret = core.NewSecret(32)
			}
			if len(next.Secret) < 16 || len(next.Secret) > 200 {
				return core.Bad("secret", "bad_secret", core.T("The signing secret needs 16 to 200 characters.", "İmza anahtarı 16 ile 200 karakter arasında olmalı."))
			}
		}
	}
	c.config = next
	return nil
}

var chatHosts = map[string][]string{
	kindSlack:   {"hooks.slack.com", "hooks.slack-gov.com"},
	kindDiscord: {"discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com"},
}

var pagerDutyPlaces = []string{"https://events.pagerduty.com", "https://events.eu.pagerduty.com"}

// cutTopic takes the address of an ntfy topic apart.
func cutTopic(address string) (server, name string, ok bool) {
	u, err := url.Parse(address)
	if err != nil {
		return "", "", false
	}
	name = strings.Trim(u.Path, "/")
	return u.Scheme + "://" + u.Host, name, topic.MatchString(name)
}

func (s *Service) checkURL(kind string, c config) error {
	raw := c.URL
	bad := func(msg core.Text) error { return core.Bad("url", "bad_url", msg) }
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2000 || u.Scheme != "https" && (!c.Inside || u.Scheme != "http") || u.Hostname() == "" || u.User != nil {
		return bad(core.T("Paste the whole address. It must start with https://.", "Adresin tamamını yapıştırın. https:// ile başlamalı."))
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if hosts := chatHosts[kind]; hosts != nil && !slices.Contains(hosts, host) {
		return bad(core.Tf("This is not a %[1]s webhook address. Copy it again from %[1]s.", "Bu bir %[1]s webhook adresi değil. %[1]s üzerinden yeniden kopyalayın.", kindNames[kind]))
	}
	ip, err := netip.ParseAddr(host)
	switch {
	case c.Inside && err == nil && !insideAddr(ip) && (u.Scheme == "http" || !s.allow(ip)):
		if publicAddr(ip) {
			return bad(explain(errPlain))
		}
		return bad(core.T("This address is neither in a private network nor on the open internet, so Gocker does not send there.",
			"Bu adres ne özel bir ağda ne de açık internette, bu yüzden Gocker oraya göndermez."))
	case !c.Inside && (host == "localhost" || strings.HasSuffix(host, ".localhost") || err == nil && !s.allow(ip)):
		return bad(explain(errBlocked))
	}
	return nil
}

// masked shows enough to tell channels apart and nothing that lets somebody use them.
func (c channel) masked() string {
	switch c.kind {
	case kindMail:
		name, domain, _ := strings.Cut(c.config.To, "@")
		if name == "" {
			return ""
		}
		return name[:1] + "***@" + domain
	case kindTelegram:
		id := c.config.ChatID
		return "chat …" + id[max(0, len(id)-3):]
	case kindPushover:
		return "…" + c.config.User[max(0, len(c.config.User)-3):]
	case kindPagerDuty:
		return "…" + c.config.Token[max(0, len(c.config.Token)-3):]
	}
	u, err := url.Parse(c.config.URL)
	if err != nil {
		return ""
	}
	return u.Scheme + "://" + u.Host + "/…"
}
