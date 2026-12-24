package cli

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/boracomet/gocker/internal/core"
)

// connectTo opens a port on this computer that leads to an app of the panel, until the person stops it. Only programs
// on this computer reach the port, and the panel opens none.
func (s *session) connectTo(ctx context.Context, in input) error {
	wish := 0
	if in.has("port") {
		n, err := strconv.Atoi(in.options["port"])
		if err != nil || n < 1 || n > 65535 {
			return misused("Write a port from 1 to 65535 after --port.", "--port seçeneğinden sonra 1 ile 65535 arasında bir port yazın.")
		}
		wish = n
	}
	app, err := s.findApp(ctx, in.words[0])
	if err != nil {
		return err
	}
	var ready struct {
		Port int `json:"port"`
	}
	path := appPath(app) + "/connect"
	if _, err := s.panel.get(ctx, path, &ready); err != nil {
		var known *core.Error
		if errors.As(err, &known) && known.Code == core.ErrForbidden.Code {
			known.Message = mayNotChange
		}
		return err
	}
	var about struct {
		Connection []struct {
			Label  core.Text `json:"label"`
			Value  string    `json:"value"`
			Secret bool      `json:"secret"`
		} `json:"connection"`
	}
	if _, err := s.panel.get(ctx, appPath(app), &about); err != nil {
		return err
	}
	l, err := listenHere(wish, ready.Port)
	if err != nil {
		return problem("port_taken", "Port %d is in use on this computer. Choose another one with --port, or leave --port out.",
			"%d portu bu bilgisayarda kullanımda. --port ile başka birini seçin ya da --port yazmayın.", wish).With(err)
	}
	defer l.Close()
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)

	s.good(core.Tf("%s can be reached on this computer now, as long as this window stays open.", "%s artık bu bilgisayardan açılabiliyor. Bu pencere açık kaldığı sürece çalışır.", app.Name))
	rows := [][]cell{}
	add := func(name, value string) { rows = append(rows, []cell{{name, bold}, {value, ""}}) }
	hidden := false
	inside := "@" + app.Slug + ":" + strconv.Itoa(ready.Port)
	for _, c := range about.Connection {
		switch {
		case c.Label.EN == "Host":
			c.Value = "127.0.0.1"
		case c.Label.EN == "Port number":
			c.Value = port
		case c.Secret && !in.has("password"):
			hidden = hidden || c.Value != ""
			continue
		}
		if c.Value != "" {
			add(c.Label.In(s.locale), strings.Replace(c.Value, inside, "@127.0.0.1:"+port, 1))
		}
	}
	if len(rows) == 0 {
		add(s.text("Address", "Adres"), "127.0.0.1:"+port)
	}
	s.table([]string{"", ""}, rows)
	if hidden {
		s.note(core.T("The password is on the app's page in the panel. With --password it is shown here too.", "Şifre, paneldeki uygulama sayfasında yazıyor. --password ile burada da gösterilir."))
	}
	s.note(core.T("Press Ctrl+C to stop.", "Durdurmak için Ctrl+C'ye basın."))

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(ctx, func() { l.Close() })()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel() // before the wait: it ends what is still open
	var mu sync.Mutex
	last := ""
	for {
		c, err := l.Accept()
		if ctx.Err() != nil {
			return nil // Ctrl+C is how this command ends
		}
		if err != nil {
			return err
		}
		wg.Go(func() {
			defer c.Close()
			err := s.panel.join(ctx, path, c)
			mu.Lock()
			defer mu.Unlock()
			if err == nil || ctx.Err() != nil {
				last = ""
			} else if text := err.Message.In(s.locale); text != last { // a program tries again and again
				last = text
				s.warn(err.Message)
			}
		})
	}
}

// listenHere takes the port somebody asked for, or else the usual one of the app when it is free.
func listenHere(wish, usual int) (net.Listener, error) {
	if wish > 0 {
		return net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(wish))
	}
	for _, p := range []int{usual, 10000 + usual} { // the second one is easy to remember
		if p < 1024 || p > 65535 {
			continue
		}
		if l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(p)); err == nil {
			return l, nil
		}
	}
	return net.Listen("tcp4", "127.0.0.1:0")
}

// join carries one connection to the app and back until either side ends it.
func (p *panel) join(ctx context.Context, path string, c net.Conn) *core.Error {
	first, done := context.WithTimeout(ctx, callTime)
	conn, res, err := websocket.Dial(first, p.base+"/api/v1"+path, &websocket.DialOptions{HTTPClient: p.http, HTTPHeader: http.Header{
		"Authorization": {"Bearer " + p.token}, "User-Agent": {p.agent},
	}})
	done()
	if err != nil {
		switch {
		case res == nil:
			return p.unreachable(err)
		case res.StatusCode >= 300 && res.StatusCode < 400:
			return p.movedTo(res)
		case res.StatusCode == http.StatusOK: // something in between does not know WebSockets
			return problem("no_websocket", "Something between this computer and the panel does not let this kind of connection through (WebSocket).",
				"Bu bilgisayarla panel arasındaki bir şey bu tür bağlantıyı (WebSocket) geçirmiyor.").With(err)
		}
		return p.refused(http.MethodGet, res)
	}
	defer conn.CloseNow()
	far := websocket.NetConn(ctx, conn, websocket.MessageBinary)
	ended := make(chan struct{}, 2)
	carry := func(dst io.Writer, src io.Reader) {
		_, _ = io.Copy(dst, src)
		ended <- struct{}{}
	}
	go carry(far, c)
	go carry(c, far)
	<-ended
	_ = conn.Close(websocket.StatusNormalClosure, "")
	_ = c.SetDeadline(time.Now()) // lets the other direction go
	<-ended
	return nil
}
