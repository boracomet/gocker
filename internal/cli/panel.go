package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	callTime = time.Minute // the first security check of a machine takes a while
	maxError = 64 << 10

	// Small on purpose: read into memory, an answer can become a hundred times larger.
	maxAnswer    = 2 << 20
	maxVariables = 8 << 20 // the panel allows 200 with 32 KB each
	maxFindings  = 4 << 20 // it sends at most 1000
)

// tokenShape is wider than what the panel makes today and still safe inside a header.
var tokenShape = lazyre.New(`^gkr_[A-Za-z0-9_-]{16,200}$`)

// panel is one signed-in connection.
type panel struct {
	base    string // API endpoint
	address string // browser address
	local   bool   // uses the pinned local endpoint
	token   string
	fromEnv bool // the key comes from GOCKER_TOKEN
	agent   string
	http    *http.Client
}

func (s *session) newPanel(address, token string, fromEnv bool) (*panel, error) {
	base, err := parseAddress(address)
	if err != nil {
		return nil, err
	}
	if !tokenShape.MatchString(token) {
		if fromEnv {
			return nil, problem("bad_token", "GOCKER_TOKEN does not hold an API key. A key starts with gkr_.", "GOCKER_TOKEN bir API anahtarı içermiyor. Anahtarlar gkr_ ile başlar.")
		}
		return nil, problem("bad_token", "This does not look like an API key. A key starts with gkr_ and is shown once, when you create it.", "Bu bir API anahtarına benzemiyor. Anahtarlar gkr_ ile başlar ve yalnızca oluşturduğunuzda bir kez gösterilir.")
	}
	t := &http.Transport{
		DisableCompression:  true, // a compressed live log arrives in lumps
		TLSHandshakeTimeout: 10 * time.Second,
		IdleConnTimeout:     30 * time.Second,
		MaxIdleConnsPerHost: 4,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		Proxy:               http.ProxyFromEnvironment,
	}
	if strings.HasPrefix(base, "http://") {
		t.DialContext, t.Proxy = s.dialPrivate, nil // a proxy would see the key
	}
	return &panel{base: base, address: base, token: token, fromEnv: fromEnv, agent: "gocker-cli/" + s.Version, http: &http.Client{
		Transport:     t,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// get asks for an answer and reads it into out, which may be nil. The answer itself is for --json.
func (p *panel) get(ctx context.Context, path string, out any) ([]byte, error) {
	return p.call(ctx, http.MethodGet, path, nil, out)
}

func (p *panel) call(ctx context.Context, method, path string, in, out any) ([]byte, error) {
	limited, cancel := context.WithTimeout(ctx, callTime)
	defer cancel()
	res, err := p.send(limited, method, path, in, "application/json")
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, err
	}
	defer res.Body.Close()
	limit := maxAnswer
	switch {
	case strings.HasSuffix(path, "/env"):
		limit = maxVariables
	case strings.HasSuffix(path, "/scan"):
		limit = maxFindings
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(limit)+1))
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case err != nil:
		return nil, p.unreachable(err)
	case len(raw) > limit:
		return nil, errNotGocker
	case out == nil:
		return raw, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, errNotGocker.With(err)
	}
	return raw, nil
}

// upload sends a file of any length and reads the answer into out. It ends when nothing moves any more.
func (p *panel) upload(ctx context.Context, path string, body io.Reader, out any) error {
	limited, cancel := context.WithCancel(ctx)
	defer cancel()
	moving := time.AfterFunc(sendSilence, cancel)
	defer moving.Stop()
	src := &watched{r: body, moved: func() { moving.Reset(sendSilence) }}
	res, err := p.send(limited, http.MethodPost, path, src, "application/json")
	if err != nil {
		var known *core.Error
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.As(src.failed(), &known): // our own side: a file could not be read
			return known
		}
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer+1))
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case err != nil:
		return p.unreachable(err)
	case len(raw) > maxAnswer:
		return errNotGocker
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errNotGocker.With(err)
	}
	return nil
}

// watched is a body that tells when it moves and remembers why it could not be read.
type watched struct {
	r     io.Reader
	moved func()
	mu    sync.Mutex
	err   error
}

func (w *watched) Read(b []byte) (int, error) {
	n, err := w.r.Read(b)
	w.moved()
	if err != nil && !errors.Is(err, io.EOF) {
		w.mu.Lock()
		w.err = err
		w.mu.Unlock()
	}
	return n, err
}

func (w *watched) failed() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// send makes a request and turns every answer that is not a success into an error. The caller closes the body.
func (p *panel) send(ctx context.Context, method, path string, in any, accept string) (*http.Response, error) {
	var body io.Reader
	kind := "application/json"
	switch in := in.(type) {
	case nil:
	case io.Reader:
		body, kind = in, "application/octet-stream"
	default:
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+"/api/v1"+path, body)
	if err != nil {
		return nil, errAddress
	}
	if in != nil {
		req.Header.Set("Content-Type", kind)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Authorization", "Bearer "+p.token)
	req.Header.Set("User-Agent", p.agent)
	res, err := p.http.Do(req)
	if err != nil {
		return nil, p.unreachable(err)
	}
	if res.StatusCode == http.StatusOK {
		return res, nil
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return nil, p.movedTo(res)
	}
	return nil, p.refused(method, res)
}

var errNotGocker = problem("not_gocker",
	"Something answered at this address, but not the way a Gocker panel does. Check the address, or update this program: gocker version",
	"Bu adreste bir şey yanıt verdi ama bir Gocker paneli gibi değil. Adresi kontrol edin ya da bu programı güncelleyin: gocker version")

var mayNotChange = core.T(
	"This is not allowed: either your role does not permit it, or your key may only look. For a key that can change things, turn off “May only look, not change” when you create it.",
	"Buna izin yok: ya rolünüz izin vermiyor ya da anahtarınız yalnızca bakabiliyor. Değişiklik yapabilen bir anahtar için oluştururken “Yalnızca bakabilir, değiştiremez” seçeneğini kapatın.")

// refused explains an error answer.
func (p *panel) refused(method string, res *http.Response) *core.Error {
	var body struct {
		Error struct {
			Code    string    `json:"code"`
			Message core.Text `json:"message"`
		} `json:"error"`
	}
	raw, _ := io.ReadAll(io.LimitReader(res.Body, maxError))
	if json.Unmarshal(raw, &body) != nil || body.Error.Code == "" {
		switch res.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			e := p.tunnelHint()
			e.Status = res.StatusCode
			return e
		}
		e := *errNotGocker
		e.Status = res.StatusCode
		return &e
	}
	e := &core.Error{Status: res.StatusCode, Code: body.Error.Code, Message: body.Error.Message}
	switch {
	case e.Status == http.StatusUnauthorized && p.fromEnv:
		e.Message = core.T(
			"The panel does not accept the key in GOCKER_TOKEN. It may have expired or been deleted. Create a new one in the panel: Settings → Devices and keys → New key.",
			"Panel, GOCKER_TOKEN içindeki anahtarı kabul etmiyor. Süresi dolmuş ya da silinmiş olabilir. Panelde yenisini oluşturun: Ayarlar → Oturumlar ve anahtarlar → Yeni anahtar.")
	case e.Status == http.StatusUnauthorized:
		e.Message = core.Tf(
			"The panel does not accept your key. It may have expired or been deleted. Create a new one in the panel (Settings → Devices and keys → New key), then: gocker login %s",
			"Panel anahtarınızı kabul etmiyor. Süresi dolmuş ya da silinmiş olabilir. Panelde yenisini oluşturun (Ayarlar → Oturumlar ve anahtarlar → Yeni anahtar), sonra: gocker login %s", p.base)
	case e.Code == core.ErrForbidden.Code && method != http.MethodGet:
		e.Message = mayNotChange
	case e.Message.IsZero():
		e.Message = core.T("The panel refused this without saying why.", "Panel bunu bir neden belirtmeden reddetti.")
	}
	return e
}

// movedTo never follows: the key must not travel to an address nobody chose.
func (p *panel) movedTo(res *http.Response) *core.Error {
	to, err := res.Location()
	if err != nil || to.Host == "" || to.Scheme != "https" && to.Scheme != "http" {
		return errNotGocker
	}
	next := word(to.Scheme + "://" + to.Host)
	return problem("moved",
		"This address sends visitors on to %s. Your key was not sent there. If that is your panel: gocker login %[1]s",
		"Bu adres ziyaretçileri %s adresine yönlendiriyor. Anahtarınız oraya gönderilmedi. Orası sizin panelinizse: gocker login %[1]s", next)
}

// unreachable explains why there was no answer at all.
func (p *panel) unreachable(err error) *core.Error {
	var known *core.Error
	var cert *tls.CertificateVerificationError
	var dns *net.DNSError
	switch {
	case errors.As(err, &known):
		return known
	case p.local:
		return errLocalIdentity.With(err)
	case errors.As(err, &cert):
		return problem("bad_certificate",
			"The certificate of %s cannot be trusted, so we did not send your key. Check the address. A new domain can need a few minutes until its certificate is ready.",
			"%s adresinin sertifikasına güvenilemiyor, bu yüzden anahtarınızı göndermedik. Adresi kontrol edin. Yeni bir alan adının sertifikasının hazır olması birkaç dakika sürebilir.", p.base).With(err)
	case errors.Is(err, http.ErrSchemeMismatch):
		return problem("not_https",
			"%s does not speak https. If the panel is on this machine, in your own network or behind a tunnel, write http:// in front of the address.",
			"%s https ile konuşmuyor. Panel bu makinede, kendi ağınızda ya da bir tünelin arkasındaysa adresin başına http:// yazın.", p.base).With(err)
	case errors.As(err, &dns) && dns.IsNotFound:
		return problem("unknown_host", "There is no server called %s. Check the address for typing mistakes.", "%s adında bir sunucu yok. Adresi yazım hatalarına karşı kontrol edin.", word(dns.Name)).With(err)
	}
	return p.tunnelHint().With(err)
}

func (p *panel) tunnelHint() *core.Error {
	port, local := panelPort, false
	if u, err := url.Parse(p.base); err == nil {
		local = isLocalName(u.Hostname()) || net.ParseIP(u.Hostname()).IsLoopback()
		if local && u.Port() != "" {
			port = u.Port()
		}
	}
	e := problem("unreachable",
		"The panel at %s does not answer. Is Gocker running? If it is on another server that only answers locally, open a tunnel in another window and keep it open:\n\n  ssh -o ExitOnForwardFailure=yes -L %s:127.0.0.1:%s YOUR-USER@YOUR-SERVER",
		"%s adresindeki panel yanıt vermiyor. Gocker çalışıyor mu? Yalnızca kendi içinden erişilen başka bir sunucudaysa başka bir pencerede bir tünel açıp açık bırakın:\n\n  ssh -o ExitOnForwardFailure=yes -L %s:127.0.0.1:%s KULLANICINIZ@SUNUCUNUZ",
		p.base, port, panelPort)
	if !local {
		e.Message = core.Join("\n\n", e.Message, core.Tf("Then: gocker login http://127.0.0.1:%s", "Sonra: gocker login http://127.0.0.1:%s", port))
	}
	return e
}
