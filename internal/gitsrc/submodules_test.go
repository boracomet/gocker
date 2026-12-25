package gitsrc

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
)

func pointerText(oid string, size int) string {
	return string(lfsPrefix) + "oid sha256:" + oid + "\nsize " + fmt.Sprint(size) + "\n"
}

func pointerTo(text string) (body, oid string) {
	sum := sha256.Sum256([]byte(text))
	oid = hex.EncodeToString(sum[:])
	return pointerText(oid, len(text)), oid
}

func TestParseModules(t *testing.T) {
	got := parseModules("\ufeff# parts\r\n[submodule \"lib one\"]\r\n\tpath = lib/one ; here\r\n\tURL=\"https://example.com/a b.git\"\n" +
		"[core]\n\tpath = no\n[submodule \"a\\\"b\"] path = two\\\n/more\n url = ../two.git   # the same place\n branch\n" +
		"[submodule \"off\"]\npath=off\nurl=x\nupdate = none\n[submodule]\npath = nameless\n[submodule \"cut")
	want := []module{{path: "lib/one", url: "https://example.com/a b.git"}, {path: "two/more", url: "../two.git"}, {path: "off", url: "x", none: true}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
	for _, odd := range []string{"[", "[submodule \"", "=", "[a]\n=\n", "[a]\nx=\\", "[a]\nx=\"\\\n", "[submodule \"x\\"} {
		_ = parseModules(odd) // must come back
	}
}

func TestModuleAddresses(t *testing.T) {
	for _, c := range []struct{ parent, raw, whole, public string }{
		{"https://github.com/acme/app.git", "../lib.git", "https://github.com/acme/lib.git", "https://github.com/acme/lib.git"},
		{"https://github.com/acme/app.git", "../../other/lib", "https://github.com/other/lib", "https://github.com/other/lib.git"},
		{"git@git.example.com:acme/app.git", "../lib.git", "git@git.example.com:acme/lib.git", "https://git.example.com/acme/lib.git"},
		{"git@git.example.com:app.git", "../lib.git", "git@git.example.com:lib.git", "https://git.example.com/lib.git"},
		{"https://git.example.com/acme/app", "./part.git", "https://git.example.com/acme/app/part.git", "https://git.example.com/acme/app/part.git"},
		{"x", "git@github.com:acme/lib.git", "git@github.com:acme/lib.git", "https://github.com/acme/lib.git"},
		{"x", "ssh://git@git.example.com:2222/acme/lib.git", "ssh://git@git.example.com:2222/acme/lib.git", "https://git.example.com/acme/lib.git"},
		{"x", "git://git.example.com/lib", "git://git.example.com/lib", "https://git.example.com/lib"},
		{"x", "http://git.example.com:80/lib", "http://git.example.com:80/lib", "https://git.example.com/lib"},
		{"x", "https://ada:word@bitbucket.org/acme/lib.git", "https://ada:word@bitbucket.org/acme/lib.git", "https://bitbucket.org/acme/lib.git"},
		{"x", "/srv/git/lib.git", "/srv/git/lib.git", ""},
		{"x", "file:///etc", "file:///etc", ""},
		{"x", "ext::sh -c id", "ext::sh -c id", ""},
		{"x", "https://example.com/-x", "https://example.com/-x", ""},
	} {
		whole := moduleURL(c.parent, c.raw)
		a, err := overHTTPS(whole)
		if whole != c.whole || a.URL != c.public || (err == nil) != (c.public != "") {
			t.Errorf("%s from %s: %s, %s, %v", c.raw, c.parent, whole, a.URL, err)
		}
	}
	if whereabouts("git@git.example.com:Acme/Lib.git") != whereabouts("https://git.example.com/acme/lib") || whereabouts("https://a.example.com/x") == whereabouts("https://b.example.com/x") {
		t.Error("two ways to the same place")
	}
}

// vault is a pretend server for large files.
type vault struct {
	mu    sync.Mutex
	files map[string]string // by number
	asked int
	auth  []string // of the questions
	sent  []string // the access shown for downloads
	code  int      // refuses every question
}

func (v *vault) serve(w http.ResponseWriter, r *http.Request) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	if oid, ok := strings.CutPrefix(r.URL.Path, "/vault/"); ok {
		v.sent = append(v.sent, r.Header.Get("Authorization")+"|"+r.Header.Get("X-Pass"))
		_, _ = io.WriteString(w, v.files[oid])
		return true
	}
	if !strings.HasSuffix(r.URL.Path, "/info/lfs/objects/batch") {
		return false
	}
	v.asked++
	v.auth = append(v.auth, r.Header.Get("Authorization"))
	if v.code != 0 {
		w.WriteHeader(v.code)
		_, _ = io.WriteString(w, `{"message":"over its data quota"}`)
		return true
	}
	var in struct {
		Operation string
		Objects   []lfsObject
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.Operation != "download" || r.Header.Get("Accept") != lfsType {
		w.WriteHeader(400)
		return true
	}
	out := []gin.H{}
	for _, o := range in.Objects {
		if text, ok := v.files[o.OID]; !ok {
			out = append(out, gin.H{"oid": o.OID, "size": o.Size, "error": gin.H{"code": 404, "message": "gone"}})
		} else {
			out = append(out, gin.H{"oid": o.OID, "size": len(text), "actions": gin.H{"download": gin.H{"href": "https://" + r.Host + "/vault/" + o.OID, "header": gin.H{"X-Pass": "pass"}}}})
		}
	}
	w.Header().Set("Content-Type", lfsType)
	_ = json.NewEncoder(w).Encode(gin.H{"transfer": "basic", "objects": out})
	return true
}

func (v *vault) set(fn func()) { v.mu.Lock(); defer v.mu.Unlock(); fn() }

func read(t *testing.T, parts ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(parts...))
	if err != nil {
		return "(" + filepath.Base(parts[len(parts)-1]) + " is not there)"
	}
	return string(b)
}

func TestSubmodulesFromAGitServer(t *testing.T) {
	picture, oid := pointerTo("a large picture")
	vault := &vault{files: map[string]string{oid: "a large picture"}}
	down := false
	g, addr, root, _, run := gitServerBehind(t, func(w http.ResponseWriter, r *http.Request) bool {
		if name, pass, _ := r.BasicAuth(); strings.HasPrefix(r.URL.Path, "/acme/secret.git") && (name != "ada" || pass != "word") {
			w.Header().Set("WWW-Authenticate", "Basic")
			w.WriteHeader(401)
			return true
		}
		if down && strings.HasPrefix(r.URL.Path, "/acme/lib.git") {
			w.WriteHeader(502)
			return true
		}
		return vault.serve(w, r)
	})
	b := newBench(t)
	b.s.git, b.s.largeDir = g, filepath.Join(t.TempDir(), "lfs")
	ctx := context.Background()

	// project makes or changes a repository and returns its newest commit.
	project := func(name string, files map[string]string, parts map[string]string) string {
		t.Helper()
		work, bare := filepath.Join(root, "w-"+name), filepath.Join(root, "acme", name+".git")
		if _, err := os.Stat(work); err != nil {
			run("init", "-q", "--bare", "-b", "main", bare)
			run("init", "-q", "-b", "main", work)
		}
		for n, text := range files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(work, n)), 0o755)
			if err := os.WriteFile(filepath.Join(work, n), []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		run("-C", work, "add", "-A")
		for at, sha := range parts {
			run("-C", work, "update-index", "--add", "--cacheinfo", "160000,"+sha+","+at)
		}
		run("-C", work, "commit", "-q", "-m", "new")
		run("-C", work, "push", "-q", bare, "main")
		return run("-C", work, "rev-parse", "HEAD")
	}
	deep := project("deep", map[string]string{"deep.txt": "deep"}, nil)
	lib := project("lib", map[string]string{"lib.txt": "old", ".gitmodules": "[submodule \"d\"]\npath = parts/deep\nurl = ../deep.git\n", "p.png": picture}, map[string]string{"parts/deep": deep})
	project("lib", map[string]string{"lib.txt": "newer"}, nil) // the project asks for the older one
	secret := project("secret", map[string]string{"secret.txt": "secret"}, nil)
	modules := "[submodule \"lib\"]\n\tpath = vendor/lib\n\turl = ../lib.git\n[submodule \"s\"]\n\tpath = secret\n\turl = ../secret.git\n" +
		"[submodule \"gone\"]\n\tpath = left/behind\n\turl = ../nothing.git\n[submodule \"off\"]\n\tpath = off\n\turl = ../nothing.git\n\tupdate = none\n[submodule \"../x\"]\n\tpath = ../x\n\turl = ../lib.git\n"
	project("app", map[string]string{"app.txt": "app", ".gitmodules": modules}, map[string]string{"vendor/lib": lib, "secret": secret, "off": secret})

	connect := func(body string) string {
		t.Helper()
		var out struct{ Item repoView }
		if c := b.call("POST", "/repos", body, &out); c != 200 {
			t.Fatalf("%d %+v", c, out)
		}
		return out.Item.ID
	}
	base := strings.TrimSuffix(addr, "/blog.git")
	id := connect(`{"cloneUrl":"` + base + `/app.git"}`)
	var log bytes.Buffer
	dir := t.TempDir()
	if _, err := b.s.Checkout(ctx, id, "main", "", dir, &log); err != nil {
		t.Fatal(err)
	}
	if a, l, d, p := read(t, dir, "app.txt"), read(t, dir, "vendor/lib/lib.txt"), read(t, dir, "vendor/lib/parts/deep/deep.txt"), read(t, dir, "vendor/lib/p.png"); a != "app" || l != "old" || d != "deep" || p != "a large picture" {
		t.Errorf("%q %q %q %q", a, l, d, p)
	}
	if list, err := os.ReadDir(filepath.Join(dir, "secret")); err != nil || len(list) != 0 || !strings.Contains(log.String(), "“secret” stays empty") || !strings.Contains(log.String(), "Private submodules") {
		t.Errorf("%v %v\n%s", list, err, &log)
	}
	if strings.Contains(log.String(), "off") || strings.Contains(log.String(), "behind") {
		t.Errorf("speaks about what nobody needs:\n%s", &log)
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if d.Name() == ".git" {
			t.Errorf("%s is still there", p)
		}
		return nil
	})

	// The private one is read as soon as somebody who manages both allows it.
	private := connect(`{"cloneUrl":"` + base + `/secret.git","username":"ada","token":"word"}`)
	b.wantFail("PATCH", "/repos/"+id, `{"mayRead":["repo_nothing"]}`, 400, "repo_not_yours")
	b.user = &core.Principal{UserID: "user_2", RoleID: "role_2", Caps: []core.Cap{core.CapReposManage}, Grants: []core.Grant{{Kind: core.GrantRepo, TargetID: id, Level: core.LevelManage}, {Kind: core.GrantRepo, TargetID: private, Level: core.LevelView}}}
	b.wantFail("PATCH", "/repos/"+id, `{"mayRead":["`+private+`"]}`, 400, "repo_not_yours")
	b.user = owner
	var out struct{ Item repoView }
	if c := b.call("PATCH", "/repos/"+id, `{"mayRead":["`+private+`","`+private+`"]}`, &out); c != 200 || !slices.Equal(out.Item.MayRead, []string{private}) {
		t.Fatalf("%d %+v", c, out)
	}
	if b.call("GET", "/repos/"+id, "", &out); !slices.Equal(out.Item.MayRead, []string{private}) {
		t.Errorf("%+v", out)
	}
	log.Reset()
	dir = t.TempDir()
	if _, err := b.s.Checkout(ctx, id, "main", "", dir, &log); err != nil || read(t, dir, "secret/secret.txt") != "secret" {
		t.Errorf("%v\n%s", err, &log)
	}
	if strings.Contains(log.String(), "word") {
		t.Errorf("the password is in the log:\n%s", &log)
	}

	// A server that is down for a moment stops the new version; the folder must not quietly stay empty.
	down = true
	if _, err := b.s.Checkout(ctx, id, "main", "", t.TempDir(), nil); code(err) != "submodule_failed" {
		t.Errorf("%v", err)
	}
	down = false

	// Allowed, but Gocker cannot get at it any more: that is missed too.
	if _, err := b.db.DB.Exec(`UPDATE repos SET clone_url=replace(clone_url, 'secret.git', 'SECRET.git') WHERE id=?`, private); err != nil {
		t.Fatal(err)
	}
	if _, err := b.s.Checkout(ctx, id, "main", "", t.TempDir(), nil); err == nil && runtime.GOOS == "linux" { // other disks do not tell the names apart
		t.Error("a chosen repository is missing and nobody hears of it")
	}
}

func TestSubmodulesFromGitHub(t *testing.T) {
	b := newBench(t)
	tarballs := map[string][]byte{
		"acme/blog": archive(t, file{name: "r/", kind: tar.TypeDir}, file{name: "r/a", body: "x"}, file{name: "r/lib/", kind: tar.TypeDir}, file{name: "r/real/a", body: "y"},
			file{name: "r/.gitmodules", body: "[submodule \"l\"]\npath=lib\nurl=git@github.com:acme/lib.git\n[submodule \"h\"]\npath=hidden\nurl=../hidden\n[submodule \"r\"]\npath=real\nurl=../lib\n[submodule \"n\"]\npath=none\nurl=../lib\n"}),
		"acme/lib":    archive(t, file{name: "r/lib.txt", body: "lib"}),
		"acme/hidden": archive(t, file{name: "r/hidden.txt", body: "hidden"}),
	}
	long := ""
	for i := range 3 * maxModules {
		long += fmt.Sprintf("[submodule \"%d\"]\npath=p%d\nurl=../lib\n", i, i)
	}
	madeUp := archive(t, file{name: "r/", kind: tar.TypeDir}, file{name: "r/.gitmodules", body: long})
	private := map[string]bool{"acme/hidden": true, "acme/blog": true}
	b.s.git = newGitHost(roundTrip(func(r *http.Request) (*http.Response, error) { // strangers may not read them
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	}), false, nil)
	var used []string
	asked := 0
	b.gh.set(func() {
		b.gh.override = func(w http.ResponseWriter, r *http.Request) bool {
			for full, body := range tarballs {
				rest, ok := strings.CutPrefix(r.URL.Path, "/repos/"+full)
				if !ok {
					continue
				}
				token := r.Header.Get("Authorization")
				if private[full] && token == "" {
					break
				}
				switch {
				case strings.HasPrefix(rest, "/tarball/"):
					used = append(used, full+" "+strings.TrimPrefix(rest, "/tarball/")[:1]+" "+fmt.Sprint(token != ""))
					_, _ = w.Write(body)
					return true
				case rest == "/contents/lib" && r.URL.Query().Get("ref") == shaA:
					_, _ = io.WriteString(w, `{"type":"submodule","sha":"`+shaB+`"}`)
					return true
				case rest == "/contents/hidden":
					_, _ = io.WriteString(w, `{"type":"submodule","sha":"`+shaC+`"}`)
					return true
				case strings.HasPrefix(rest, "/contents/p"):
					asked++
				case rest == "/contents/real":
					_, _ = io.WriteString(w, `[{"type":"file","name":"a"}]`)
					return true
				case rest == "" && full != "acme/blog":
					_ = json.NewEncoder(w).Encode(gin.H{"id": len(full), "full_name": full, "private": private[full], "default_branch": "main"})
					return true
				}
			}
			return false
		}
	})
	var acc struct{ Item account }
	if c := b.call("POST", "/git/accounts", `{"provider":"github","token":"`+testToken+`"}`, &acc); c != 200 {
		t.Fatalf("%d %+v", c, acc)
	}
	connect := func(name string) string {
		var out struct{ Item repoView }
		if c := b.call("POST", "/repos", `{"accountId":"`+acc.Item.ID+`","fullName":"`+name+`"}`, &out); c != 200 {
			t.Fatalf("%d %+v", c, out)
		}
		return out.Item.ID
	}
	id := connect("acme/blog")
	var log bytes.Buffer
	dir := t.TempDir()
	if _, err := b.s.Checkout(context.Background(), id, "main", "", dir, &log); err != nil {
		t.Fatal(err)
	}
	if l, r := read(t, dir, "lib/lib.txt"), read(t, dir, "real/a"); l != "lib" || r != "y" {
		t.Errorf("%q %q", l, r)
	}
	// The account could read the private one, but nobody allowed that for this project.
	if read(t, dir, "hidden/hidden.txt") == "hidden" || !strings.Contains(log.String(), "“hidden” stays empty") {
		t.Errorf("a private repository came along:\n%s", &log)
	}
	if want := []string{"acme/blog a true", "acme/lib b true"}; !slices.Equal(used, want) {
		t.Errorf("%v", used)
	}
	other := connect("acme/hidden")
	if c := b.call("PATCH", "/repos/"+id, `{"mayRead":["`+other+`"]}`, nil); c != 200 {
		t.Fatal(c)
	}
	dir = t.TempDir()
	if _, err := b.s.Checkout(context.Background(), id, "main", "", dir, &log); err != nil || read(t, dir, "hidden/hidden.txt") != "hidden" {
		t.Errorf("%v\n%s", err, &log)
	}
	if c := b.call("PATCH", "/repos/"+id, `{"pollSeconds":60}`, nil); c != 200 {
		t.Fatal(c)
	}
	if may, _ := b.s.mayRead(context.Background(), id); len(may) != 1 {
		t.Error("another setting took the permission away")
	}
	if c := b.call("DELETE", "/repos/"+other, "", nil); c != 200 {
		t.Fatal(c)
	}
	if may, err := b.s.mayRead(context.Background(), id); len(may) != 0 || err != nil {
		t.Errorf("%v %v", may, err)
	}
	// A long list of made-up ones does not use up what GitHub answers in an hour.
	b.gh.set(func() { tarballs["acme/blog"] = madeUp })
	if _, err := b.s.Checkout(context.Background(), id, "main", "", t.TempDir(), &log); err != nil {
		t.Error(err)
	}
	b.gh.set(func() {
		if asked != maxModules {
			t.Errorf("GitHub was asked %d times", asked)
		}
	})
}

// Whoever writes the code must not get a submodule out of the folder of the project.
func TestSubmoduleFoldersStayInside(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no links there")
	}
	dir, outside := t.TempDir(), t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	_ = os.Symlink(outside, filepath.Join(dir, "away"))
	_ = os.Mkdir(filepath.Join(dir, "real"), 0o755)
	_ = os.Symlink("real", filepath.Join(dir, "link"))
	_ = os.WriteFile(filepath.Join(dir, "real", "f"), nil, 0o644)
	g := &gather{root: root, dir: dir}
	for name, want := range map[string]string{"away": "repo_unsafe_file", "away/x": "repo_unsafe_file", "link/x": "repo_unsafe_file", "real": "repo_unsafe_file", "real/f": "repo_unsafe_file", "real/f/x": "repo_unsafe_file", "real/x/y": "", "new/x": ""} {
		if err := g.folder(name); code(err) != want {
			t.Errorf("%s: %v", name, err)
		}
	}
	if list, _ := os.ReadDir(outside); len(list) != 0 {
		t.Error("something was made outside")
	}
	_ = os.Symlink("real/f", filepath.Join(dir, ".gitmodules"))
	if text, err := g.text(".gitmodules"); text != "" || err != nil {
		t.Errorf("%q %v", text, err)
	}
}

func TestLargeFiles(t *testing.T) {
	picture, oid := pointerTo("a large picture")
	film, filmID := pointerTo("a film")
	missing, _ := pointerTo("nobody sent this")
	vault := &vault{files: map[string]string{oid: "a large picture", filmID: "a film"}}
	g, addr, root, _, run := gitServerBehind(t, vault.serve)
	b := newBench(t)
	b.s.git, b.s.largeDir = g, filepath.Join(t.TempDir(), "lfs")
	ctx, work := context.Background(), filepath.Join(root, "work")
	push := func(files map[string]string) {
		t.Helper()
		for n, text := range files {
			_ = os.MkdirAll(filepath.Dir(filepath.Join(work, n)), 0o755)
			if err := os.WriteFile(filepath.Join(work, n), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		run("-C", work, "add", "-A")
		run("-C", work, "commit", "-q", "-m", "files")
		run("-C", work, "push", "-q", filepath.Join(root, "acme", "blog.git"), "main")
	}
	push(map[string]string{"img/a.png": picture, "b.png": picture, "raw/film.mov": film, ".lfsconfig": "[lfs]\n\tfetchexclude = raw, *.mp4\n"})
	var out struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"cloneUrl":"`+addr+`","username":"ada","token":"word"}`, &out); c != 200 {
		t.Fatalf("%d %+v", c, out)
	}
	id := out.Item.ID
	var log bytes.Buffer
	checkout := func() (string, error) {
		log.Reset()
		dir := t.TempDir()
		_, err := b.s.Checkout(ctx, id, "main", "", dir, &log)
		return dir, err
	}

	// The server refuses, as one without large files does: the project comes as it is.
	vault.set(func() { vault.code = 404 })
	dir, err := checkout()
	if err != nil || read(t, dir, "b.png") != picture || !strings.Contains(log.String(), "placeholder") || !strings.Contains(log.String(), "quota") {
		t.Fatalf("%v\n%s", err, &log)
	}
	vault.set(func() { vault.code = 503 })
	if _, err := checkout(); code(err) != "lfs_failed" {
		t.Errorf("a server that is down: %v", err)
	}
	vault.set(func() { vault.code = 0 })
	if dir, err = checkout(); err != nil {
		t.Fatal(err)
	}
	if x, y, z := read(t, dir, "img/a.png"), read(t, dir, "b.png"), read(t, dir, "raw/film.mov"); x != "a large picture" || y != x || z != film {
		t.Errorf("%q %q %q", x, y, z)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "b.png")); runtime.GOOS != "windows" && fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("mode %v", fi.Mode())
	}
	vault.set(func() {
		if want := "Basic YWRhOndvcmQ="; vault.auth[len(vault.auth)-1] != want || len(vault.sent) != 1 || vault.sent[0] != want+"|pass" {
			t.Errorf("%v %v", vault.auth, vault.sent)
		}
		vault.asked = 0
	})
	// What is here is not downloaded again, and a scan does not need it at all.
	if dir, err = checkout(); err != nil || read(t, dir, "b.png") != "a large picture" {
		t.Error(err)
	}
	dir = t.TempDir()
	if _, err := b.s.Checkout(core.CodeOnly(ctx), id, "main", "", dir, nil); err != nil || read(t, dir, "b.png") != picture {
		t.Error(err)
	}
	vault.set(func() {
		if vault.asked != 0 {
			t.Errorf("asked %d times", vault.asked)
		}
	})
	// One file that nobody sent does not stop the others.
	push(map[string]string{"c.png": missing, ".lfsconfig": "[lfs]\n"})
	if dir, err = checkout(); err != nil || read(t, dir, "raw/film.mov") != "a film" || read(t, dir, "c.png") != missing || !strings.Contains(log.String(), "c.png") {
		t.Errorf("%v\n%s", err, &log)
	}
	// Pictures were there before: a version without them does not come online quietly.
	vault.set(func() { vault.code = 403 })
	if _, err := checkout(); code(err) != "lfs_failed" {
		t.Errorf("%v", err)
	}
	// Another address gets no password, not even on the same server.
	vault.set(func() { vault.code = 0; vault.auth = nil })
	b.s.forgetLarge(id)
	push(map[string]string{".lfsconfig": "[lfs]\nurl = " + strings.TrimSuffix(addr, "blog.git") + "other.git/info/lfs\n"})
	if _, err := checkout(); err != nil {
		t.Error(err)
	}
	vault.set(func() {
		if len(vault.auth) != 1 || vault.auth[0] != "" {
			t.Errorf("%q", vault.auth)
		}
	})
	// Nor does one that only looks like the address of this repository.
	for _, up := range []string{"/../", "/%2e%2e/", "%2f..%2f"} {
		vault.set(func() { vault.auth = nil })
		b.s.forgetLarge(id)
		push(map[string]string{".lfsconfig": "[lfs]\nurl = " + addr + up + "other.git/info/lfs\n"})
		if _, err := checkout(); err != nil || !strings.Contains(log.String(), ".lfsconfig") {
			t.Errorf("%s: %v\n%s", up, err, &log)
		}
		vault.set(func() {
			if len(vault.auth) != 0 {
				t.Errorf("%s: asked with %q", up, vault.auth)
			}
		})
	}
	push(map[string]string{".lfsconfig": "[lfs]\n"})
	// A file that is not what its number says is not used.
	b.s.forgetLarge(id)
	vault.set(func() { vault.files[oid] = "another picture" })
	if _, err := checkout(); code(err) != "lfs_failed" {
		t.Errorf("%v", err)
	}
	if list, _ := filepath.Glob(filepath.Join(b.s.largeDir, id, "part-*")); len(list) != 0 {
		t.Errorf("left: %v", list)
	}
}

func TestLargeFilesAreTidied(t *testing.T) {
	s := &Service{largeDir: t.TempDir()}
	dir, done, err := s.largeStore("repo_1")
	if err != nil {
		t.Fatal(err)
	}
	name := func(i int) string { return filepath.Join(dir, strings.Repeat(fmt.Sprint(i), 64)) }
	for i := range 4 {
		if err := os.WriteFile(name(i), make([]byte, 10), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-time.Duration(i) * time.Hour)
		_ = os.Chtimes(name(i), at, at)
	}
	for _, n := range []string{"part-1", workedBefore + "x"} {
		_ = os.WriteFile(filepath.Join(dir, n), nil, 0o600)
	}
	s.tidyLarge(0)
	if _, err := os.Stat(name(3)); err != nil {
		t.Error("removed while it is in use")
	}
	done()
	s.tidyLarge(25)
	list, _ := os.ReadDir(dir)
	var left []string
	for _, e := range list {
		left = append(left, e.Name()[:min(len(e.Name()), 5)])
	}
	if !slices.Equal(left, []string{"00000", "11111", "had-x"}) {
		t.Errorf("%v", left)
	}
}

func TestLFSPatterns(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"*", "a/b.png", true}, {"*.png", "a/b.png", true}, {"*.png", "a/b.jpg", false}, {"raw", "a/raw/b", true}, {"/raw", "a/raw/b", false},
		{"/raw", "raw/b", true}, {"a/*", "a/b/c", true}, {"a/**/c", "a/b/x/c", true}, {"a/**", "b/a", false}, {"a/b/", "a/b/c", true}, {"[", "a", false},
	} {
		if lfsMatch(c.pattern, c.name) != c.want {
			t.Errorf("%s and %s", c.pattern, c.name)
		}
	}
}

func TestSubmodulesAndLargeFilesOverSSH(t *testing.T) {
	picture, oid := pointerTo("a large picture")
	vault := &vault{files: map[string]string{oid: "a large picture"}}
	g, addr, root, commits, run := gitServerBehind(t, vault.serve)
	b := newBench(t)
	b.s.git = g
	d := newSSHGit(t)
	work, bare := filepath.Join(root, "work"), filepath.Join(root, "acme", "blog.git")
	run("clone", "-q", "--bare", bare, filepath.Join(root, "acme", "lib.git"))
	for n, text := range map[string]string{"p.png": picture, ".gitmodules": "[submodule \"l\"]\npath = lib\nurl = ../lib.git\n"} {
		if err := os.WriteFile(filepath.Join(work, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("-C", work, "add", "-A")
	run("-C", work, "update-index", "--add", "--cacheinfo", "160000,"+commits[0]+",lib")
	run("-C", work, "commit", "-q", "-m", "parts")
	run("-C", work, "push", "-q", bare, "main")

	tools := t.TempDir()
	script := "#!/bin/sh\n[ \"$2\" = download ] && echo '{\"href\":\"" + addr + "/info/lfs\",\"header\":{\"Authorization\":\"for '$(basename $1)'\"}}'\n"
	if err := os.WriteFile(filepath.Join(tools, "git-lfs-authenticate"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", tools+string(os.PathListSeparator)+os.Getenv("PATH"))

	var one struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"cloneUrl":"ssh://git@127.0.0.1:`+d.port+bare+`"}`, &one); c != 200 {
		t.Fatalf("%d %+v", c, one)
	}
	d.allow(one.Item.PublicKey)
	if c := b.call("POST", "/repos/"+one.Item.ID+"/key/check", `{}`, nil); c != 200 {
		t.Fatal(c)
	}
	var log bytes.Buffer
	dir := t.TempDir()
	if _, err := b.s.Checkout(context.Background(), one.Item.ID, "main", "", dir, &log); err != nil {
		t.Fatalf("%v\n%s", err, &log)
	}
	if part, large := read(t, dir, "lib", "file.txt"), read(t, dir, "p.png"); part != "one" || large != "a large picture" {
		t.Errorf("%q %q\n%s", part, large, &log)
	}
	vault.set(func() {
		if !slices.Contains(vault.auth, "for blog.git") {
			t.Errorf("%q", vault.auth)
		}
	})
}
