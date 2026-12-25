package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/boracomet/gocker/internal/core"
)

// fake is a panel with a few apps.
type fake struct {
	mu      sync.Mutex
	answers map[string]string // "GET /apps" → JSON
	streams map[string][]string
	asked   []string // everything that is not a GET, with its body
	live    chan string
}

func (f *fake) Call(_ context.Context, method, path string, in, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if method != http.MethodGet {
		b, _ := json.Marshal(in)
		f.asked = append(f.asked, method+" "+path+" "+string(b))
	}
	a, ok := f.answers[method+" "+path]
	if !ok {
		return &core.Error{Status: 404, Code: "not_found", Message: core.T("Not here: "+path, "Burada yok: "+path)}
	}
	return json.Unmarshal([]byte(a), out)
}

func (f *fake) Stream(ctx context.Context, path string, emit func(string, []byte) bool) error {
	emit("", nil)
	for _, e := range f.streams[path] {
		name, data, _ := strings.Cut(e, " ")
		if !emit(name, []byte(data)) {
			return nil
		}
	}
	if path != "/events" {
		<-ctx.Done()
		return ctx.Err()
	}
	for {
		select {
		case e := <-f.live:
			name, data, _ := strings.Cut(e, " ")
			if !emit(name, []byte(data)) {
				return nil
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func newFake() *fake {
	now := time.Now().UnixMilli()
	checks := `{"score":72,"checkedAt":%d,"items":[
		{"id":"fw","group":"network","status":"ok","title":{"en":"A firewall is on","tr":"Güvenlik duvarı açık"},"why":{"en":"Good.","tr":"İyi."}},
		{"id":"ssh","group":"machine","status":"bad","title":{"en":"Anybody can try passwords over SSH","tr":"Herkes SSH ile parola deneyebilir"},"why":{"en":"Programs try thousands of passwords every day.","tr":"Programlar her gün binlerce parola dener."},"fix":{"en":"Allow only keys.","tr":"Yalnızca anahtarlara izin verin."},"commands":[{"label":{"en":"Test your key first","tr":"Önce anahtarınızı deneyin"},"command":"ssh-copy-id you@server"},{"label":{"en":"Turn passwords off","tr":"Parolayı kapatın"},"command":"sudo sed -i 's/^#*PasswordAuthentication.*/PasswordAuthentication no/' /etc/ssh/sshd_config"}]},
		{"id":"network.ports@s1","group":"s1","status":"warn","title":{"en":"Some ports are open to the network","tr":"Bazı portlar ağa açık"},"why":{"en":"Look.","tr":"Bakın."}}],
		"servers":[{"id":"s1","name":"Berlin","checkedAt":1},{"id":"s2","name":"Eski","checkedAt":0}]}`
	points := []string{}
	for i := range 120 {
		points = append(points, fmt.Sprintf(`{"cpu":%d,"memUsed":%d}`, 20+i%50, 4<<30+i<<24))
	}
	versions := fmt.Sprintf(`{"items":[
		{"id":"d3","appId":"a1","number":3,"status":"live","commitSha":"a1b2c3d4e5","commitMessage":"Yeni ana sayfa","createdAt":%d,"createdByName":"Ada"},
		{"id":"d2","appId":"a1","number":2,"status":"replaced","commitSha":"ffee00112233","commitMessage":"İlk sürüm","createdAt":%d,"canRollback":true}]}`, now-180000, now-86400000*3)
	return &fake{live: make(chan string), answers: map[string]string{
		"GET /me": `{"user":{"caps":["*"]}}`,
		"GET /apps": fmt.Sprintf(`{"items":[
			{"id":"a1","slug":"blog","name":"Blog","level":"manage","web":true,"state":"running","url":"https://blog.example.com","repoName":"ada/blog","branch":"main","memoryMb":512,"current":{"id":"d3","number":3,"status":"live","commitSha":"a1b2c3d4e5","commitMessage":"Yeni ana sayfa","createdAt":%d}},
			{"id":"a2","slug":"db","name":"Veritabanı \u001b]0;evil\u0007\u001b[31m","level":"use","state":"stopped"},
			{"id":"a3","slug":"shop","name":"Mağaza","level":"view","state":"crashed","url":"https://shop.example.com","health":{"en":"It ends right after it starts.","tr":"Başladıktan hemen sonra kapanıyor."}}]}`, now-180000),
		"GET /apps/a1/deployments?limit=50": versions,
		"GET /apps/a1/env":                  `{"items":[{"key":"NODE_ENV","value":"production"},{"key":"TOKEN","value":"","secret":true},{"key":"RAW","value":"a\u001b[31mb"}]}`,
		"PUT /apps/a1/env":                  `{"needsDeploy":true}`,
		"POST /apps/a1/deploy":              `{"deployment":{"id":"d4","appId":"a1","number":4,"status":"queued"}}`,
		"POST /apps/a1/rollback":            `{"deployment":{"id":"d4","appId":"a1","number":4,"status":"queued"}}`,
		"POST /apps/a1/stop":                `{}`,
		"GET /system":                       `{"hostname":"kaptan","platform":"debian 13","arch":"amd64","cores":4,"memoryTotal":8589934592,"diskTotal":107374182400,"uptimeSeconds":300000,"now":{"cpu":34,"memUsed":5368709120,"diskUsed":96636764160,"netRx":1500000,"netTx":2048}}`,
		"GET /servers":                      `{"items":[{"name":"Berlin","state":"ready","cpu":12,"memKnown":true,"memUsed":1073741824,"memTotal":4294967296},{"name":"Eski","state":"away","cpu":-1}]}`,
		"GET /metrics?range=1h":             `{"points":[` + strings.Join(points, ",") + `]}`,
		"GET /metrics/apps":                 `{"items":[{"appId":"a1","name":"Blog","cpuPercent":3.2,"memoryBytes":94371840,"memoryLimit":536870912},{"appId":"a2","name":"Veritabanı","cpuPercent":0.4,"memoryBytes":194371840}]}`,
		"GET /security":                     fmt.Sprintf(checks, now),
		"POST /security/run":                fmt.Sprintf(checks, now),
	}, streams: map[string][]string{
		"/apps/a1/logs?tail=300": {`log {"line":"\u001b[32mGET /\u001b[0m 200"}`, `log {"line":"bir\tiki\u001b[2J\u0007"}`},
		"/deployments/d4/stream": {`log {"line":"Kod alınıyor"}`, `status {"id":"d4","appId":"a1","number":4,"status":"building"}`, `log {"line":"Hazır"}`, `status {"id":"d4","appId":"a1","number":4,"status":"live"}`, `end {}`},
	}}
}

// screen plays the terminal: it runs what the model asks for and waits until the picture is the wanted one.
type screen struct {
	t    *testing.T
	m    *model
	msgs chan tea.Msg
	quit bool
}

func start(t *testing.T, f *fake, w, h int) *screen {
	m := newModel(t.Context(), Options{Client: f, Address: "https://panel.example.com", Locale: "tr", Clean: clean, Open: func(string) error { return nil }})
	t.Cleanup(m.cancel)
	m.wait = func(int) time.Duration { return time.Millisecond }
	s := &screen{t: t, m: m, msgs: make(chan tea.Msg, 100)}
	s.do(m.Init())
	s.send(tea.WindowSizeMsg{Width: w, Height: h})
	return s
}

// clean stands for the one of the command line client.
func clean(s string, colours bool) string {
	if colours {
		s = strings.NewReplacer("\x1b[32m", "\x01", "\x1b[0m", "\x02").Replace(s)
	}
	s = ansi.Strip(s)
	return strings.NewReplacer("\x01", "\x1b[32m", "\x02", "\x1b[0m", "\a", "").Replace(s)
}

func (s *screen) do(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		switch msg := cmd().(type) {
		case nil:
		case tea.BatchMsg:
			for _, c := range msg {
				s.do(c)
			}
		default:
			select {
			case s.msgs <- msg:
			case <-s.t.Context().Done():
			}
		}
	}()
}

func (s *screen) send(msg tea.Msg) {
	if _, ok := msg.(tea.QuitMsg); ok {
		s.quit = true
		return
	}
	_, cmd := s.m.Update(msg)
	s.do(cmd)
	s.m.View()
}

func (s *screen) text() string { return ansi.Strip(s.m.View().Content) }

func (s *screen) until(what string, ok func() bool) {
	s.t.Helper()
	end := time.After(5 * time.Second)
	for !ok() {
		select {
		case msg := <-s.msgs:
			s.send(msg)
		case <-end:
			s.t.Fatalf("%s did not come:\n%s", what, s.text())
		}
	}
}

func (s *screen) see(words ...string) {
	s.t.Helper()
	for _, w := range words {
		s.until(w, func() bool { return strings.Contains(s.text(), w) })
	}
}

func (s *screen) gone(word string) {
	s.t.Helper()
	s.until("the end of "+word, func() bool { return !strings.Contains(s.text(), word) })
}

func (s *screen) keys(keys ...string) {
	for _, k := range keys {
		s.do(s.m.press(k, ""))
		s.m.View()
	}
}

func (s *screen) write(text string) {
	for _, r := range text {
		s.do(s.m.press(string(r), string(r)))
	}
}

func (s *screen) clickOn(word string) {
	s.t.Helper()
	for y, l := range strings.Split(s.text(), "\n") {
		if at := strings.Index(l, word); at >= 0 {
			s.send(tea.MouseClickMsg{X: ansi.StringWidth(l[:at]), Y: y, Button: tea.MouseLeft})
			return
		}
	}
	s.t.Fatalf("there is no %s to click:\n%s", word, s.text())
}

func (f *fake) wantAsked(t *testing.T, want string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Contains(f.asked, want) {
		t.Errorf("%s was not asked, only:\n%s", want, strings.Join(f.asked, "\n"))
	}
}

func TestApps(t *testing.T) {
	f := newFake()
	s := start(t, f, 120, 30)
	s.see("Blog", "Çalışıyor", "Sürekli çöküyor", "ada/blog", "#3 a1b2c3d")
	if raw := s.m.View().Content; strings.Contains(raw, "\x1b]") || strings.Contains(raw, "evil") {
		t.Error("a name reached the terminal as it was")
	}
	s.keys("down")
	s.see("Başladıktan hemen sonra kapanıyor.") // Mağaza comes after Blog
	s.keys("s")
	s.see("yalnızca bakabilir")
	s.keys("/")
	s.write("veri")
	s.gone("Mağaza")
	s.keys("esc")
	s.see("Mağaza")

	s.keys("home", "enter")
	s.see("Günlük", "GET / 200", "bir    iki")
	if raw := s.m.View().Content; strings.Contains(raw, "\x1b[2J") {
		t.Error("a log line may clear the screen")
	}
	s.keys("right")
	s.see("Yeni ana sayfa", "Önceki sürüm", "3 dk önce", "3 gün önce")
	s.keys("b")
	s.see("Bu sürüme dönülemez")
	s.keys("down", "b")
	s.see("2 numaralı sürüme dönülsün mü?")
	s.keys("enter")
	s.see("Kod alınıyor", "Hazır", "#4", "Yayında")
	f.wantAsked(t, `POST /apps/a1/rollback {"deploymentId":"d2"}`)

	s.keys("esc", "esc", "s")
	s.see("Blog durdurulsun mu?")
	s.keys("esc")
	s.gone("durdurulsun mu?")
	s.keys("s", "enter")
	s.see("Blog durduruldu.")
	s.keys("q")
	s.until("the end", func() bool { return s.quit })
}

func TestTemporaryAddress(t *testing.T) {
	f := newFake()
	s := start(t, f, 120, 30)
	with := func(share string) { // what the panel says about Blog from now on
		f.mu.Lock()
		defer f.mu.Unlock()
		f.answers["GET /apps"] = `{"items":[{"id":"a1","slug":"blog","name":"Blog","level":"manage","web":true,"state":"running","share":` + share + `}]}`
		f.answers["POST /apps/a1/share"], f.answers["DELETE /apps/a1/share"] = `{}`, `{}`
	}
	s.see("Blog", "geçici adres")
	with(`{"status":"connecting"}`)
	s.keys("p")
	s.see("Geçici adres alınsın mı?", "adresi bilen herkes")
	s.keys("enter")
	s.see("Bağlanıyor")
	f.wantAsked(t, `POST /apps/a1/share {}`)
	with(`{"status":"open","url":"https://quiet-whale.trycloudflare.com"}`)
	f.live <- `status {"appId":"a1","state":"running","deployment":{"id":"d3","appId":"a1","number":3,"status":"live"}}`
	s.see("https://quiet-whale.trycloudflare.com")
	with(`null`)
	s.keys("enter", "p")
	s.see("Geçici adres kapatılsın mı?")
	s.keys("enter")
	s.see("Geçici adres kapatıldı")
	s.gone("quiet-whale")
	f.wantAsked(t, `DELETE /apps/a1/share null`)
}

func TestPublishWithTheMouse(t *testing.T) {
	f := newFake()
	s := start(t, f, 90, 26)
	s.see("Blog")
	s.clickOn("yayınla")
	s.see("En yeni sürüm yayınlansın mı?")
	s.clickOn("Yayınla ↵")
	s.see("Kod alınıyor", "Hazır")
	f.wantAsked(t, `POST /apps/a1/deploy {}`)
	s.clickOn("Güvenlik")
	s.see("72 / 100")
}

func TestEventsFromThePanel(t *testing.T) {
	f := newFake()
	s := start(t, f, 120, 30)
	s.see("Blog")
	f.mu.Lock()
	f.answers["GET /apps"] = strings.Replace(f.answers["GET /apps"], `"state":"running"`, `"state":"deploying"`, 1)
	f.mu.Unlock()
	f.live <- `status {"appId":"a1","state":"deploying","deployment":null}`
	s.see("Yayınlanıyor")
	s.keys("enter")
	f.mu.Lock()
	f.answers["GET /apps"] = `{"items":[]}`
	f.mu.Unlock()
	f.live <- `status {"appId":"a1","state":"deleted","deployment":null}`
	s.see("Bu uygulama silindi.", "Gemide henüz bir şey yok.")
}

func TestVariables(t *testing.T) {
	f := newFake()
	s := start(t, f, 100, 30)
	s.see("Blog")
	s.keys("enter", "left")
	s.see("NODE_ENV", "production", "gizli")
	s.keys("a")
	s.see("Yeni değişken")
	s.write("NEW")
	s.keys("tab")
	s.send(tea.PasteMsg{Content: "x\ny"})
	s.see("x↵y")
	s.keys("enter")
	s.see("Kaydedildi.")
	// What was not touched goes back exactly as it came, and a secret without a value.
	f.wantAsked(t, `PUT /apps/a1/env {"items":[{"key":"NODE_ENV","value":"production","secret":false},{"key":"TOKEN","value":null,"secret":true},{"key":"RAW","value":"a\u001b[31mb","secret":false},{"key":"NEW","value":"x\ny","secret":true}]}`)

	s.keys("down", "enter")
	s.see("Değiştir: TOKEN", "boş bırakın")
	n := len(f.asked)
	s.keys("enter")
	s.gone("Değiştir: TOKEN")
	if len(f.asked) != n {
		t.Error("an unchanged secret was saved")
	}
	s.keys("home", "x")
	s.see("NODE_ENV silinsin mi?")
	s.keys("enter")
	s.until("the deletion", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.asked) > n })
	f.wantAsked(t, `PUT /apps/a1/env {"items":[{"key":"TOKEN","value":null,"secret":true},{"key":"RAW","value":"a\u001b[31mb","secret":false}]}`)
}

func TestApprove(t *testing.T) {
	f := newFake()
	f.answers["GET /apps/a1/deployments?limit=50"] = `{"items":[{"id":"d4","appId":"a1","number":4,"status":"waiting","commitMessage":"Yeni"}]}`
	f.answers["POST /deployments/d4/approve"] = `{"deployment":{"id":"d4","appId":"a1","number":4,"status":"starting"}}`
	s := start(t, f, 110, 34)
	s.see("Mağaza")
	s.keys("home", "enter", "right")
	s.see("Yeni", "sürümü iptal et")
	s.keys("x") // a waiting version can still be taken back
	s.see("4 numaralı sürüm")
	s.keys("esc", "y")
	s.see("4 numaralı sürüm yayına alınsın mı?")
	s.keys("enter")
	s.see("Hazır", "Yayında")
	f.wantAsked(t, `POST /deployments/d4/approve {"now":false}`)
}

func TestMachineAndSecurity(t *testing.T) {
	s := start(t, newFake(), 110, 34)
	s.see("Blog", "Makine") // the pages somebody may open are known a moment later
	s.keys("2")
	s.see("kaptan", "34%", "5.0 GB / 8.0 GB", "son bir saat", "90 MB / 512 MB", "Berlin", "12%", "1.0 GB / 4.0 GB", "Eski", "yanıt vermiyor")
	s.keys("tab")
	s.see("72 / 100", "Herkes SSH ile parola deneyebilir", "ssh-copy-id", "Berlin: Bazı portlar ağa açık", "Kontrol edilmedi: Eski")
	s.keys("c", "c")
	s.see("sudo sed")
	s.keys("l")
	s.see("Dil", "日本語")
	s.keys("1")
	s.see("Anybody can try passwords over SSH")
}

// Whatever the size of the window, no line may be longer than it: the terminal would break the picture.
func TestEverySize(t *testing.T) {
	for _, size := range [][2]int{{40, 12}, {59, 20}, {80, 24}, {100, 30}, {211, 60}} {
		s := start(t, newFake(), size[0], size[1])
		s.see("Blog")
		check := func(where string) {
			lines := strings.Split(s.m.View().Content, "\n")
			if len(lines) != size[1] {
				t.Errorf("%v %s: %d lines", size, where, len(lines))
			}
			for _, l := range lines {
				if w := ansi.StringWidth(l); w > size[0] {
					t.Errorf("%v %s: %d wide: %q", size, where, w, ansi.Strip(l))
				}
			}
		}
		check("list")
		for _, k := range []string{"?", "esc", "d", "esc", "enter", "right", "right", "a", "esc", "esc", "2", "3"} {
			s.keys(k)
			for range 30 { // whatever has arrived by now
				select {
				case msg := <-s.msgs:
					s.send(msg)
				case <-time.After(2 * time.Millisecond):
				}
			}
			check("after " + k)
		}
	}
	s := start(t, newFake(), 20, 5)
	if s.text() == "" {
		t.Error("nothing is said in a tiny window")
	}
}

func TestLogScroll(t *testing.T) {
	l := logView{}
	for i := range maxLines + 1 {
		l.add(fmt.Sprint(i))
	}
	if len(l.lines) > maxLines || l.lines[len(l.lines)-1] != fmt.Sprint(maxLines) {
		t.Errorf("%d lines, the last is %s", len(l.lines), l.lines[len(l.lines)-1])
	}
	l.scroll(10)
	l.add("new")
	if at := l.lines[len(l.lines)-1-l.up]; at != fmt.Sprint(maxLines-10) {
		t.Errorf("the view moved to %s", at)
	}
	l.fresh = true
	l.add("again")
	if len(l.lines) != 1 || l.up != 0 {
		t.Errorf("after a new connection: %v", l)
	}
}

// With GOCKER_TUI_SHOW=1 the pages are printed, to look at them.
func TestShow(t *testing.T) {
	if os.Getenv("GOCKER_TUI_SHOW") == "" {
		t.Skip()
	}
	dark := false
	for range 2 { // dark, then light
		s := start(t, newFake(), 120, 32)
		print := func() { fmt.Println(s.m.View().Content + "\n@@") }
		s.see("Blog")
		if dark = !dark; !dark {
			s.keys("t")
		}
		print()
		s.keys("enter")
		s.see("GET /")
		print()
		s.keys("left")
		s.see("NODE_ENV")
		s.keys("a")
		print()
		s.keys("esc", "2")
		s.see("90 MB", "son bir saat")
		print()
		s.keys("3")
		s.see("ssh-copy-id")
		print()
		s.keys("1", "?")
		print()
	}
}

func TestAppOnASilentMachine(t *testing.T) {
	f := newFake()
	f.answers["GET /apps"] = `{"items":[{"id":"a1","slug":"blog","name":"Blog","level":"manage","web":true,"state":"running","unchecked":true,"health":{"en":"Docker is asleep.","tr":"Docker uyuyor."}}]}`
	start(t, f, 120, 30).see("Kontrol edilemiyor", "Docker uyuyor.")
}
