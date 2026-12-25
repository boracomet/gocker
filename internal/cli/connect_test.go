package cli

import (
	"context"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/boracomet/gocker/internal/socket/sockettest"
)

// database lets the fake panel answer for an app that repeats what it hears.
func database(f *fakePanel) {
	f.json("GET /apps/app_shop", `{"item":{"id":"app_shop","slug":"shop"},"connection":[
		{"label":{"en":"Host","tr":"Sunucu"},"value":"shop","secret":false},{"label":{"en":"Port number","tr":"Port"},"value":"54329","secret":false},
		{"label":{"en":"Database","tr":"Veritabanı"},"value":"shop","secret":false},{"label":{"en":"User","tr":"Kullanıcı"},"value":"bora","secret":false},
		{"label":{"en":"Password","tr":"Şifre"},"value":"hunter2","secret":true},{"label":{"en":"Full address","tr":"Tam adres"},"value":"postgresql://bora:hunter2@shop:54329/shop","secret":true}]}`)
	f.handle("GET /apps/app_shop/connect", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "" {
			_, _ = io.WriteString(w, `{"port":54329}`)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		n := websocket.NetConn(r.Context(), c, websocket.MessageBinary)
		_, _ = io.WriteString(n, "ready ")
		buf := make([]byte, 100)
		for {
			k, err := n.Read(buf)
			if err != nil || string(buf[:k]) == "bye" {
				_ = c.Close(websocket.StatusNormalClosure, "")
				return
			}
			_, _ = n.Write(buf[:k])
		}
	})
}

var shownPort = regexp.MustCompile(`Port number +(\d+)`)

// while runs gocker connect and gives what it printed and the port it opened to do.
func while(t *testing.T, args []string, do func(text func() string, port string)) result {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	var out safeBuffer
	done := make(chan result)
	go func() {
		done <- runCtx(t, ctx, func(s *session) { s.out.w = io.MultiWriter(s.out.w, &out); s.err.w = io.MultiWriter(s.err.w, &out) }, args...)
	}()
	for ctx.Err() == nil && !strings.Contains(out.String(), "Ctrl+C") {
		time.Sleep(time.Millisecond)
	}
	m := shownPort.FindStringSubmatch(out.String())
	if m == nil {
		stop()
		t.Fatalf("no port in\n%s", out.String())
	}
	do(out.String, m[1])
	stop()
	return <-done
}

func TestConnect(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	database(f)
	r := while(t, []string{"connect", "shop"}, func(_ func() string, port string) {
		for range 2 { // one after the other, over the same port
			c, err := net.Dial("tcp", "127.0.0.1:"+port)
			if err != nil {
				t.Fatal(err)
			}
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			_, _ = io.WriteString(c, "select 1")
			got := make([]byte, len("ready select 1"))
			if _, err := io.ReadFull(c, got); err != nil || string(got) != "ready select 1" {
				t.Errorf("%q, %v", got, err)
			}
			_, _ = io.WriteString(c, "bye")
			if n, err := c.Read(got); n != 0 || err != io.EOF {
				t.Errorf("after the database hung up: %d, %v", n, err)
			}
			c.Close()
		}
		open, err := net.Dial("tcp", "127.0.0.1:"+port) // Ctrl+C ends this one
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { open.Close() })
	})
	r.want(t, 0, "Işık Dükkânı can be reached", "127.0.0.1", "bora", "--password")
	if strings.Contains(r.out+r.err, "hunter2") {
		t.Error("the password was shown without being asked for")
	}
}

func TestConnectShowsThePasswordWhenAsked(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	database(f)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	taken := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	defer l.Close()
	gocker(t, "connect", "shop", "--port", taken).want(t, 1, "Port "+taken+" is in use")
	r := while(t, []string{"connect", "shop", "--password"}, func(_ func() string, port string) {
		if port == taken {
			t.Error("a port that is in use")
		}
	})
	port := shownPort.FindStringSubmatch(r.out)[1]
	r.want(t, 0, "postgresql://bora:hunter2@127.0.0.1:"+port+"/shop")
}

func TestConnectTellsWhyNot(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.answer("GET /apps/app_blog/connect", 409, `{"error":{"code":"no_port","message":{"en":"This app listens on no port.","tr":"Port yok."}}}`)
	gocker(t, "connect", "blog").want(t, 1, "listens on no port")
	f.answer("GET /apps/app_blog/connect", 403, `{"error":{"code":"forbidden","message":{"en":"No.","tr":"Hayır."}}}`)
	gocker(t, "connect", "blog").want(t, 1, "your key may only look")

	// The app stops while the window is open: every try of a program fails, but it is said once.
	database(f)
	while(t, []string{"connect", "shop"}, func(text func() string, port string) {
		f.answer("GET /apps/app_shop/connect", 409, `{"error":{"code":"not_running","message":{"en":"The app is not running.","tr":"Uygulama çalışmıyor."}}}`)
		for range 3 {
			c, err := net.Dial("tcp", "127.0.0.1:"+port)
			if err != nil {
				t.Fatal(err)
			}
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			if _, err := c.Read(make([]byte, 1)); err != io.EOF {
				t.Errorf("the program was not let go: %v", err)
			}
			c.Close()
		}
		if n := strings.Count(text(), "The app is not running."); n != 1 {
			t.Errorf("said %d times:\n%s", n, text())
		}
	})
}

// oldPanel carries the bytes as panels did up to version 0.3.2: it asks whether we are there when nothing moves.
func oldPanel(t *testing.T, to net.Conn) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		defer to.Close()
		from := websocket.NetConn(r.Context(), conn, websocket.MessageBinary)
		ended := make(chan struct{}, 2)
		carry := func(dst io.Writer, src io.Reader) {
			_, _ = io.Copy(dst, src)
			ended <- struct{}{}
		}
		go carry(to, from)
		go carry(from, to)
		tick := time.NewTicker(25 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ended:
				_ = conn.Close(websocket.StatusNormalClosure, "")
				return
			case <-tick.C:
			}
			short, done := context.WithTimeout(r.Context(), 5*time.Second)
			_ = conn.Ping(short)
			done()
		}
	}
}

// TestConnectStandstill has a database take nothing for ten minutes in the middle of an import. The panel beside it is
// one that was not updated.
func TestConnectStandstill(t *testing.T) {
	home(t)
	synctest.Test(t, func(t *testing.T) {
		to, app := net.Pipe()
		s := newSession(Env{Stdout: io.Discard, Stderr: io.Discard})
		s.dial = sockettest.Serve(t, oldPanel(t, to), time.Hour)
		p, err := s.newPanel("http://127.0.0.1:7878", testToken, false)
		if err != nil {
			t.Fatal(err)
		}
		big := strings.Repeat("0123456789abcdef", 1<<16) // 1 MB
		go func() {
			defer app.Close()
			got := make([]byte, len(big))
			n, _ := io.ReadFull(app, got[:100<<10])
			time.Sleep(10 * time.Minute)
			if m, err := io.ReadFull(app, got[n:]); err != nil || string(got) != big {
				t.Errorf("heard %d of %d bytes: %v", n+m, len(big), err)
			}
			_, _ = io.WriteString(app, "done")
		}()
		c, program := net.Pipe()
		over := make(chan struct{})
		go func() {
			defer close(over)
			defer c.Close()
			if err := p.join(t.Context(), "/apps/app_shop/connect", c); err != nil {
				t.Error(err)
			}
		}()
		if n, err := io.WriteString(program, big); err != nil {
			t.Errorf("said %d of %d bytes: %v", n, len(big), err)
		}
		if got, err := io.ReadAll(program); err != nil || string(got) != "done" {
			t.Errorf("the answer is %q: %v", got, err)
		}
		<-over
	})
}
