package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const scanFound = `{"files":12,"packages":3,"online":false,"counts":{"critical":1,"high":0,"medium":1,"low":0},"notes":[{"en":"Two files were too large.","tr":"İki dosya çok büyüktü."}],"findings":[
	{"kind":"package","severity":"medium","title":{"en":"Old package","tr":"Eski paket"},"package":"left-pad","version":"1.0.0","fixedIn":"1.0.1","file":"package-lock.json","link":"https://osv.dev/x"},
	{"kind":"secret","severity":"critical","title":{"en":"AWS key in the code","tr":"Kodda AWS anahtarı"},"fix":{"en":"Replace it.","tr":"Değiştirin."},"file":"config\u001b[2J.js","line":7},
	{"kind":"secret","severity":"high","title":{"en":"Ignored one","tr":"x"},"ignored":true}]}`

func TestScanFolder(t *testing.T) {
	home(t) // no panel
	real := scanDir
	defer func() { scanDir = real }()
	var gotDir string
	var gotOnline bool
	answer, fails := scanFound, error(nil)
	scanDir = func(_ context.Context, dir string, online bool) ([]byte, error) {
		gotDir, gotOnline = dir, online
		return []byte(answer), fails
	}
	dir := t.TempDir()
	r := gocker(t, "scan", dir, "--online")
	r.want(t, 1, "Urgent: AWS key in the code\n  config.js:7\n  Replace it.\n", "left-pad 1.0.0 → 1.0.1", "Two files were too large.", "Urgent: 1 · Medium: 1 (12 files, 3 packages)")
	if gotDir != dir || !gotOnline || strings.Contains(r.out, "Ignored one") || strings.Index(r.out, "AWS") > strings.Index(r.out, "left-pad") {
		t.Errorf("%s %v\n%s", gotDir, gotOnline, r.out)
	}
	gocker(t, "scan", dir, "--json").want(t, 1, `"critical": 1`)
	answer = `{"files":1,"packages":0,"counts":{"critical":0,"high":0,"medium":2,"low":0},"findings":[]}`
	gocker(t, "scan").want(t, 0)
	if !filepath.IsAbs(gotDir) || gotOnline {
		t.Errorf("scanned %s, online %v", gotDir, gotOnline)
	}
	gocker(t, "scan", filepath.Join(dir, "missing")).want(t, 1, "There is no folder called")
	fails = errors.New("open /x: denied")
	if r := gocker(t, "scan", dir); r.code != 1 || strings.Contains(r.err, "denied") {
		t.Errorf("%+v", r)
	}
	fails = &core.Error{Code: "x", Message: core.T("Its own words.", "x")}
	gocker(t, "scan", dir).want(t, 1, "Its own words.")
}

func TestScanOfApp(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	good := `"files":3,"counts":{},"findings":[],"finishedAt":1700000000000,"commitSha":"a1b2c3d4e5"}`
	for _, c := range []struct {
		body, says string
		code       int
	}{
		{`{"status":"never","findings":[]}`, "not scanned yet", 0},
		{`{"status":"unsupported","findings":[]}`, "neither code of yours nor an image", 0},
		{`{"status":"done","online":true,"files":0,"findings":[],"images":[{"file":"nginx:1.27","system":"Debian GNU/Linux 13","packages":116,"unfixed":{"critical":2,"high":1,"low":7},"note":{}}]}`, "10 more known holes in this image have no fix yet, 3 of them urgent or serious.", 0},
		{`{"status":"done","files":0,"findings":[],"images":[{"file":"tiny:1","packages":0,"unfixed":{},"note":{"en":"No list in it.","tr":"x"}}]}`, "No list in it.", 1},
		{`{"status":"done",` + good, "Nothing found (3 files, 0 packages).", 0},
		{`{"status":"done",` + scanFound[1:], "AWS key in the code", 1},
		{`{"status":"done","files":0,"findings":[]}`, "No file was looked at", 1},
		{`{"status":"running","findings":[]}`, "first scan of this app is still running", 1},
		{`{"status":"running",` + good, "result of the one before it.", 0},
		{`{"status":"failed","error":{"en":"No repository.","tr":"x"},"findings":[]}`, "No repository.\nThere is no earlier result", 1},
		{`{"status":"failed","error":{"en":"No repository.","tr":"x"},` + good, "result of the one before it.\na1b2c3d\n", 1},
	} {
		f.json("GET /apps/app_blog/scan", c.body)
		r := gocker(t, "scan", "--app", "blog")
		if r.want(t, c.code); !strings.Contains(r.out, c.says) && !strings.Contains(r.err+r.out, c.says) {
			t.Errorf("%s: %q is missing in\n%s%s", c.body, c.says, r.out, r.err)
		}
		if all := strings.Contains(r.out, "Nothing found"); all != (strings.Contains(c.body, good) || strings.Contains(c.body, "nginx")) {
			t.Errorf("%s: %s", c.body, r.out)
		}
		gocker(t, "scan", "--app", "blog", "--json").want(t, c.code, `"findings"`)
	}
}

// The words between this client and the scanner must match, or CI would pass with a leaked key.
func TestScanFolderForReal(t *testing.T) {
	home(t)
	dir := t.TempDir()
	r := gocker(t, "scan", dir)
	r.want(t, 1, "No file was looked at") // a build must not go on because of a wrong folder
	if strings.Contains(r.out+r.err, "Nothing found") {
		t.Error("an empty folder looks like good news")
	}
	gocker(t, "scan", dir, "--json").want(t, 1, `"files": 0`)
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gocker(t, "scan", dir).want(t, 0, "Nothing found (1 files")
	// Put together here, so this file itself holds nothing that looks like a key.
	key := "-----BEGIN RSA " + "PRIVATE KEY-----\n" + strings.Repeat("MIIEpAIBAAKCAQEAx7bq3Zr9", 8) + "\n-----END RSA " + "PRIVATE KEY-----\n"
	if err := os.WriteFile(filepath.Join(dir, "deploy.pem"), []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	r = gocker(t, "scan", dir)
	r.want(t, 1, "deploy.pem")
	if strings.Contains(r.out+r.err, "MIIEpAIB") {
		t.Error("a found secret was printed")
	}
}
