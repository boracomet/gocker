package update

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

const (
	defaultAPI = "https://api.github.com/repos/boracomet/gocker"
	sumsName   = "checksums.txt"
	maxAnswer  = 4 << 20
	maxProgram = 300 << 20
	maxNotes   = 6000
)

var (
	errNoAccess = &core.Error{Code: "update_no_access", Status: http.StatusBadGateway, Message: core.T(
		"GitHub shows us no published version of Gocker. While its repository is private, connect a GitHub account that may read it: “Code” in the menu.",
		"GitHub bize Gocker'ın yayınlanmış bir sürümünü göstermiyor. Deposu özel olduğu sürece onu okuyabilen bir GitHub hesabı bağlayın: menüde “Kodlar”.")}
	errOffline = &core.Error{Code: "update_offline", Status: http.StatusBadGateway, Message: core.T(
		"GitHub could not be reached. We will try again later.", "GitHub'a ulaşılamadı. Daha sonra yeniden denenecek.")}
	errBusyGitHub = &core.Error{Code: "update_later", Status: http.StatusBadGateway, Message: core.T(
		"GitHub asks us to wait before the next question. We will try again later.", "GitHub yeni bir soru sormadan önce beklememizi istiyor. Daha sonra yeniden denenecek.")}
	errDamaged = &core.Error{Code: "update_damaged", Status: http.StatusBadGateway, Message: core.T(
		"The downloaded program is not the one that was published, so it was thrown away. Nothing has changed.",
		"İndirilen program yayınlananla aynı değil, bu yüzden atıldı. Hiçbir şey değişmedi.")}
	errDoesNotRun = &core.Error{Code: "update_does_not_run", Status: http.StatusBadGateway, Message: core.T(
		"The new version does not run on this machine. Nothing has changed.", "Yeni sürüm bu makinede çalışmıyor. Hiçbir şey değişmedi.")}
	errCannotRead = &core.Error{Code: "update_cannot_read", Status: http.StatusConflict, Message: core.T(
		"That version of Gocker cannot read the data of the one that runs here. Nothing has changed.",
		"Gocker'ın o sürümü, burada çalışan sürümün verilerini okuyamıyor. Hiçbir şey değişmedi.")}
)

// number is a version such as v1.2.3 or v1.2.3-rc.1.
type number struct {
	part [3]int
	pre  string
}

func parse(v string) (n number, ok bool) {
	v, n.pre, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return n, false
	}
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil || x < 0 {
			return n, false
		}
		n.part[i] = x
	}
	return n, true
}

// newer reports whether a is a later version than b. A version that we do not understand is never replaced by itself.
func newer(a, b string) bool {
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	if !ok1 || !ok2 {
		return false
	}
	for i := range x.part {
		if x.part[i] != y.part[i] {
			return x.part[i] > y.part[i]
		}
	}
	if x.pre == "" || y.pre == "" {
		return x.pre == "" && y.pre != "" // 1.2.3 comes after every 1.2.3-something
	}
	return x.pre > y.pre
}

type asset struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Size int64  `json:"size"`
}

type release struct {
	Tag       string    `json:"tag_name"`
	Page      string    `json:"html_url"`
	Notes     string    `json:"body"`
	Published time.Time `json:"published_at"`
	Assets    []asset   `json:"assets"`
	token     string    // what could read it
}

func (r *release) asset(name string) *asset {
	for i := range r.Assets {
		if r.Assets[i].Name == name {
			return &r.Assets[i]
		}
	}
	return nil
}

func programName() string {
	n := "gocker-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		n += ".exe"
	}
	return n
}

// source asks GitHub.
type source struct {
	api    string
	client *http.Client
	tokens func(context.Context) []string

	etag  string // of the last answer, so that asking again costs GitHub nothing
	known *release
}

func newSource(api string, tokens func(context.Context) []string) *source {
	if api == "" {
		api = defaultAPI
	}
	return &source{api: strings.TrimRight(api, "/"), tokens: tokens, client: &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 30 * time.Second, ForceAttemptHTTP2: true,
	}}}
}

func (s *source) get(ctx context.Context, url, accept, token, etag string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "gocker")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token) // Go leaves it out when GitHub sends us to its storage
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, errOffline.With(err)
	}
	return res, nil
}

// latest returns the newest published version. It asks without a sign-in first, unless one was needed the last time.
func (s *source) latest(ctx context.Context) (*release, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if s.known != nil {
		if r, err := s.ask(ctx, s.known.token, s.etag); err == nil {
			return r, nil
		} else if !errors.Is(err, errNoAccess) {
			return nil, err
		}
		s.known, s.etag = nil, ""
	}
	r, err := s.ask(ctx, "", "")
	if err == nil || !errors.Is(err, errNoAccess) && !errors.Is(err, errBusyGitHub) || s.tokens == nil {
		return r, err
	}
	for _, t := range s.tokens(ctx) {
		if r, terr := s.ask(ctx, t, ""); terr == nil {
			return r, nil
		}
	}
	return nil, err
}

func (s *source) ask(ctx context.Context, token, etag string) (*release, error) {
	res, err := s.get(ctx, s.api+"/releases/latest", "application/vnd.github+json", token, etag)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified:
		return s.known, nil
	case http.StatusForbidden, http.StatusTooManyRequests:
		return nil, errBusyGitHub.With(errors.New(res.Status))
	case http.StatusNotFound, http.StatusUnauthorized:
		return nil, errNoAccess
	default:
		return nil, errOffline.With(errors.New(res.Status))
	}
	r := &release{token: token}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAnswer)).Decode(r); err != nil {
		return nil, errOffline.With(err)
	}
	if notes := []rune(r.Notes); len(notes) > maxNotes {
		r.Notes = string(notes[:maxNotes]) + " …"
	}
	s.known, s.etag = r, res.Header.Get("ETag")
	return r, nil
}

// download brings the program of a release into a file beside exe and makes sure that it is the published one.
func (s *source) download(ctx context.Context, r *release, exe string, progress func(part, whole int64)) (file string, err error) {
	prog, sums := r.asset(programName()), r.asset(sumsName)
	if prog == nil || sums == nil {
		return "", core.Conflict("update_no_program", core.Tf(
			"Version %s has no program for this kind of machine (%s).", "%s sürümünün bu tür makine için programı yok (%s).", r.Tag, runtime.GOOS+"/"+runtime.GOARCH))
	}
	want, err := s.sum(ctx, r, sums)
	if err != nil {
		return "", err
	}
	res, err := s.get(ctx, prog.URL, "application/octet-stream", r.token, "")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errOffline.With(errors.New(res.Status))
	}
	f, err := os.CreateTemp(filepath.Dir(exe), "."+filepath.Base(exe)+".new-*"+filepath.Ext(exe))
	if err != nil {
		return "", errReadOnly.With(err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h, &counter{whole: prog.Size, tell: progress}), io.LimitReader(res.Body, maxProgram+1))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return "", errOffline.With(err)
	}
	if n != prog.Size || hex.EncodeToString(h.Sum(nil)) != want {
		return "", errDamaged
	}
	if err := os.Chmod(f.Name(), 0o755); err != nil {
		return "", err
	}
	return f.Name(), sameOwner(exe, f.Name())
}

type counter struct {
	done, whole int64
	tell        func(part, whole int64)
}

func (c *counter) Write(p []byte) (int, error) {
	c.done += int64(len(p))
	if c.tell != nil {
		c.tell(c.done, c.whole)
	}
	return len(p), nil
}

// sum reads the published checksum of our program.
func (s *source) sum(ctx context.Context, r *release, a *asset) (string, error) {
	res, err := s.get(ctx, a.URL, "application/octet-stream", r.token, "")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", errOffline.With(errors.New(res.Status))
	}
	lines := bufio.NewScanner(io.LimitReader(res.Body, 1<<20))
	for lines.Scan() {
		if f := strings.Fields(lines.Text()); len(f) == 2 && strings.TrimPrefix(f[1], "*") == programName() && len(f[0]) == 2*sha256.Size {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", errDamaged.With(errors.Join(errors.New("no checksum for "+programName()), lines.Err()))
}

// AskSchema makes "gocker version" tell as well how far that program can read a database.
const AskSchema = "--schema"

// try runs the new program once: it must start on this machine, be the version that was promised and be able to read
// what this one has written. A program from before there was a Guard says nothing about that, and could not bring this
// one back either.
func try(ctx context.Context, file, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, file, "version", AskSchema).CombinedOutput()
	if err != nil {
		return errDoesNotRun.With(fmt.Errorf("%w: %.300s", err, out))
	}
	f := strings.Fields(string(out))
	if len(f) < 2 || f[0] != "gocker" || f[1] != version {
		return errDoesNotRun.With(fmt.Errorf("it says %.100q instead of %s", out, version))
	}
	known := 0
	if len(f) == 5 && f[3] == "schema" {
		known, _ = strconv.Atoi(f[4])
	}
	if known < store.Steps() {
		return errCannotRead.With(fmt.Errorf("it knows schema %d, this one writes %d", known, store.Steps()))
	}
	return nil
}
