package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// A panel can have a standby: Gocker on one of its servers, which takes over when this machine fails. This is the side
// of the panel. It gives a sign of life every few seconds and sends a copy of everything it knows after each change,
// both through its SSH connection to that server. The other side is in watch.go.

const (
	settingStandby  = "panel.standby"
	settingReplaced = "panel.replaced" // in the panel that took over: how it knows the one from before
	standbyScope    = settingStandby + ":secret"

	StandbyAddr = "127.0.0.1:7879" // the TLS listener on the other machine
	minAfter    = 2                // minutes
	maxAfter    = 24 * 60
)

// Neighbors reaches the servers of the panel. servers.Service is the real one.
type Neighbors interface {
	// From opens a connection that begins on a server.
	From(ctx context.Context, server, addr string) (net.Conn, error)
	// Mirror signs in to the panel's own machine from a server, as the standby there will have to, and makes sure that
	// it finds the same Docker. It returns the key that identifies this machine.
	Mirror(ctx context.Context, server, host string, port int, user string) (hostKey string, err error)
	// SetupCode asks a Gocker on a server that nobody has set up yet for its code, "" when it does not tell.
	SetupCode(ctx context.Context, server string) string
	// SeenFrom tells with which address this machine arrives at a server.
	SeenFrom(ctx context.Context, server string) (string, error)
	// KeyCommand lets the panel in on the machine where somebody runs it.
	KeyCommand() (string, error)
}

// standby is what the panel remembers about it. It goes along with every copy, and tells the standby how to find the
// machine that failed: that one becomes a server of the new panel.
type standby struct {
	Server string   `json:"server"`
	After  int      `json:"after"`  // minutes of silence, 0 = only by hand
	Secret string   `json:"secret"` // sealed
	Hash   string   `json:"hash"`   // of the secret
	Signs  []string `json:"signs"`  // as long as one of these addresses answers over there, this panel is alive

	Name    string `json:"name"` // of this machine
	Host    string `json:"host"`
	Port    int    `json:"port"`
	User    string `json:"user"`
	HostKey string `json:"hostKey"`
	Direct  bool   `json:"direct"` // visitors arrive here at the usual ports
}

// replaced is what the new panel remembers about the one before.
type replaced struct {
	Hash    string `json:"hash"`
	At      int64  `json:"at"`
	TLSSeed []byte `json:"tlsSeed,omitempty"`
}

// standbyState is what happened since Gocker started. It is guarded by Service.mu.
type standbyState struct {
	began   time.Time // when it was set up
	contact int64     // the last answer
	copied  int64     // when the copy was made that the standby has
	mark    string
	size    int64
	version string
	problem core.Text
	since   int64         // of the problem
	told    bool          // people know about it
	took    time.Duration // to make the last copy
}

func hashOf(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (s *Service) standby(ctx context.Context) (b standby, on bool, err error) {
	on, err = s.st.Setting(ctx, settingStandby, &b)
	return b, on && b.Server != "", err
}

func (s *Service) standbyRoutes(open, api *gin.RouterGroup) {
	g := api.Group("/standby", httpx.Need(core.CapAll)) // whoever has the copy has every secret
	g.GET("", s.getStandby)
	g.GET("/look", s.lookStandby)
	g.POST("", s.o.Person, s.postStandby)
	g.PUT("", s.o.Person, s.putStandby)
	g.DELETE("", s.o.Person, s.deleteStandby)
	open.POST("/setup/standby", s.becomeStandby)
	open.POST("/standby/news", s.staleNews)
	open.POST("/standby/end", s.staleNews)
}

func (s *Service) getStandby(c *gin.Context) {
	ctx := c.Request.Context()
	b, on, err := s.standby(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := gin.H{"on": on, "possible": s.o.Neighbors != nil && s.o.Again != nil}
	if on {
		s.mu.Lock()
		now := s.beside
		s.mu.Unlock()
		out["server"], out["after"], out["host"], out["user"], out["port"] = b.Server, b.After, b.Host, b.User, b.Port
		out["contact"], out["copied"], out["size"], out["version"], out["problem"] = now.contact, now.copied, now.size, now.version, now.problem.In(httpx.User(c).Locale)
	}
	httpx.OK(c, out)
}

// lookStandby prepares the form: the command that lets the panel in here and, when a server is named, the address of
// this machine as that one sees it.
func (s *Service) lookStandby(c *gin.Context) {
	if s.o.Neighbors == nil {
		httpx.Fail(c, errNoStandby)
		return
	}
	line, err := s.o.Neighbors.KeyCommand()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	host := ""
	if server := c.Query("server"); server != "" {
		if host, err = s.o.Neighbors.SeenFrom(c.Request.Context(), server); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	httpx.OK(c, gin.H{"host": host, "command": line})
}

var (
	errNoStandby = core.Conflict("no_standby", core.T("There is no standby.", "Yedek panel yok."))
	errAfter     = core.Bad("after", "bad_after", core.Tf("Choose between %d minutes and one day, or 0 for only by hand.", "%d dakika ile bir gün arasında seçin, yalnızca elle için 0 yazın.", minAfter))

	errStandbyTooOld = core.Conflict("standby_too_old", core.T(
		"Gocker on that server is too old to be a standby. Install the newest version there and try again.",
		"O sunucudaki Gocker yedek panel olamayacak kadar eski. Oraya en yeni sürümü kurup tekrar deneyin."))
	errNotMine = core.Conflict("not_my_standby", core.T(
		"Gocker on that server does not stand by for this panel any more. End the standby here and set it up again.",
		"O sunucudaki Gocker artık bu panelin yedeği değil. Yedek paneli buradan kaldırıp yeniden kurun."))
	errStandbyCode = core.Bad("token", "bad_setup_code", core.T(
		"Run gocker setup-token on that server and write the code from the address here. Gocker has to be installed there already, without an account.",
		"O sunucuda gocker setup-token komutunu çalıştırıp adresteki kodu buraya yazın. Gocker orada kurulu olmalı ve henüz hesabı olmamalı."))
)

// askStandby sends a request to Gocker on the server of the standby and reads the answer into out.
func (s *Service) askStandby(ctx context.Context, server, credential, method, path string, in, out any) error {
	tlsConfig, err := standbyClientTLS(credential)
	if err != nil {
		return err
	}
	var body io.Reader
	size := int64(-1)
	head := http.Header{"Content-Type": {"application/json"}, "X-Gocker": {"1"}}
	switch v := in.(type) {
	case *sending:
		body, size, head = v.r, v.size, http.Header{"Content-Type": {"application/octet-stream"}, "X-Gocker": {"1"}, "X-Standby": {v.secret}}
	default:
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = bytes.NewReader(raw), int64(len(raw))
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+StandbyAddr+"/api/v1"+path, body)
	if err != nil {
		return err
	}
	req.Header, req.ContentLength = head, size
	client := http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			TLSClientConfig: tlsConfig, TLSHandshakeTimeout: 10 * time.Second,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				return s.o.Neighbors.From(ctx, server, addr)
			},
			DisableKeepAlives: true, ResponseHeaderTimeout: 5 * time.Minute, // the other side tries a copy out before it answers
		}}
	res, err := client.Do(req)
	if err != nil {
		if path == "/setup/standby" && errors.Is(err, errStandbyIdentity) {
			return errStandbyCode
		}
		var known *core.Error
		if errors.As(err, &known) { // the way to the server itself
			return known
		}
		return core.Unavailable("standby_silent", core.T(
			"Gocker does not answer on that server. Install it there and start it; it has to listen at 127.0.0.1:7879, as it does by itself.",
			"O sunucuda Gocker yanıt vermiyor. Oraya kurup başlatın; kendiliğinden yaptığı gibi 127.0.0.1:7879 adresini dinlemeli.")).With(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if err != nil {
		return err
	}
	if res.StatusCode < 300 {
		if out == nil {
			return nil
		}
		return json.Unmarshal(raw, out)
	}
	var e struct {
		Error struct {
			Code    string    `json:"code"`
			Message core.Text `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) != nil || e.Error.Code == "" {
		return errStandbyTooOld.With(fmt.Errorf("status %d", res.StatusCode))
	}
	if e.Error.Code == core.ErrNotFound.Code {
		return errStandbyTooOld
	}
	return core.Conflict(e.Error.Code, e.Error.Message)
}

// sending is a file as the body of a request.
type sending struct {
	r      io.Reader
	size   int64
	secret string
}

// invitation is what the panel tells a fresh Gocker that shall stand by.
type invitation struct {
	Token string `json:"token"` // its setup code
	news
}

// news is the sign of life.
type news struct {
	Secret string   `json:"secret"`
	From   string   `json:"from"` // the name of the panel's machine
	Runs   string   `json:"runs"` // the version of the panel
	After  int      `json:"after"`
	Signs  []string `json:"signs"`
	Others []string `json:"others"` // servers it can ask whether itself is online
}

// answer is what the standby says to that.
type answer struct {
	Mark    string `json:"mark"` // of the copy it has
	At      int64  `json:"at"`
	Size    int64  `json:"size"`
	Version string `json:"version"`

	Problem core.Text `json:"problem,omitzero"` // why it cannot follow the version of the panel
}

func (s *Service) postStandby(c *gin.Context) {
	in := struct {
		Server string `json:"server"`
		Token  string `json:"token"`
		After  int    `json:"after"`
		Host   string `json:"host"`
		Port   int    `json:"port"`
		User   string `json:"user"`
	}{After: 5, Port: 22, User: "root"}
	if !httpx.Bind(c, &in) {
		return
	}
	if s.o.Neighbors == nil || s.o.Again == nil {
		httpx.Fail(c, errNoStandby)
		return
	}
	ctx := c.Request.Context()
	if _, on, err := s.standby(ctx); err != nil || on {
		if err == nil {
			err = core.Conflict("standby_there", core.T("There is a standby already. End that one first.", "Zaten bir yedek panel var. Önce onu kaldırın."))
		}
		httpx.Fail(c, err)
		return
	}
	in.Host, in.User = strings.TrimSpace(in.Host), strings.TrimSpace(in.User)
	if err := checkAfter(in.After); err != nil {
		httpx.Fail(c, err)
		return
	}
	key, err := s.o.Neighbors.Mirror(ctx, in.Server, in.Host, in.Port, in.User)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if in.Token = strings.TrimSpace(in.Token); in.Token == "" {
		if in.Token = s.o.Neighbors.SetupCode(ctx, in.Server); in.Token == "" {
			httpx.Fail(c, errStandbyCode)
			return
		}
	}
	name, _ := os.Hostname()
	secret := core.NewSecret(32)
	b := standby{Server: in.Server, After: in.After, Secret: s.st.Box.Seal(standbyScope, secret), Hash: hashOf(secret),
		Name: name, Host: in.Host, Port: in.Port, User: in.User, HostKey: key, Direct: s.o.Direct}
	for _, port := range s.o.Ports {
		if addr := net.JoinHostPort(in.Host, port); s.answersThere(ctx, in.Server, addr) {
			b.Signs = append(b.Signs, addr)
		}
	}
	if len(b.Signs) == 0 {
		b.Signs = []string{net.JoinHostPort(in.Host, strconv.Itoa(in.Port))}
	}
	hello, err := s.newsOf(ctx, b)
	if err == nil {
		err = s.askStandby(ctx, in.Server, in.Token, http.MethodPost, "/setup/standby", invitation{Token: in.Token, news: hello}, nil)
	}
	if err == nil {
		err = s.st.SetSetting(ctx, settingStandby, b)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.mu.Lock()
	s.beside = standbyState{began: time.Now()}
	s.mu.Unlock()
	s.audit(ctx, httpx.User(c), "panel.standby", "", map[string]any{"server": in.Server, "after": in.After})
	s.pokeStandby()
	httpx.OK(c, nil)
}

func checkAfter(n int) error {
	if n != 0 && (n < minAfter || n > maxAfter) {
		return errAfter
	}
	return nil
}

func (s *Service) answersThere(ctx context.Context, server, addr string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := s.o.Neighbors.From(ctx, server, addr)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func (s *Service) putStandby(c *gin.Context) {
	var in struct {
		After int `json:"after"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	b, on, err := s.standby(ctx)
	if err == nil && !on {
		err = errNoStandby
	}
	if err == nil {
		err = checkAfter(in.After)
	}
	if err == nil {
		b.After = in.After
		err = s.st.SetSetting(ctx, settingStandby, b)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "panel.standby", "", map[string]any{"server": b.Server, "after": b.After})
	s.pokeStandby()
	httpx.OK(c, nil)
}

// deleteStandby lets the other machine go. It has to know: otherwise it would take the silence for a failure.
func (s *Service) deleteStandby(c *gin.Context) {
	ctx := c.Request.Context()
	b, on, err := s.standby(ctx)
	if err == nil && !on {
		err = errNoStandby
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	secret, err := s.st.Box.Open(standbyScope, b.Secret)
	if err == nil {
		err = s.askStandby(ctx, b.Server, secret, http.MethodPost, "/standby/end", news{Secret: secret}, nil)
	}
	var e *core.Error
	gone := errors.As(err, &e) && e.Code == errNotMine.Code // it does not stand by any more
	if err != nil && !gone && c.Query("force") != "1" {
		httpx.Fail(c, core.Conflict("standby_silent", core.T(
			"The standby cannot be told that it is not needed any more. When it comes back it may take over by mistake, so delete Gocker there before you go on.",
			"Yedek panele artık gerekmediği söylenemiyor. Geri geldiğinde yanlışlıkla devralabilir, bu yüzden devam etmeden önce oradaki Gocker'ı silin.")).With(err))
		return
	}
	if err := s.drop(ctx, settingStandby); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.audit(ctx, httpx.User(c), "panel.standby.end", "", map[string]any{"server": b.Server})
	httpx.OK(c, nil)
}

func (s *Service) pokeStandby() {
	select {
	case s.soon <- struct{}{}:
	default:
	}
}

// keepStandby runs until ctx ends.
func (s *Service) keepStandby(ctx context.Context) {
	if s.o.Neighbors == nil || s.o.Again == nil {
		return
	}
	for ctx.Err() == nil {
		s.tellStandby(ctx)
		t := time.NewTimer(s.tm.news)
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-s.soon:
		}
		t.Stop()
	}
}

func (s *Service) newsOf(ctx context.Context, b standby) (news, error) {
	secret, err := s.st.Box.Open(standbyScope, b.Secret)
	if err != nil {
		return news{}, err
	}
	n := news{Secret: secret, From: b.Name, Runs: s.o.Version, After: b.After, Signs: b.Signs, Others: []string{}}
	rows, err := s.st.DB.QueryContext(ctx, `SELECT host, port FROM servers WHERE id<>? ORDER BY id LIMIT 20`, b.Server)
	if err != nil {
		return n, err
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		var port int
		if err := rows.Scan(&host, &port); err != nil {
			return n, err
		}
		n.Others = append(n.Others, net.JoinHostPort(host, strconv.Itoa(port)))
	}
	return n, rows.Err()
}

// tellStandby gives a sign of life, and a new copy when something changed.
func (s *Service) tellStandby(ctx context.Context) {
	b, on, err := s.standby(ctx)
	if err != nil || !on {
		logIf("standby not looked up", err)
		return
	}
	n, err := s.newsOf(ctx, b)
	var a answer
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		err = s.askStandby(ctx, b.Server, n.Secret, http.MethodPost, "/standby/news", n, &a)
		cancel()
	}
	if ctx.Err() != nil {
		return
	}
	var e *core.Error
	if errors.As(err, &e) && e.Code == errReplaced.Code {
		s.giveWay()
		return
	}
	if err == nil {
		s.mu.Lock()
		s.beside.contact, s.beside.mark, s.beside.copied, s.beside.size, s.beside.version = core.Now(), a.Mark, a.At, a.Size, a.Version
		s.mu.Unlock()
		err = s.copyToStandby(ctx, b, n.Secret, a)
		if e := (*core.Error)(nil); errors.As(err, &e) && e.Code == errNewerPanel.Code && a.Version != s.o.Version {
			err = core.Conflict("standby_older", core.Join(" ", core.Tf("Gocker on that server is older (%s) and cannot read what this one (%s) writes. It updates itself within a few minutes.",
				"O sunucudaki Gocker daha eski (%s) ve bunun (%s) yazdığını okuyamıyor. Birkaç dakika içinde kendini günceller.", a.Version, s.o.Version), a.Problem)).With(err)
		}
	}
	if ctx.Err() != nil {
		return
	}
	s.standbyTrouble(ctx, b, err)
}

// standbyTrouble remembers what is wrong. When it lasts, people should know: they count on the standby.
func (s *Service) standbyTrouble(ctx context.Context, b standby, err error) {
	s.mu.Lock()
	now := &s.beside
	if err != nil && now.contact == 0 && time.Since(now.began) < time.Minute { // it is only just changing over
		s.mu.Unlock()
		time.AfterFunc(s.tm.look, s.pokeStandby)
		return
	}
	if err == nil {
		now.problem, now.since, now.told = core.Text{}, 0, false
		s.mu.Unlock()
		return
	}
	if now.problem = messageOf(err); now.since == 0 {
		now.since = core.Now()
		slog.Warn("the standby is not up to date", "err", err)
	}
	tell := !now.told && core.Now()-now.since >= s.tm.trouble.Milliseconds()
	now.told = now.told || tell
	why := now.problem
	s.mu.Unlock()
	if tell && s.o.Notify != nil {
		s.o.Notify.Notify(ctx, core.Event{Kind: core.EventServerDown, Severity: core.SeverityWarning, Link: "/settings",
			Title: core.T("The standby panel is not up to date", "Yedek panel güncel değil"), Body: why})
	}
}

// giveWay puts this panel to rest: the standby took over while it was away. Its apps go on, the new panel looks after
// them here as on any server.
func (s *Service) giveWay() {
	slog.Warn("the standby took over while this panel was away, so this one rests now")
	if err := lieDown(s.o.DataDir); err != nil {
		slog.Error("this panel cannot be put to rest", "err", err)
		return
	}
	s.o.Again()
}

// changeMark changes whenever somebody changes something, or a new version of an app goes live.
func (s *Service) changeMark(ctx context.Context) (string, error) {
	var a, n, d, f, u int64
	err := s.st.DB.QueryRowContext(ctx, `SELECT (SELECT COALESCE(MAX(id),0) FROM audit_log), (SELECT COUNT(*) FROM deployments), (SELECT COALESCE(MAX(created_at),0) FROM deployments),
		(SELECT COALESCE(MAX(finished_at),0) FROM deployments), (SELECT COUNT(*) FROM uploads)`).Scan(&a, &n, &d, &f, &u)
	return fmt.Sprintf("%d.%d.%d.%d.%d", a, n, d, f, u), err
}

// copyToStandby sends what the standby does not have yet, at most once a minute, less often when it is a lot of work;
// without any change once an hour, for the numbers and visits.
func (s *Service) copyToStandby(ctx context.Context, b standby, secret string, has answer) error {
	mark, err := s.changeMark(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	pause := max(s.tm.fresh, 20*s.beside.took)
	s.mu.Unlock()
	if age := s.now().Sub(time.UnixMilli(has.At)); has.At != 0 && (age >= 0 && age < pause || has.Mark == mark && age < time.Hour) {
		return nil
	}
	began := time.Now()
	root, err := s.openFolder()
	if err != nil {
		return err
	}
	defer root.Close()
	name, clean, err := s.workFolder(root, core.NewID("stb"))
	if err != nil {
		return err
	}
	defer clean()
	work := filepath.Join(s.folder, name)
	apps, err := s.st.Apps(ctx)
	if err != nil {
		return err
	}
	m := newManifest(kindMove, s.now())
	m.Move = &manifestMove{From: b.Name, Apps: []movedApp{}, Standby: true}
	files := map[string]string{}
	if err := s.gather(ctx, &m, files, apps, work); err != nil {
		return err
	}
	offer := struct {
		Secret   string   `json:"secret"`
		Mark     string   `json:"mark"`
		Manifest manifest `json:"manifest"`
	}{secret, mark, m}
	for range 2 {
		var out struct {
			Missing []string `json:"missing"`
		}
		if err := s.askStandby(ctx, b.Server, secret, http.MethodPost, "/standby/copy", offer, &out); err != nil {
			return err
		}
		if len(out.Missing) == 0 {
			s.mu.Lock()
			s.beside.copied, s.beside.mark, s.beside.size, s.beside.took = timeOf(&m), mark, int64(m.size()), time.Since(began)
			s.mu.Unlock()
			return nil
		}
		for _, sum := range out.Missing {
			if err := s.sendFile(ctx, b.Server, secret, sum, m, files); err != nil {
				return err
			}
		}
	}
	return errors.New("the standby says that it did not get what was sent")
}

func (s *Service) sendFile(ctx context.Context, server, secret, sum string, m manifest, files map[string]string) error {
	for _, v := range m.Files {
		if v.SHA256 != sum {
			continue
		}
		f, err := os.Open(files[v.Name])
		if err != nil {
			return err
		}
		defer f.Close()
		return s.askStandby(ctx, server, secret, http.MethodPut, "/standby/file/"+url.PathEscape(sum), &sending{f, v.Size, secret}, nil)
	}
	return errors.New("the standby asks for a file that is not part of the copy")
}

var errReplaced = core.Conflict("replaced", core.T(
	"This machine took over from the panel that asks.", "Bu makine, soran panelin yerini aldı."))

// staleNews answers a panel that this one took over from. Nobody else learns anything.
func (s *Service) staleNews(c *gin.Context) {
	var in news
	if !read(c, &in) {
		return
	}
	var r replaced
	there, err := s.st.Setting(c.Request.Context(), settingReplaced, &r)
	switch {
	case err != nil:
		httpx.Fail(c, err)
	case there && r.Hash != "" && r.Hash == hashOf(in.Secret):
		httpx.Fail(c, errReplaced)
	default:
		httpx.Fail(c, errNotMine)
	}
}

// read takes a JSON body like httpx.Bind, but the other panel may be newer and say more than this one knows.
func read(c *gin.Context, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<20)).Decode(v); err != nil {
		httpx.Fail(c, core.Bad("", "bad_json", core.T("This could not be read.", "Bu okunamadı.")).With(err))
		return false
	}
	return true
}

// becomeStandby makes a Gocker that nobody has set up yet the standby of the panel that asks.
func (s *Service) becomeStandby(c *gin.Context) {
	var in invitation
	if !read(c, &in) || !s.newcomer(c, in.Token) {
		return
	}
	if len(in.Secret) < 32 || checkAfter(in.After) != nil || len(in.Signs) == 0 {
		httpx.Fail(c, errAfter)
		return
	}
	if err := beginWatch(s.o.DataDir, in.news); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, nil)
	time.AfterFunc(s.tm.leave, s.o.Again)
}
