package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

var owner = &core.Principal{UserID: "user_owner", RoleID: core.RoleOwner, Caps: []core.Cap{core.CapAll}, Locale: "en"}

func waiting(t *testing.T, s *Service) (n int) {
	t.Helper()
	if err := s.store.DB.QueryRow(`SELECT count(*) FROM message_waits WHERE lost=0`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (in *inbox) answer(status int) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.status = status
}

func read(t *testing.T, s *Service, p *core.Principal) (list []messageView) {
	t.Helper()
	code, body := request(s, p, "GET", "/messages", "")
	var out struct{ Items []messageView }
	if err := json.Unmarshal([]byte(body), &out); code != 200 || err != nil {
		t.Fatalf("%d %s %v", code, body, err)
	}
	return out.Items
}

func TestMessagesWaitUntilTheServiceIsBack(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	in.answer(503)
	add(t, s, kindSlack, config{URL: in.URL + "/slack"}, core.EventSiteDown)
	defer run(s)()
	s.Notify(context.Background(), core.Event{Kind: core.EventSiteDown, Title: core.T("The shop is down", "Mağaza kapalı")})
	until(t, "given up", func() bool { return len(in.got()) > 2*quick })
	until(t, "nobody sees that the channel has a problem", func() bool {
		list, err := s.channels(context.Background())
		return err == nil && list[0].lastError != ""
	})
	in.answer(200)
	until(t, "not sent when the service was back", func() bool { return waiting(t, s) == 0 })
	if list := read(t, s, owner); len(list) != 1 || len(list[0].Lost)+len(list[0].Waits) != 0 || list[0].Channels != 1 {
		t.Errorf("%+v", list)
	}
}

func TestALateMessageSaysWhenItHappened(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	c := channel{kind: kindSlack, config: config{URL: in.URL + "/slack"}}
	for _, age := range []time.Duration{0, 3 * time.Hour} {
		if err := s.send(context.Background(), c, message{ID: "evt_1", At: time.Now().Add(-age).UnixMilli(), Event: failed}, "en"); err != nil {
			t.Fatal(err)
		}
	}
	if hits := in.got(); strings.Contains(hits[0].body, "This happened at") || !strings.Contains(hits[1].body, "This happened at") {
		t.Errorf("%v", hits)
	}
}

// A receiver may fall over one message. The others must not wait a day for it.
func TestOneRefusedMessageDoesNotBlockTheRest(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	in.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var hook struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&hook)
		if hook.Title == "bad" {
			w.WriteHeader(500)
			return
		}
		in.mu.Lock()
		in.hits = append(in.hits, hit{path: hook.Title})
		in.mu.Unlock()
	})
	c := add(t, s, kindWebhook, config{URL: in.URL}, core.EventSiteDown)
	at := time.Now().Add(-2 * holdUp).UnixMilli()
	for _, title := range []string{"bad", "good", "better"} {
		s.file(context.Background(), message{title, at, core.Event{Kind: core.EventSiteDown, Title: core.T(title, title)}}, []string{c.id})
		at++
	}
	defer run(s)()
	until(t, "the others wait", func() bool { return len(in.got()) == 2 && waiting(t, s) == 0 })
	if list := read(t, s, owner); len(list) != 3 || list[2].Title != "bad" || len(list[2].Lost) != 1 || len(list[0].Lost) != 0 {
		t.Errorf("%+v", list)
	}
}

func TestMessagesAreKeptWithoutAChannel(t *testing.T) {
	s, _ := newService(t)
	stop := run(s)
	s.Notify(context.Background(), core.Event{Kind: core.EventBackupFailed, Severity: core.SeverityCritical, AppID: "app_1", Link: "/backups", Title: core.T("The backup failed", "Yedek alınamadı")})
	s.Notify(context.Background(), core.Event{Kind: core.EventUpdate, Title: core.T("A new version", "Yeni sürüm")})
	s.Notify(context.Background(), core.Event{Kind: core.EventAccountChanged, UserID: "user_dev", Title: core.T("Password", "Parola")})
	stop()
	list := read(t, s, owner)
	if len(list) != 2 || list[0].Channels != 0 {
		t.Fatalf("%+v", list)
	}
	blind := &core.Principal{UserID: "u1", Caps: []core.Cap{core.CapAlerts}, Locale: "en"}
	if code, body := request(s, owner, "GET", "/messages?limit=1", ""); code != 200 || strings.Count(body, `"id":`) != 1 {
		t.Errorf("%d %s", code, body)
	}
	if list := read(t, s, blind); len(list) != 1 || list[0].Event != core.EventUpdate {
		t.Errorf("names of apps reach people who may not see them: %+v", list)
	}
	if code, _ := request(s, &core.Principal{UserID: "u2"}, "GET", "/messages", ""); code != 403 {
		t.Errorf("open to everybody: %d", code)
	}
}

func TestOldMessagesMakeRoom(t *testing.T) {
	s, _ := newService(t)
	for i := range 3 {
		s.file(context.Background(), message{core.NewID("evt"), int64(i), failed}, nil)
	}
	if _, err := s.store.DB.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO messages (id, at, event_enc, channels) SELECT 'm' || i, 100 + i, '', 0 FROM n`, kept); err != nil {
		t.Fatal(err)
	}
	s.file(context.Background(), message{"newest", 1 << 40, failed}, nil)
	var n, oldest int
	if err := s.store.DB.QueryRow(`SELECT count(*), min(at) FROM messages`).Scan(&n, &oldest); err != nil || n != kept || oldest != 102 {
		t.Errorf("%d kept, from %d: %v", n, oldest, err)
	}
}

func TestOnlyAnOwnerOpensTheOwnNetwork(t *testing.T) {
	s, _ := newService(t)
	admin := &core.Principal{UserID: "u1", RoleID: core.RoleAdmin, Caps: []core.Cap{core.CapAll}}
	key := *owner
	key.TokenID = "tok_1"
	body := func(url string, inside string) string {
		return `{"kind":"gotify","config":{"url":"` + url + `","token":"Aabbccdd","inside":` + inside + `},"events":[],"enabled":true}`
	}
	home := body("http://192.168.1.5:8080", "true")
	for who, p := range map[string]*core.Principal{"an administrator": admin, "a key": &key} {
		if code, answer := request(s, p, "POST", "/channels", home); code != 403 {
			t.Errorf("%s: %d %s", who, code, answer)
		}
	}
	code, answer := request(s, owner, "POST", "/channels", home)
	var made struct{ Item channelView }
	if err := json.Unmarshal([]byte(answer), &made); code != 200 || err != nil || !made.Item.Inside || made.Item.Target != "http://192.168.1.5:8080/…" {
		t.Fatalf("%d %s", code, answer)
	}
	for _, change := range []string{home, body("https://example.com", "false"), `{"kind":"gotify","config":{},"events":[]}`} {
		if code, _ := request(s, admin, "PUT", "/channels/"+made.Item.ID, change); code != 403 {
			t.Errorf("an administrator changed it: %d %s", code, change)
		}
	}
	if code, answer := request(s, owner, "PUT", "/channels/"+made.Item.ID, `{"kind":"gotify","name":"At home","config":{},"events":[],"enabled":true}`); code != 200 || !strings.Contains(answer, `"inside":true`) {
		t.Errorf("a new name changed the rest: %d %s", code, answer)
	}
	for url, inside := range map[string]string{
		"http://192.168.1.5": "false", "https://192.168.1.5": "false", "http://1.1.1.1": "true",
		"http://169.254.169.254": "true", "https://169.254.169.254": "true", "https://100.100.100.200": "true", "http://[fd00:ec2::254]": "true",
	} {
		if code, _ := request(s, owner, "POST", "/channels", body(url, inside)); code != 400 {
			t.Errorf("%s inside=%s: %d", url, inside, code)
		}
	}
	if code, _ := request(s, owner, "POST", "/channels", `{"kind":"slack","config":{"url":"https://127.0.0.1/x","inside":true},"events":[]}`); code != 400 {
		t.Errorf("slack at home: %d", code)
	}
}

func TestInsideAddr(t *testing.T) {
	for address, ok := range map[string]bool{
		"127.0.0.1": true, "::1": true, "10.1.2.3": true, "192.168.1.5": true, "100.64.1.2": true, "fd12::1": true, "::ffff:10.0.0.1": true,
		"1.1.1.1": false, "169.254.169.254": false, "::ffff:169.254.169.254": false, "fe80::1": false, "100.100.100.200": false, "fd00:ec2::254": false, "0.0.0.0": false, "224.0.0.1": false,
	} {
		if insideAddr(netip.MustParseAddr(address)) != ok {
			t.Errorf("insideAddr(%s) = %v", address, !ok)
		}
	}
}

// The name is looked up when a message leaves, so what it leads to is judged then, and redirects lead nowhere.
func TestInsideRequests(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	plain := newPlainInbox(t, in)
	home := channel{kind: kindGotify, config: config{URL: plain, Token: "Aabbccdd", Inside: true}}
	m := message{ID: "evt_1", At: time.Now().UnixMilli(), Event: failed}
	if err := s.send(context.Background(), home, m, "en"); err != nil {
		t.Fatal(err)
	}
	home.config.Inside = false
	if err := s.send(context.Background(), home, m, "en"); err == nil || explain(err).EN != explain(errBlocked).EN {
		t.Errorf("sent without an owner's word: %v", err)
	}
	home.config.Inside = true
	in.answer(302)
	if err := s.send(context.Background(), home, m, "en"); err == nil || len(in.got()) != 2 {
		t.Errorf("a redirect was followed: %v, %d requests", err, len(in.got()))
	}
}

// Without https a message only goes into the own network, however the address is written.
func TestPlainStaysInside(t *testing.T) {
	s, _ := newService(t)
	s.allow = func(netip.Addr) bool { return true }
	ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer stop()
	for _, scheme := range []string{"http", "HTTP", "Http"} {
		home := channel{kind: kindGotify, config: config{URL: scheme + "://192.0.2.1", Token: "Aabbccdd", Inside: true}}
		if err := s.send(ctx, home, message{ID: "evt_1", At: time.Now().UnixMilli(), Event: failed}, "en"); !errors.Is(err, errBlocked) {
			t.Errorf("%s: %v", scheme, err)
		}
	}
}

// Somebody who may change a channel, but never saw its key, must not get it by changing the address.
func TestASavedKeyStaysWithItsAddress(t *testing.T) {
	s, _ := newService(t)
	c := add(t, s, kindNtfy, config{URL: "https://ntfy.example.com/alerts", Token: "tk_topsecret"})
	put := func(url string) config {
		if code, answer := request(s, owner, "PUT", "/channels/"+c.id, `{"kind":"ntfy","config":{"url":"`+url+`"},"events":[],"enabled":true}`); code != 200 || strings.Contains(answer, "topsecret") {
			t.Fatalf("%d %s", code, answer)
		}
		now, err := s.channel(context.Background(), c.id)
		if err != nil {
			t.Fatal(err)
		}
		return now.config
	}
	if put("").Token != "tk_topsecret" || put("https://elsewhere.example.com/alerts").Token != "" {
		t.Error("the key went along, or was lost without a reason")
	}
}

func TestMoreServices(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	s.pagerduty, s.pushover = in.URL+"/pd", in.URL+"/po"
	key := strings.Repeat("a", 32)
	send := func(kind string, cfg config, e core.Event) []hit {
		in.mu.Lock()
		in.hits = nil
		in.mu.Unlock()
		if err := s.send(context.Background(), channel{kind: kind, config: cfg}, message{ID: "evt_1", At: time.Now().UnixMilli(), Event: e}, "en"); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		return in.got()
	}
	down := core.Event{Kind: core.EventSiteDown, Severity: core.SeverityCritical, Key: "site_1", Link: "/sites", Title: core.T("The shop is down", "")}
	up := core.Event{Kind: core.EventSiteUp, Severity: core.SeverityInfo, Key: "site_1", Title: core.T("The shop works again", "")}
	for _, c := range []struct {
		kind string
		cfg  config
		path string
		want []string
	}{
		{kindNtfy, config{URL: in.URL + "/alerts", Token: "tk_1"}, "/", []string{`"topic":"alerts"`, `"priority":5`, `"click":"https://panel.example.com/#/sites"`}},
		{kindGotify, config{URL: in.URL + "/gotify/", Token: "A1"}, "/gotify/message", []string{`"priority":8`, "The shop is down"}},
		{kindPushover, config{Token: key, User: key}, "/po/1/messages.json", []string{`"priority":1`, `"user":"` + key}},
		{kindTeams, config{URL: in.URL + "/teams"}, "/teams", []string{"AdaptiveCard", "Action.OpenUrl", "The shop is down"}},
		{kindMattermost, config{URL: in.URL + "/hooks/x"}, "/hooks/x", []string{`"text":"The shop is down`}},
		{kindPagerDuty, config{Token: key}, "/pd/v2/enqueue", []string{`"event_action":"trigger"`, `"severity":"critical"`}},
	} {
		hits := send(c.kind, c.cfg, down)
		if len(hits) != 1 || hits[0].path != c.path {
			t.Errorf("%s: %+v", c.kind, hits)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(hits[0].body, w) {
				t.Errorf("%s: no %s in %s", c.kind, w, hits[0].body)
			}
		}
	}
	for kind, cfg := range map[string]config{kindGotify: {URL: in.URL, Token: "A1"}, kindPushover: {Token: key, User: key}, kindNtfy: {URL: in.URL + "/x"}} {
		if hits := send(kind, cfg, up); !strings.Contains(hits[0].body, `"message":"The shop works again`) {
			t.Errorf("%s refuses this: %s", kind, hits[0].body)
		}
	}
	number := func(h hit) string {
		var v struct {
			Key string `json:"dedup_key"`
		}
		if err := json.Unmarshal([]byte(h.body), &v); err != nil || v.Key == "" {
			t.Fatalf("%s: %v", h.body, err)
		}
		return v.Key
	}
	opened := send(kindPagerDuty, config{Token: key}, down)[0]
	closed := send(kindPagerDuty, config{Token: key}, up)
	if len(closed) != 1 || !strings.Contains(closed[0].body, `"event_action":"resolve"`) || number(closed[0]) != number(opened) {
		t.Errorf("the incident stays open: %+v", closed)
	}
	if try := send(kindPagerDuty, config{Token: key}, core.Event{Kind: testKind, Severity: core.SeverityInfo, Title: core.T("Test", "")}); len(try) != 2 || number(try[0]) != number(try[1]) {
		t.Errorf("a test: %+v", try)
	}
}

// slow makes the service wait for an hour once the quick repeats are over.
func slow(s *Service) { s.delays = append(s.delays[:quick:quick], time.Hour) }

func TestNewsEndsALongPause(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	slow(s)
	in.answer(503)
	add(t, s, kindSlack, config{URL: in.URL + "/slack"}, core.EventSiteDown)
	defer run(s)()
	s.Notify(context.Background(), core.Event{Kind: core.EventSiteDown, Title: core.T("The shop is down", "")})
	until(t, "not tried", func() bool { return len(in.got()) > quick })
	in.answer(200)
	s.Notify(context.Background(), core.Event{Kind: core.EventSiteDown, Title: core.T("The blog is down", "")})
	until(t, "both wait although the service is back", func() bool { return waiting(t, s) == 0 && len(read(t, s, owner)) == 2 })
}

func TestARepairedChannelIsTriedAtOnce(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	slow(s)
	in.answer(503)
	c := add(t, s, kindWebhook, config{URL: in.URL + "/hook"}, core.EventSiteDown)
	defer run(s)()
	s.Notify(context.Background(), core.Event{Kind: core.EventSiteDown, Title: core.T("The shop is down", "")})
	until(t, "not tried", func() bool { return len(in.got()) > quick })
	in.answer(200)
	if code, answer := request(s, owner, "POST", "/channels/"+c.id+"/test", ""); code != 200 {
		t.Fatal(code, answer)
	}
	until(t, "it still waits", func() bool { return waiting(t, s) == 0 })
}

// While a service falls over one message, news must get through at once, and that message is not given up yet.
func TestNewsPassesARefusedMessage(t *testing.T) {
	s, _ := newService(t)
	in := newInbox(t)
	trust(s, in)
	slow(s)
	in.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var hook struct{ Title string }
		_ = json.NewDecoder(r.Body).Decode(&hook)
		in.mu.Lock()
		in.hits = append(in.hits, hit{path: hook.Title})
		in.mu.Unlock()
		if hook.Title == "bad" {
			w.WriteHeader(500)
		}
	})
	add(t, s, kindWebhook, config{URL: in.URL}, core.EventSiteDown)
	defer run(s)()
	s.Notify(context.Background(), core.Event{Kind: core.EventSiteDown, Title: core.T("bad", "")})
	until(t, "not tried", func() bool { return len(in.got()) > quick })
	s.Notify(context.Background(), core.Event{Kind: core.EventSiteDown, Title: core.T("good", "")})
	until(t, "the news waits", func() bool { list := read(t, s, owner); return len(list) == 2 && len(list[0].Waits) == 0 })
	if list := read(t, s, owner); len(list[1].Lost) != 0 || len(list[1].Waits) != 1 {
		t.Errorf("%+v", list[1])
	}
}
