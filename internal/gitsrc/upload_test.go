package gitsrc

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// zipped packs files the way a zip program does. A name with a slash at the end is a folder, link makes a symlink.
func zipped(t *testing.T, files ...file) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, f := range files {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		body := f.body
		switch {
		case f.link != "":
			h.SetMode(fs.ModeSymlink | 0o777)
			body = f.link
		case f.mode != 0:
			h.SetMode(fs.FileMode(f.mode))
		}
		e, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(e, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// tree unpacks what cleanUp made and returns the files by name.
func tree(t *testing.T, packed []byte) map[string]string {
	t.Helper()
	dir := t.TempDir()
	if _, err := extract(bytes.NewReader(packed), dir, fullTree); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		name, _ := filepath.Rel(dir, p)
		name = filepath.ToSlash(name)
		switch {
		case d.IsDir():
			if list, _ := os.ReadDir(p); len(list) == 0 {
				out[name+"/"] = ""
			}
		case d.Type()&fs.ModeSymlink != 0:
			to, _ := os.Readlink(p)
			out[name] = "-> " + to
		default:
			b, err := os.ReadFile(p)
			out[name] = string(b)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func names(m map[string]string) string {
	var out []string
	for n := range m {
		out = append(out, n)
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

func clean(t *testing.T, sent []byte, asIs bool) (cleaned, []byte, error) {
	t.Helper()
	var b bytes.Buffer
	seen, err := cleanUp(bytes.NewReader(sent), int64(len(sent)), &b, sending{asIs: asIs})
	return seen, b.Bytes(), err
}

func TestCleanUpKeepsOnlyTheCode(t *testing.T) {
	files := []file{
		{name: "my site/", kind: tar.TypeDir},
		{name: "my site/index.html", body: "<h1>merhaba</h1>"},
		{name: "my site/çay/liste.txt", body: "demli"},
		{name: "my site/run", body: "#!/bin/sh\necho hi"},
		{name: "my site/tool", body: "binary", mode: 0o755},
		{name: "my site/empty/", kind: tar.TypeDir},
		{name: "my site/.env", body: "\ufeffKEY=secret-value\n"},
		{name: "my site/api/.env.production.local", body: "KEY=other"},
		{name: "my site/.env.example", body: "KEY="},
		{name: "my site/node_modules/x/index.js", body: "x"},
		{name: "my site/.git/config", body: "x"},
		{name: "my site/.DS_Store", body: "x"},
		{name: "my site/._index.html", body: "x"},
		{name: "__MACOSX/my site/._index.html", body: "x"},
		{name: "my site/.gitignore", body: "/dist/\n*.log\n!keep.log\n"},
		{name: "my site/dist/app.js", body: "x"},
		{name: "my site/dist/keep.log", body: "x"}, // below a folder that is left out nothing comes back
		{name: "my site/a.log", body: "x"},
		{name: "my site/keep.log", body: "x"},
		{name: "my site/sub/.gitignore", body: "!b.log\n"},
		{name: "my site/sub/b.log", body: "x"},
	}
	want := ".env.example .gitignore empty/ index.html keep.log run sub/.gitignore sub/b.log tool çay/liste.txt"
	windows := slices.Clone(files)
	for i := range windows {
		windows[i].name = strings.ReplaceAll(windows[i].name, "/", `\`)
	}
	plain := func(b []byte) []byte {
		r, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		out, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for kind, sent := range map[string][]byte{
		"zip": zipped(t, files...), "zip from Windows": zipped(t, windows...), "tar.gz": archive(t, files...), "tar": plain(archive(t, files...)),
	} {
		seen, packed, err := clean(t, sent, false)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if got := names(tree(t, packed)); got != want {
			t.Errorf("%s:\n got %s\nwant %s", kind, got, want)
		}
		if seen.env != "KEY=secret-value\n" || !seen.envFile || !seen.packages || seen.ignored != 3 || seen.files != 9 {
			t.Errorf("%s: %+v", kind, seen)
		}
		modes := map[string]int64{}
		r := tar.NewReader(bytes.NewReader(plain(packed)))
		for h, err := r.Next(); err == nil; h, err = r.Next() {
			modes[h.Name] = h.Mode
		}
		if modes["code/run"] != 0o755 || modes["code/tool"] != 0o755 || modes["code/index.html"] != 0o644 {
			t.Errorf("%s: %v", kind, modes)
		}
	}
	// The command line followed .gitignore already and knows about files Git holds in spite of it.
	if seen, packed, err := clean(t, archive(t, files...), true); err != nil || seen.ignored != 0 || !strings.Contains(names(tree(t, packed)), "dist/app.js") {
		t.Errorf("as it is: %+v %v", seen, err)
	}
}

func TestCleanUpFindsTheTop(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"a/a/index.html a/a/x/y.css", "index.html x/y.css"},
		{"index.html css/a.css", "css/a.css index.html"},
		{"./index.html ./css/a.css", "css/a.css index.html"},
		{"/web/index.html /web/css/a.css", "css/a.css index.html"},
		{"web/index.html api/go.mod", "api/go.mod web/index.html"},
	} {
		var files []file
		for name := range strings.FieldsSeq(c.in) {
			files = append(files, file{name: name, body: "x"})
		}
		_, packed, err := clean(t, zipped(t, files...), false)
		if err != nil {
			t.Errorf("%s: %v", c.in, err)
			continue
		}
		if got := names(tree(t, packed)); got != c.want {
			t.Errorf("%s: %s, want %s", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ top, root, want string }{
		{"p/", "", "p/"}, {"p/web/", "", "p/web/"}, {"p/web/", "web", "p/"}, {"p/apps/", "apps/web", "p/"}, {"p/apps/web/", "/apps/web/", "p/"},
		{"web/", "web", ""}, {"p/web/x/", "web", "p/web/x/"}, {"p/myweb/", "web", "p/myweb/"}, {"p/we/", "web", "p/we/"}, {"", "web", ""},
	} {
		if got := around(c.top, c.root); got != c.want {
			t.Errorf("around(%q, %q) = %q, want %q", c.top, c.root, got, c.want)
		}
	}
	if _, packed, err := clean(t, archive(t, file{name: "web/a.html", body: "x"}), true); err != nil || names(tree(t, packed)) != "web/a.html" {
		t.Errorf("the command line sends no folder around the code: %v", err)
	}
	seen, _, err := clean(t, zipped(t, file{name: "p/web/.env", body: "A=1"}, file{name: "p/web/x", body: "x"}, file{name: "p/go.mod", body: "x"}), false)
	if err != nil || seen.env != "" || !seen.envFile {
		t.Errorf("a .env below the top belongs to something else: %+v %v", seen, err)
	}
}

func TestCleanUpRefuses(t *testing.T) {
	ok := file{name: "p/index.html", body: "x"}
	locked := zipped(t, ok)
	for _, sign := range []string{"PK\x03\x04", "PK\x01\x02"} { // the bit that says "encrypted", in both places
		at := bytes.Index(locked, []byte(sign)) + map[string]int{"PK\x03\x04": 6, "PK\x01\x02": 8}[sign]
		locked[at] |= 1
	}
	strange := zipped(t, ok)
	for sign, off := range map[string]int{"PK\x03\x04": 8, "PK\x01\x02": 10} {
		strange[bytes.Index(strange, []byte(sign))+off] = 9
	}
	good := archive(t, ok, file{name: "p/big", body: strings.Repeat("0123456789", 5000)})
	for name, c := range map[string]struct {
		sent []byte
		want string
	}{
		"text":    {[]byte("hello"), "upload_unknown_kind"},
		"nothing": {nil, "upload_unknown_kind"},
		"gzip, no tar": {func() []byte {
			var b bytes.Buffer
			w := gzip.NewWriter(&b)
			_, _ = io.WriteString(w, "just text")
			_ = w.Close()
			return b.Bytes()
		}(), "upload_unknown_kind"},
		"cut zip":        {zipped(t, ok)[:60], "upload_damaged"},
		"cut tar.gz":     {good[:len(good)-30], "upload_damaged"},
		"empty zip":      {zipped(t), "upload_empty"},
		"only junk":      {zipped(t, file{name: "p/node_modules/a.js", body: "x"}, file{name: "p/.env", body: "x"}), "upload_empty"},
		"locked":         {locked, "upload_locked"},
		"unknown method": {strange, "upload_unknown_method"},
		"up":             {zipped(t, ok, file{name: "p/../../evil", body: "x"}), "upload_unsafe_file"},
		"link up":        {zipped(t, ok, file{name: "p/l", link: "../../etc"}), "upload_unsafe_file"},
		"link absolute":  {archive(t, ok, file{name: "p/l", kind: tar.TypeSymlink, link: "/etc/passwd"}), "upload_unsafe_file"},
		"device":         {archive(t, ok, file{name: "p/dev", kind: tar.TypeChar}), "upload_unsafe_file"},
		"hard link":      {archive(t, ok, file{name: "p/h", kind: tar.TypeLink, link: "p/index.html"}), "upload_unsafe_file"},
	} {
		if _, _, err := clean(t, c.sent, false); code(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
	want := "-> ../index.html"
	if runtime.GOOS == "windows" { // as with Git there: a small file that holds the place
		want = "../index.html"
	}
	if _, packed, err := clean(t, zipped(t, ok, file{name: "p/a/l", link: "../index.html"}), false); err != nil || tree(t, packed)["a/l"] != want {
		t.Errorf("a link inside is fine: %q %v", tree(t, packed)["a/l"], err)
	}
}

func (b *bench) keepUploads() string {
	dir := b.t.TempDir()
	b.s.uploadDir, b.s.inspectDir = filepath.Join(dir, "uploads"), filepath.Join(dir, "inspect")
	return b.s.uploadDir
}

type sentAnswer struct {
	Item    Upload
	Found   *Detected
	Problem core.Text
	Notes   []core.Text
	Env     string
	apiFailure
}

func (b *bench) send(query string, body []byte) (int, sentAnswer) {
	b.t.Helper()
	r := httptest.NewRequest("POST", "/api/v1/uploads?"+query, bytes.NewReader(body))
	r.Header.Set("X-Gocker", "1")
	w := httptest.NewRecorder()
	b.h.ServeHTTP(w, r)
	var out sentAnswer
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		b.t.Fatal(err)
	}
	return w.Code, out
}

func (b *bench) uploadApp(id string) {
	b.t.Helper()
	err := b.db.CreateApp(context.Background(), core.App{ID: id, Slug: strings.ReplaceAll(id, "_", "-"), Name: id, Source: core.SourceUpload, Driver: core.DriverDocker, Desired: core.StateRunning, CreatedBy: "user_1"}, nil, nil)
	if err != nil {
		b.t.Fatal(err)
	}
}

func TestSentCodeBecomesAnApp(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	dir := b.keepUploads()
	b.s.detect = func(ctx context.Context, dir, sub string) (Detected, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("upload detection did not receive the inspection deadline")
		}
		if _, err := os.Stat(filepath.Join(dir, sub, "index.html")); err != nil {
			return Detected{}, errors.New("internal reason")
		}
		return Detected{Language: "static", Port: 80}, nil
	}
	sent := zipped(t, file{name: "site/index.html", body: "one"}, file{name: "site/.env", body: "A=1"}, file{name: "site/docs/x", body: "x"})
	status, got := b.send("name="+url.QueryEscape("site\n.zip"), sent)
	if status != 200 || got.Found == nil || got.Found.Port != 80 || got.Env != "A=1" || len(got.Notes) != 1 || got.Item.Files != 2 || got.Item.Name != "site" {
		t.Fatalf("%d %+v", status, got)
	}
	var again struct {
		Found   *Detected
		Problem core.Text
	}
	if c := b.call("GET", "/uploads/"+got.Item.ID+"/inspect?dir=docs", "", &again); c != 200 || again.Found != nil || again.Problem.IsZero() || strings.Contains(again.Problem.EN, "internal reason") {
		t.Errorf("%d %+v", c, again)
	}
	b.wantFail("GET", "/uploads/"+got.Item.ID+"/inspect?dir=../x", "", 400, "dir_invalid")

	// It belongs to the person who sent it, and to one app only.
	b.uploadApp("app_1")
	b.uploadApp("app_2")
	if err := b.s.Waiting(ctx, got.Item.ID, "user_2"); code(err) != "upload_gone" {
		t.Error(err)
	}
	if err := b.s.Give(ctx, got.Item.ID, "user_2", "app_1"); code(err) != "upload_gone" {
		t.Error(err)
	}
	if _, err := b.s.Unpack(ctx, "app_1", filepath.Join(t.TempDir(), "w"), nil); code(err) != "code_missing" {
		t.Error(err)
	}
	if err := b.s.Give(ctx, got.Item.ID, "user_1", "app_1"); err != nil {
		t.Fatal(err)
	}
	if err := b.s.Give(ctx, got.Item.ID, "user_1", "app_2"); code(err) != "upload_gone" {
		t.Error(err)
	}
	read := func(want string) {
		t.Helper()
		var log bytes.Buffer
		to := filepath.Join(t.TempDir(), "w")
		c, err := b.s.Unpack(ctx, "app_1", to, &log)
		if err != nil || c.Message == "" || c.SHA != "" || !strings.Contains(log.String(), "Unpacking") {
			t.Fatalf("%+v %v %q", c, err, log.String())
		}
		if text, err := os.ReadFile(filepath.Join(to, "index.html")); err != nil || string(text) != want {
			t.Fatalf("%q %v", text, err)
		}
	}
	read("one")

	// Newer code takes its place, and the older file goes.
	_, next := b.send("appId=app_1&name=site2", zipped(t, file{name: "index.html", body: "two"}))
	if err := b.s.Give(ctx, next.Item.ID, "user_1", "app_1"); err != nil {
		t.Fatal(err)
	}
	read("two")

	// A copy of the app has code of its own.
	if err := b.s.Copy(ctx, "app_9", "app_2", "user_1"); code(err) != "code_missing" {
		t.Error(err)
	}
	if err := b.s.Copy(ctx, "app_1", "app_2", "user_1"); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(t.TempDir(), "w")
	if _, err := b.s.Unpack(ctx, "app_2", to, nil); err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(filepath.Join(to, "index.html")); err != nil || string(text) != "two" {
		t.Errorf("%q %v", text, err)
	}
	b.s.TidyUploads(ctx)
	if list, err := os.ReadDir(dir); err != nil || len(list) != 2 {
		t.Errorf("%v %v", list, err)
	}
	if err := b.db.DeleteApp(ctx, "app_2"); err != nil {
		t.Fatal(err)
	}
	b.s.TidyUploads(ctx)
	read("two")
	if list, err := os.ReadDir(dir); err != nil || len(list) != 1 || !strings.HasPrefix(list[0].Name(), next.Item.ID) {
		t.Errorf("%v %v", list, err)
	}

	// Without the file there is a sentence, not a riddle; a deleted app leaves nothing behind.
	if err := b.db.DeleteApp(ctx, "app_1"); err != nil {
		t.Fatal(err)
	}
	b.s.TidyUploads(ctx)
	if list, err := os.ReadDir(dir); err != nil || len(list) != 0 {
		t.Errorf("%v %v", list, err)
	}
}

func TestWhoMaySendCode(t *testing.T) {
	b := newBench(t)
	dir := b.keepUploads()
	b.uploadApp("app_sent")
	b.app("app_git", b.connect(), "main", false, core.StateRunning)
	body := zipped(t, file{name: "index.html", body: "x"})
	person := func(l core.Level, caps ...core.Cap) *core.Principal {
		return &core.Principal{UserID: "user_9", Caps: caps, Grants: []core.Grant{{Kind: core.GrantApp, TargetID: "*", Level: l}}}
	}
	for _, c := range []struct {
		who    *core.Principal
		query  string
		status int
		code   string
	}{
		{person(core.LevelUse), "", 403, "forbidden"},
		{person(core.LevelUse, core.CapAppsCreate), "", 200, ""},
		{person(core.LevelUse, core.CapAppsCreate), "appId=app_sent", 403, "forbidden"},
		{person(core.LevelNone, core.CapAppsCreate), "appId=app_sent", 404, "not_found"},
		{person(core.LevelManage), "appId=app_sent", 200, ""},
		{person(core.LevelManage), "appId=app_git", 409, "code_not_sent"},
		{person(core.LevelManage), "appId=app_none", 404, "not_found"},
	} {
		b.user = c.who
		if status, got := b.send(c.query, body); status != c.status || got.Error.Code != c.code {
			t.Errorf("%+v %q: %d %s", c.who, c.query, status, got.Error.Code)
		}
	}
	b.exec(`UPDATE apps SET driver = 'process' WHERE id = 'app_sent'`)
	b.user = person(core.LevelManage)
	if status, _ := b.send("appId=app_sent", body); status != 403 {
		t.Errorf("a program for the machine itself: %d", status)
	}
	b.user = owner
	if status, got := b.send("", []byte("hello")); status != 400 || got.Error.Code != "upload_unknown_kind" {
		t.Errorf("%d %+v", status, got.Error)
	}
	for range uploadsAtOnce {
		b.s.uploads <- struct{}{}
	}
	if status, _ := b.send("", body); status != 429 {
		t.Errorf("all slots taken: %d", status)
	}
	if list, _ := filepath.Glob(filepath.Join(dir, "*.[pn]*")); len(list) != 0 {
		t.Errorf("left behind: %v", list)
	}
}

func TestUnusedCodeGoes(t *testing.T) {
	b, ctx := newBench(t), context.Background()
	dir := b.keepUploads()
	b.at = time.Now()
	body := zipped(t, file{name: "index.html", body: "x"})
	_, first := b.send("", body)
	b.uploadApp("app_1")
	if err := b.s.Give(ctx, first.Item.ID, "user_1", "app_1"); err != nil {
		t.Fatal(err)
	}
	_, second := b.send("", body)
	b.s.arriving("code_coming", true)
	for _, name := range []string{"code_gone.tar.gz", "code_coming.tar.gz.part", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	left := func() string {
		list, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]string{}
		for _, e := range list {
			m[strings.NewReplacer(first.Item.ID, "used", second.Item.ID, "waiting").Replace(e.Name())] = ""
		}
		return names(m)
	}
	b.s.TidyUploads(ctx)
	if got := left(); got != "code_coming.tar.gz.part notes.txt used.tar.gz waiting.tar.gz" {
		t.Error(got)
	}
	b.sleep(uploadWaits + time.Minute)
	b.s.TidyUploads(ctx)
	if got := left(); got != "code_coming.tar.gz.part notes.txt used.tar.gz" {
		t.Error(got)
	}
	if err := b.s.Give(ctx, second.Item.ID, "user_1", "app_1"); code(err) != "upload_gone" {
		t.Error(err)
	}
	if m := httpx.Message(errUploadGone); m.TR == "" {
		t.Error("no Turkish")
	}
}
