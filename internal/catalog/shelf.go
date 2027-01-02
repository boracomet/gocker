package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const (
	ownPrefix    = "own_"
	listPrefix   = "list_"
	listSetting  = "catalog.list"
	maxListBytes = 2 << 20
	listAge      = time.Hour // then the list is read again when somebody opens the page
	listTime     = 5 * time.Second
)

// Options configures NewShelf.
type Options struct {
	Store   *store.Store
	Audit   core.Auditor
	Confirm gin.HandlerFunc
}

// Shelf is everything people can start with one click: what comes with Gocker, what was saved here, and the list of the
// owner. The last two stay in the database, so they cost no memory while nobody looks.
type Shelf struct {
	o    Options
	http *http.Client
	mu   sync.Mutex // one reading of the list at a time
}

// NewShelf returns the shelf of a panel.
func NewShelf(o Options) *Shelf {
	dial := &net.Dialer{Timeout: listTime, Control: httpx.NotHidden}
	return &Shelf{o: o, http: &http.Client{
		Transport: &http.Transport{DialContext: dial.DialContext, TLSHandshakeTimeout: listTime, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: true},
		CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if r.URL.Scheme != "https" || len(via) > 3 {
				return errors.New("a redirect that leads nowhere good")
			}
			return nil
		},
	}}
}

// Routes implements httpx.Module.
func (s *Shelf) Routes(_, api *gin.RouterGroup) {
	manage := httpx.Need(core.CapSettings)
	api.GET("/catalog", s.show)
	api.POST("/catalog", manage, s.save)
	api.DELETE("/catalog/:id", manage, s.remove)
	api.GET("/catalog/list", manage, s.showList)
	api.PUT("/catalog/list", s.needOwner, s.o.Confirm, s.setList)
	api.POST("/catalog/list/read", manage, s.readAgain)
}

// Get returns one ready-made app, wherever it comes from.
func (s *Shelf) Get(id string) (Template, bool) {
	from, ok := origin(id)
	if !ok {
		return Get(id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), listTime)
	defer cancel()
	var sealed string
	err := s.o.Store.DB.QueryRowContext(ctx, `SELECT body_enc FROM recipes WHERE id=?`, id).Scan(&sealed)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			slog.Warn("ready-made app not read", "id", id, "err", err)
		}
		return Template{}, false
	}
	t, err := s.open(id, from, sealed)
	if err != nil {
		slog.Warn("ready-made app not understood", "id", id, "err", err)
		return Template{}, false
	}
	return t, true
}

func origin(id string) (from string, ok bool) {
	switch {
	case strings.HasPrefix(id, ownPrefix):
		return "own", true
	case strings.HasPrefix(id, listPrefix):
		return "list", true
	}
	return "", false
}

func scope(id string) string { return "recipe:" + id }

func (s *Shelf) open(id, from, sealed string) (Template, error) {
	raw, err := s.o.Store.Box.Open(scope(id), sealed)
	if err != nil {
		return Template{}, err
	}
	var r recipe
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return Template{}, err
	}
	return r.template(id, from)
}

func (s *Shelf) insert(ctx context.Context, db execer, id string, r recipe, place int, by string) error {
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `INSERT INTO recipes (id, body_enc, place, created_by, created_at) VALUES (?,?,?,?,?)`,
		id, s.o.Store.Box.Seal(scope(id), string(raw)), place, by, core.Now())
	return err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func (s *Shelf) show(c *gin.Context) {
	ctx := c.Request.Context()
	s.refresh(ctx)
	more, err := s.kept(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": slices.Concat(more, all, elsewhere)})
}

// kept returns what does not come with Gocker: first what was saved here, then the list in its own order.
func (s *Shelf) kept(ctx context.Context) ([]Template, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, body_enc FROM recipes ORDER BY place, created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Template
	for rows.Next() {
		var id, sealed string
		if err := rows.Scan(&id, &sealed); err != nil {
			return nil, err
		}
		from, _ := origin(id)
		t, err := s.open(id, from, sealed)
		if err != nil { // the others can still be used
			slog.Warn("ready-made app not understood", "id", id, "err", err)
			continue
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

var (
	errNoCopy = core.Conflict("not_a_recipe", core.T(
		"Only apps from an image, a compose file or this list can become ready-made apps. The code of this one lies somewhere else.",
		"Yalnızca bir imajdan, bir compose dosyasından ya da bu listeden gelen uygulamalar hazır uygulama olabilir. Bunun kodu başka bir yerde duruyor."))
	errReaches = core.Conflict("recipe_trusted", core.T(
		"This app may use the machine itself. A ready-made app never may, so it would not start.",
		"Bu uygulama makinenin kendisini kullanabiliyor. Hazır bir uygulama bunu yapamaz, bu yüzden başlamazdı."))
	errHasFiles = core.Conflict("recipe_files", core.T(
		"This app has config files of its own, and a ready-made app cannot bring those along yet. Put their content into variables or into the compose file first.",
		"Bu uygulamanın kendi yapılandırma dosyaları var ve hazır bir uygulama onları henüz yanında getiremez. Önce içeriklerini değişkenlere ya da compose dosyasına taşıyın."))
)

type saveBody struct {
	AppID       string   `json:"appId"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Make        []string `json:"make"` // variables that every new app gets a random value for
	Ask         []string `json:"ask"`  // variables people are asked for; secret ones always are, unless they are in Make
}

// save makes a ready-made app from one that runs here.
func (s *Shelf) save(c *gin.Context) {
	var b saveBody
	if !httpx.Bind(c, &b) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	app, err := s.o.Store.App(ctx, b.AppID)
	if err == nil && p.LevelOn(app) < core.LevelView {
		err = core.ErrNotFound
	} else if err == nil && (p.LevelOn(app) < core.LevelManage || p.ReadOnly) {
		err = core.ErrForbidden
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := s.from(ctx, app, b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	id := core.NewID(strings.TrimSuffix(ownPrefix, "_"))
	t, err := r.check(id, "own")
	if err == nil {
		err = s.insert(ctx, s.o.Store.DB, id, r, 0, p.UserID)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "catalog.save", "recipe", id, map[string]any{"name": t.Name, "app": app.Name})
	httpx.OK(c, gin.H{"item": t})
}

func (s *Shelf) from(ctx context.Context, app core.App, b saveBody) (recipe, error) {
	r := recipe{
		Name: b.Name, Description: words{EN: b.Description, TR: b.Description}, Memory: app.MemoryMB,
		Port: app.Port, Inside: !app.Web, Health: app.HealthPath, Like: app.TemplateID,
	}
	if own, ok := s.Get(app.TemplateID); ok {
		r.Icon, r.Memory, r.Minutes = own.Icon, max(r.Memory, own.MemoryMB), int(own.StartTime/time.Minute)
	}
	switch app.Source {
	case core.SourceImage, core.SourceTemplate:
		r.Image, r.Command, r.Before, r.Volumes = app.Image, app.RunCmd, app.BeforeCmd, map[string]string{}
		vols, err := s.o.Store.Volumes(ctx, app.ID)
		if err != nil {
			return r, err
		}
		for _, v := range vols {
			r.Volumes[v.Name] = v.Path
		}
	case core.SourceCompose:
		if app.Compose.Trusted {
			return r, errReaches
		}
		text, err := s.o.Store.ComposeText(ctx, app.ID)
		if err != nil {
			return r, err
		}
		r.Compose, r.Service = text, app.Compose.Service
	default:
		return r, errNoCopy
	}
	files, err := s.o.Store.ConfigFiles(ctx, app.ID)
	if err != nil {
		return r, err
	}
	if len(files) > 0 {
		return r, errHasFiles
	}
	env, err := s.o.Store.Env(ctx, app.ID)
	if err != nil {
		return r, err
	}
	sets, err := s.o.Store.SetEnvOf(ctx, app)
	if err != nil {
		return r, err
	}
	for _, e := range sets { // like shared ones: whoever makes an app from it types a value
		if !slices.ContainsFunc(env, func(o core.EnvVar) bool { return o.Key == e.Key }) {
			env = append(env, core.EnvVar{Key: e.Key, Secret: e.Secret, Shared: "set"})
		}
	}
	for _, e := range env {
		if e.Value == "" && !e.Secret && e.Shared == "" && !slices.Contains(slices.Concat(b.Make, b.Ask), e.Key) {
			continue // the same as if it were not there, and nobody should have to fill it in
		}
		v := variable{Name: e.Key, Secret: e.Secret, Make: slices.Contains(b.Make, e.Key), Lines: strings.Contains(e.Value, "\n")}
		v.Ask = !v.Make && (e.Secret || e.Shared != "" || slices.Contains(b.Ask, e.Key))
		if !e.Secret && !v.Make && e.Shared == "" {
			v.Value = scalar(e.Value)
		}
		r.Variables = append(r.Variables, v)
	}
	return r, nil
}

func (s *Shelf) remove(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	res, err := s.o.Store.DB.ExecContext(ctx, `DELETE FROM recipes WHERE id=? AND place=0`, id)
	if err == nil {
		if n, _ := res.RowsAffected(); n == 0 {
			err = core.ErrNotFound
		}
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "catalog.delete", "recipe", id, nil)
	httpx.OK(c, gin.H{})
}

// list is what we know about the list of the owner.
type list struct {
	URL      string      `json:"url"`
	ReadAt   int64       `json:"readAt"`   // when it last worked
	TriedAt  int64       `json:"triedAt"`  // and when we last asked
	Problem  *core.Text  `json:"problem"`  // why it did not work the last time; the apps from before stay
	Problems []core.Text `json:"problems"` // what is wrong with single apps
}

func (s *Shelf) list(ctx context.Context) (list, error) {
	l := list{Problems: []core.Text{}}
	_, err := s.o.Store.Setting(ctx, listSetting, &l)
	return l, err
}

var (
	errListOwner = &core.Error{Status: 403, Code: "owner_only", Message: core.T(
		"Only an owner can choose where the list of ready-made apps comes from, because everybody here can start what is in it.",
		"Hazır uygulama listesinin nereden geleceğini yalnızca bir sahip seçebilir, çünkü içindekileri buradaki herkes başlatabilir.")}
	errListURL = core.Bad("url", "bad_url", core.T(
		"Write a whole address that begins with https:// and that everybody can open without a password.",
		"https:// ile başlayan ve herkesin şifresiz açabildiği tam bir adres yazın."))
	errListAway = core.Bad("url", "list_unreachable", core.T(
		"We could not read the list. Open its address in your browser: it must show the file itself.",
		"Liste okunamadı. Adresini tarayıcınızda açın: dosyanın kendisini göstermeli."))
	errListBig = core.Bad("url", "list_too_long", core.Tf("The list may have at most %d MB.", "Liste en fazla %d MB olabilir.", maxListBytes>>20))
)

func (s *Shelf) needOwner(c *gin.Context) {
	if p := httpx.User(c); !p.IsOwner() || p.TokenID != "" && !p.Full {
		httpx.Fail(c, errListOwner)
	}
}

func (s *Shelf) showList(c *gin.Context) {
	l, err := s.list(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, l)
}

func (s *Shelf) setList(c *gin.Context) {
	var b struct {
		URL string `json:"url"`
	}
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	address := strings.TrimSpace(b.URL)
	if u, err := url.Parse(address); address != "" && (err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || len(address) > 500) {
		httpx.Fail(c, errListURL)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	l := list{Problems: []core.Text{}}
	var err error
	if address == "" {
		err = s.replace(ctx, l, nil)
	} else {
		l.URL = address
		l, err = s.read(ctx, l) // a wrong address changes nothing
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "catalog.list", "settings", "", map[string]any{"url": address})
	httpx.OK(c, l)
}

func (s *Shelf) readAgain(c *gin.Context) {
	ctx := c.Request.Context()
	s.mu.Lock()
	defer s.mu.Unlock()
	l, err := s.list(ctx)
	if err == nil && l.URL != "" {
		l, err = s.look(ctx, l)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, l)
}

// refresh reads the list again when the last time is long ago. People see what we have when that does not work.
func (s *Shelf) refresh(ctx context.Context) {
	l, err := s.list(ctx)
	if err != nil || l.URL == "" || core.Now()-l.TriedAt < listAge.Milliseconds() || !s.mu.TryLock() {
		return
	}
	defer s.mu.Unlock()
	// Somebody else may have done it, or changed the address, while we waited.
	if l, err = s.list(ctx); err != nil || l.URL == "" || core.Now()-l.TriedAt < listAge.Milliseconds() {
		return
	}
	if _, err := s.look(ctx, l); err != nil {
		slog.Warn("list of ready-made apps not read", "err", err)
	}
}

// look reads the list and remembers how it went. An error means that not even that was possible.
func (s *Shelf) look(ctx context.Context, l list) (list, error) {
	now, err := s.read(ctx, l)
	if err == nil {
		return now, nil
	}
	var e *core.Error
	if !errors.As(err, &e) {
		return l, err
	}
	l.TriedAt, l.Problem = core.Now(), &e.Message
	return l, s.o.Store.SetSetting(ctx, listSetting, l)
}

// read fetches the list and puts it in the place of the one before.
func (s *Shelf) read(ctx context.Context, l list) (list, error) {
	raw, err := s.fetch(ctx, l.URL)
	if err != nil {
		return l, err
	}
	good, problems, err := readList(raw)
	if err != nil {
		return l, err
	}
	l.ReadAt, l.Problem, l.Problems = core.Now(), nil, append([]core.Text{}, problems[:min(len(problems), 20)]...)
	l.TriedAt = l.ReadAt
	return l, s.replace(ctx, l, good)
}

func (s *Shelf) fetch(ctx context.Context, address string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errListURL.With(err)
	}
	res, err := s.http.Do(req)
	if err != nil {
		return nil, errListAway.With(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxListBytes+1))
	switch {
	case err != nil || res.StatusCode != http.StatusOK:
		return nil, errListAway.With(err)
	case len(raw) > maxListBytes:
		return nil, errListBig
	}
	return raw, nil
}

func (s *Shelf) replace(ctx context.Context, l list, apps []recipe) error {
	setting, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return s.o.Store.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM recipes WHERE place>0`); err != nil {
			return err
		}
		for i, r := range apps {
			if err := s.insert(ctx, tx, listPrefix+r.ID, r, i+1, ""); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?,?) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, listSetting, string(setting))
		return err
	})
}
