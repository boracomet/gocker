package runtime

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"testing"
	"time"
)

func TestIgnoreKnowsEveryLetter(t *testing.T) {
	l := parseIgnore("çıktı\n*.günlük\nşema?.sql\nçöp/[!ş]*\n")
	for name, want := range map[string]bool{"çıktı": true, "çıktı/a": true, "x.günlük": true, "şemaü.sql": true, "şema.sql": false, "çöp/a": true, "çöp/ş": false, "cikti": false} {
		if got := l.match(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// Databases create and delete folders all the time, also while a backup reads them.
func TestFolderThatDisappears(t *testing.T) {
	dir := writeFiles(t, t.TempDir(), map[string]string{"a": "1", "tmp/x": "2", "z": "3"})
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	err := writeTree(bg, tw, openRoot(t, dir), func(rel string, _ bool) (bool, bool) {
		if rel == "tmp" {
			if err := os.RemoveAll(filepath.Join(dir, "tmp")); err != nil {
				t.Error(err)
			}
		}
		return false, false
	})
	if err != nil {
		t.Fatal(err)
	}
	tw.Close()
	if got := listTar(t, &b); !slices.Contains(got, "a=1") || !slices.Contains(got, "z=3") {
		t.Errorf("%q", got)
	}
	if err := writeTree(bg, tw, openRoot(t, dir), nil); err == nil { // the archive is closed: real errors still count
		t.Error("an error was swallowed")
	}
}

func TestFullLinksInsideStorageSurvive(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("links need extra rights there")
	}
	p := newTestProcess(t, t.TempDir())
	if err := p.WriteVolume(bg, "app_1", "data", bytes.NewReader(makeTar(t, entry{name: "v2/file", body: "x"}, entry{name: "sub/f", body: "y"}))); err != nil {
		t.Fatal(err)
	}
	dir, _ := p.volumeDir("app_1", "data")
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"current": filepath.Join(dir, "v2"), "sub/up": filepath.Join(real, "v2", "file"), "outside": "/etc/hosts"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	for name, perm := range map[string]os.FileMode{"v2/file": 0o466, "sub/f": 0o440, "sub": 0o770} {
		if err := os.Chmod(filepath.Join(dir, name), perm); err != nil {
			t.Fatal(err)
		}
	}
	r, err := p.ReadVolume(bg, "app_1", "data")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.WriteVolume(bg, "app_2", "data", bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	other, _ := p.volumeDir("app_2", "data")
	for link, want := range map[string]string{"current": "v2", "sub/up": "../v2/file", "outside": "/etc/hosts"} {
		if got, err := os.Readlink(filepath.Join(other, link)); err != nil || got != want {
			t.Errorf("%s leads to %q %v", link, got, err)
		}
	}
	for name, want := range map[string]os.FileMode{"v2/file": 0o466, "sub/f": 0o440, "sub": 0o770} {
		if st, err := os.Stat(filepath.Join(other, name)); err != nil || st.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", name, st.Mode(), err, want)
		}
	}
	// A second restore replaces the first, whatever its permissions say.
	if err := p.WriteVolume(bg, "app_2", "data", bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
}

// After a way back, the files are older than what browsers have. They must not be told "unchanged".
func TestPagesAfterRollback(t *testing.T) {
	top := writeFiles(t, t.TempDir(), map[string]string{"1/index.html": "old", "2/index.html": "new"})
	at := time.Unix(1700000000, 0)
	for v, shift := range map[string]time.Duration{"1": 0, "2": time.Hour} {
		if err := os.Chtimes(filepath.Join(top, v, "index.html"), at.Add(shift), at.Add(shift)); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(version string, h http.Header) *httptest.ResponseRecorder {
		dir := filepath.Join(top, version)
		w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)
		r.Header = h
		newPages(openRoot(t, dir).FS(), dir).ServeHTTP(w, r)
		return w
	}
	v2 := ask("2", http.Header{})
	tag, since := http.CanonicalHeaderKey("If-None-Match"), http.CanonicalHeaderKey("If-Modified-Since")
	etag, date := v2.Header().Get("ETag"), at.Add(time.Hour).UTC().Format(http.TimeFormat)
	if v2.Code != 200 || etag == "" || v2.Header().Get("Last-Modified") != "" {
		t.Errorf("%d %v", v2.Code, v2.Header())
	}
	for _, h := range []http.Header{{tag: {etag}}, {since: {date}}, {tag: {etag}, since: {date}}} {
		if w := ask("1", h); w.Code != 200 || w.Body.String() != "old" {
			t.Errorf("%v: %d %q", h, w.Code, w.Body)
		}
	}
	if w := ask("2", http.Header{tag: {etag}}); w.Code != 304 {
		t.Errorf("nothing changed, but got %d", w.Code)
	}
	// The same length and time in two releases is still another version.
	if err := os.Chtimes(filepath.Join(top, "2", "index.html"), at, at); err != nil {
		t.Fatal(err)
	}
	if ask("1", http.Header{}).Header().Get("ETag") == ask("2", http.Header{}).Header().Get("ETag") {
		t.Error("two versions share an ETag")
	}
}

func TestOtherNamesOfHiddenFiles(t *testing.T) {
	for _, name := range []string{"ENV~1", "GIT~1/config", "a/ENV~1", ".env::$DATA", "index.html::$DATA", "secret.", "secret ", `x\..\.env`, ".env"} {
		if !hiddenOn(name, true) {
			t.Errorf("Windows would show %q", name)
		}
	}
	for _, name := range []string{"index.html", "a b/c.d", "~user/x", "a~b.txt", ".well-known/x", ""} {
		if hiddenOn(name, true) {
			t.Errorf("%q is hidden", name)
		}
	}
	if hiddenOn("ENV~1", false) || hiddenOn("a:b", false) {
		t.Error("elsewhere these are names like any other")
	}
}

// Linux allows any bytes in a name. One such file must not keep a whole volume from being copied.
func TestNamesThatAreNotUTF8(t *testing.T) {
	const odd = "caf\xe9.txt"
	from, to := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(from, odd), []byte("x"), 0o600); err != nil {
		t.Skip("this system refuses such names")
	}
	if got, err := os.ReadDir(from); err != nil || len(got) != 1 || got[0].Name() != odd {
		t.Skip("this system changes such names")
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	if err := errors.Join(writeTree(t.Context(), tw, openRoot(t, from), nil), tw.Close()); err != nil {
		t.Fatal(err)
	}
	if err := extractTree(t.Context(), openRoot(t, to), &b); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(to, odd)); err != nil || string(raw) != "x" {
		t.Fatalf("%q, %v", raw, err)
	}
}
