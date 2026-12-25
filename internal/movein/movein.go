// Package movein reads the apps of another panel through its public API, so that they can be made here with one click.
// It only ever reads there. The key for it is used for the requests and kept nowhere.
package movein

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// The panels that can be read.
const (
	Coolify = "coolify"
	Dokploy = "dokploy"
)

// What an item becomes here.
const (
	KindApp      = "app"
	KindCompose  = "compose"
	KindDatabase = "database"
)

// Item is one app of the other panel in our words.
type Item struct {
	ID          string // in the other panel
	Kind        string
	Name        string
	Project     string
	Environment string
	Host        string // what other apps call it over there
	Server      string // of the other panel on which it runs, "" for the machine of the panel itself

	Source   string // as in core.App
	Template string // of a database
	Image    string
	Repo     string // address of the repository, for core.SourceGit
	RepoKey  string `json:"-"` // the private key it is read with, when the old panel hands it out; never logged or shown
	Compose  Compose
	App      core.App // the other settings
	Env      []core.EnvVar
	Volumes  []core.Volume
	Files    []core.ConfigFile
	Domains  []core.Domain // Host, HTTPS, Service and Port count
	Tasks    []core.Task

	Notes   []core.Text // what is different here or still to do
	Blocked core.Text   // why it cannot come along

	folder, root string // where the old panel keeps the files of a compose project, and what its relative paths begin at
}

// Compose is what an item of several containers has on top.
type Compose struct {
	File string // in the repository
	Text string
}

func (i *Item) places(panel string) {
	switch {
	case i.Kind != KindCompose || i.Host == "":
	case panel == Dokploy:
		i.folder = "/etc/dokploy/compose/" + i.Host
		i.root = path.Join(i.folder, "code", path.Dir(i.Compose.File))
	case i.Source == core.SourceGit:
		i.folder = "/data/coolify/applications/" + i.Host
		i.root = i.folder
	default:
		i.folder = "/data/coolify/services/" + i.Host
		i.root = i.folder
	}
}

func (i *Item) note(t core.Text) {
	if !slices.ContainsFunc(i.Notes, func(n core.Text) bool { return n.EN == t.EN }) {
		i.Notes = append(i.Notes, t)
	}
}

// Result is everything the other panel told.
type Result struct {
	Items []Item
	Notes []core.Text // about all of them
}

const (
	maxItems  = 300
	maxAnswer = 32 << 20
	parallel  = 4
	maxWait   = 70 * time.Second // when the other panel asks for a pause: they count requests by the minute
)

var (
	errAddress = core.Bad("url", "bad_address", core.T(
		"Write the address of the other panel as you see it in the browser, for example https://panel.example.com or http://203.0.113.5:8000.",
		"Öteki panelin adresini tarayıcıda gördüğünüz gibi yazın, örneğin https://panel.example.com ya da http://203.0.113.5:8000."))
	errPanel = core.Bad("panel", "bad_panel", core.T("Choose the panel your apps are in now.", "Uygulamalarınızın şu anda bulunduğu paneli seçin."))
	errNoKey = core.Bad("key", "missing_key", core.T("Paste the API key of the other panel.", "Öteki panelin API anahtarını yapıştırın."))
	errKey   = core.Bad("key", "bad_key", core.T(
		"The other panel does not accept this key. Copy it again, or make a new one there.",
		"Öteki panel bu anahtarı kabul etmiyor. Yeniden kopyalayın ya da orada yeni bir tane oluşturun."))
	errAway = core.Unavailable("panel_away", core.T(
		"The other panel does not answer at this address. Is it running, and does this machine reach it?",
		"Öteki panel bu adreste yanıt vermiyor. Çalışıyor mu, bu makine ona ulaşabiliyor mu?"))
	errMoved = core.Bad("url", "address_moved", core.T(
		"This address leads on to another one. Write that one here, usually it begins with https://.",
		"Bu adres başka bir adrese yönlendiriyor. Buraya onu yazın, genellikle https:// ile başlar."))
	errOther = core.Bad("url", "other_panel", core.T(
		"Something answers at this address, but not the API of the panel you chose. Check the address and the choice, and whether the API is switched on there.",
		"Bu adreste bir şey yanıt veriyor ama seçtiğiniz panelin API'si değil. Adresi ve seçimi, orada API'nin açık olup olmadığını kontrol edin."))
	errTooMany = core.Conflict("too_many_apps", core.Tf(
		"The other panel holds more than %d apps. Use a key that sees only some of them.",
		"Öteki panelde %d uygulamadan fazlası var. Yalnızca bir kısmını gören bir anahtar kullanın.", maxItems))
	errSlow = core.Unavailable("panel_slow", core.T(
		"The other panel allows this key only a few requests, and they are used up for now. Make a key there without that limit, or try again later.",
		"Öteki panel bu anahtarla az sayıda isteğe izin veriyor ve şimdilik hepsi kullanıldı. Orada bu sınırı olmayan bir anahtar oluşturun ya da daha sonra yeniden deneyin."))
)

// Read asks the panel for its apps. Only those that want tells are asked about in detail; the others keep just their
// name and host. nil means all of them.
func Read(ctx context.Context, panel, address, key string, want func(id string) bool) (Result, error) {
	if panel != Coolify && panel != Dokploy {
		return Result{}, errPanel
	}
	base, err := clean(address)
	if err != nil {
		return Result{}, err
	}
	if key = strings.TrimSpace(key); key == "" {
		return Result{}, errNoKey
	}
	if len(key) > 1000 || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return Result{}, errKey
	}
	if want == nil {
		want = func(string) bool { return true }
	}
	way := http.DefaultTransport.(*http.Transport).Clone()
	way.DialContext = (&net.Dialer{Timeout: 15 * time.Second, Control: httpx.NotHidden}).DialContext
	c := &client{base: base, http: &http.Client{
		Timeout: 40 * time.Second, Transport: way,
		// Another address must not get the key.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	defer c.http.CloseIdleConnections()
	var out Result
	if panel == Coolify {
		c.base += "/api/v1"
		c.header, c.value = "Authorization", "Bearer "+key
		out, err = readCoolify(ctx, c, want)
	} else {
		c.base += "/api"
		c.header, c.value = "x-api-key", key
		out, err = readDokploy(ctx, c, want)
	}
	if err != nil {
		return Result{}, err
	}
	for n := range out.Items {
		out.Items[n].places(panel)
		if i := &out.Items[n]; i.Kind == KindCompose && i.Blocked.IsZero() {
			i.note(noteProject)
		} else if i.Kind == KindApp && !i.App.Web { // the port is often only the panel's default, and nothing listens there
			i.App.Port, i.App.HealthPath = 0, ""
		}
	}
	slices.SortStableFunc(out.Items, func(a, b Item) int {
		return strings.Compare(strings.ToLower(a.Project+"\x00"+a.Environment+"\x00"+a.Name), strings.ToLower(b.Project+"\x00"+b.Environment+"\x00"+b.Name))
	})
	return out, nil
}

// clean takes an address as people copy it from the browser, with the page they are on.
func clean(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw != "" && !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || len(raw) > 500 {
		return "", errAddress
	}
	return u.Scheme + "://" + u.Host, nil
}

// client reads from one panel.
type client struct {
	base, header, value string
	http                *http.Client
}

// errMissing says that a panel, perhaps an older one, does not have this question.
var errMissing = errors.New("movein: not there")

func (c *client) get(ctx context.Context, path string, out any) error {
	for tries := 0; ; tries++ {
		wait, err := c.once(ctx, path, out)
		if err != nil || wait == 0 {
			return err
		}
		if wait > maxWait || tries == 3 {
			return errSlow
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(wait):
		}
	}
}

// extra asks for something an app can do without: the key may not be allowed to see it, or the panel does not know it.
func (c *client) extra(ctx context.Context, path string, out any) error {
	err := c.get(ctx, path, out)
	if errors.Is(err, errMissing) || errors.Is(err, errKey) || errors.Is(err, errOther) {
		return nil
	}
	return err
}

func (c *client) once(ctx context.Context, path string, out any) (wait time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set(c.header, c.value)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "gocker")
	res, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, errAway.With(err)
	}
	defer res.Body.Close()
	status := fmt.Errorf("movein: status %d for %s", res.StatusCode, strings.SplitN(path, "?", 2)[0])
	switch {
	case res.StatusCode == http.StatusTooManyRequests:
		n, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		return time.Duration(max(n, 2)) * time.Second, nil
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return 0, errKey.With(status)
	case res.StatusCode == http.StatusNotFound:
		return 0, errMissing
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return 0, errMoved.With(status)
	case res.StatusCode >= 500:
		return 0, errAway.With(status)
	case res.StatusCode != http.StatusOK:
		return 0, errOther.With(status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(out); err != nil {
		return 0, errOther.With(err)
	}
	return 0, nil
}

// each runs f for every number below n, a few at a time, and returns the first error.
func each(ctx context.Context, n int, f func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan struct{}, parallel)
	for i := range n {
		slots <- struct{}{}
		if ctx.Err() != nil {
			break
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if err := f(ctx, i); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

// text is a value that some versions of a panel send as a number or leave out.
type text string

func (t *text) UnmarshalJSON(b []byte) error {
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	switch v := v.(type) {
	case string:
		*t = text(v)
	case float64:
		*t = text(strconv.FormatFloat(v, 'f', -1, 64))
	case bool:
		*t = text(strconv.FormatBool(v))
	default:
		*t = ""
	}
	return nil
}

func (t text) s() string { return strings.TrimSpace(string(t)) }

func (t text) yes() bool { return t == "true" || t == "1" }

func (t text) n() int { n, _ := strconv.Atoi(t.s()); return n }
