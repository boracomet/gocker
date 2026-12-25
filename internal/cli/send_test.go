package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// project makes a folder with an app in it.
func project(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "site")
	for name, text := range map[string]string{
		"index.html": "<h1>hi</h1>", "run.sh": "#!/bin/sh", ".env": "PASSWORD=hunter2", ".gitignore": "*.log\n",
		"a.log": "hunter2", "node_modules/x/index.js": "x", "css/ü.css": "x",
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		mode := os.FileMode(0o644)
		if name == "run.sh" {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func packedNames(t *testing.T, body string) string {
	t.Helper()
	z, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	r := tar.NewReader(z)
	for {
		h, err := r.Next()
		if err == io.EOF {
			return strings.Join(out, " ")
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "run.sh" && h.Mode != 0o755 && runtime.GOOS != "windows" {
			t.Errorf("run.sh has mode %o", h.Mode)
		}
		out = append(out, h.Name)
	}
}

const arrived = `{"item":{"id":"code_1","name":"site","size":10,"files":4},"notes":[{"en":"A note.","tr":"Bir not."}],"env":"","problem":{"en":"","tr":""},"found":`

func newApp(f *fakePanel) {
	f.json("POST /apps", `{"item":{"id":"app_site","slug":"site","name":"Site","source":"upload"},"deployment":{"id":"dep_1","number":1,"status":"queued"}}`)
	f.json("GET /drivers", `{"items":[{"name":"docker","available":true},{"name":"process","available":true}]}`)
	f.json("GET /apps/app_site", `{"item":{"id":"app_site","state":"running","url":"https://site.example.com"}}`)
	f.streams("GET /deployments/dep_1/stream", func(send sender, _ *http.Request) {
		send("status", `{"id":"dep_1","number":1,"status":"live","error":{"en":"","tr":""}}`)
		send("end", "{}")
	})
}

func TestCreateFromFolder(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	newApp(f)
	dir := project(t)
	for _, c := range []struct{ found, option, says, body string }{
		{`{"detected":"static","label":"HTML","port":80}`, "", "looks like HTML", `{"buildMethod":"auto","driver":"docker","name":"Site","port":80,"source":"upload","uploadId":"code_1","web":true}`},
		{`{"detected":"node","label":"Node.js","port":0}`, "", "port 3000", `{"buildMethod":"auto","driver":"docker","name":"Site","port":3000,"source":"upload","uploadId":"code_1","web":true}`},
		{`{"detected":"node","label":"Node.js","port":4000}`, "--port=0", "looks like", `{"buildMethod":"auto","driver":"docker","name":"Site","port":0,"source":"upload","uploadId":"code_1","web":false}`},
		{`{"detected":"node","label":"Node.js","port":4000,"runCmd":"npm start"}`, "--no-container", "started with: npm start", `{"buildMethod":"command","driver":"process","name":"Site","port":4000,"runCmd":"npm start","source":"upload","uploadId":"code_1","web":true}`},
		{`{"dockerfile":true,"port":8080}`, "--port=9000", "Found a Dockerfile", `{"buildMethod":"dockerfile","dockerfile":"Dockerfile","driver":"docker","name":"Site","port":9000,"source":"upload","uploadId":"code_1","web":true}`},
		{`{"compose":{"file":"compose.yaml","service":"web","port":8000,"services":[{"name":"web"},{"name":"db"}]}}`, "", "Found a compose file: compose.yaml", `{"compose":{"file":"compose.yaml","service":"web"},"driver":"compose","name":"Site","port":8000,"source":"upload","uploadId":"code_1","web":true}`},
		{`{"compose":{"file":"compose.yaml","service":"","port":0,"services":[{"name":"bot"}]}}`, "", "compose.yaml", `{"compose":{"file":"compose.yaml","service":""},"driver":"compose","name":"Site","port":0,"source":"upload","uploadId":"code_1","web":false}`},
	} {
		f.json("POST /uploads", arrived+c.found+"}")
		args := []string{"create", "Site", dir}
		if c.option != "" {
			args = append(args, c.option)
		}
		gocker(t, args...).want(t, 0, "Sending site, files: 4", "A note.", c.says, "gocker deploy site", ".env file was not sent", "https://site.example.com")
		if got := f.body("POST /apps"); got != c.body {
			t.Errorf("%s\n got %s\nwant %s", c.found, got, c.body)
		}
		sent := f.body("POST /uploads")
		if got := packedNames(t, sent); got != ".gitignore css/ü.css index.html run.sh" {
			t.Errorf("sent %s", got)
		}
	}
	if got := f.requests(); !strings.Contains(strings.Join(got, "\n"), "POST /uploads?asIs=1&name=site\n") {
		t.Errorf("%v", got)
	}
}

func TestCreateFromOneFolderOfAProject(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	newApp(f)
	dir := project(t)
	f.json("POST /uploads", arrived+`null}`)
	f.json("GET /uploads/code_1/inspect", `{"found":{"detected":"node","label":"Node.js","port":4000}}`)
	gocker(t, "create", "Site", dir, "--dir", "apps/web/").want(t, 0, "looks like Node.js")
	if got := f.body("POST /apps"); got != `{"buildMethod":"auto","driver":"docker","name":"Site","port":4000,"rootDir":"apps/web","source":"upload","uploadId":"code_1","web":true}` {
		t.Errorf("got %s", got)
	}
	if got := strings.Join(f.requests(), "\n"); !strings.Contains(got, "GET /uploads/code_1/inspect?dir=apps%2Fweb") {
		t.Errorf("%v", got)
	}
	f.json("GET /uploads/code_1/inspect", `{"found":null,"problem":{"en":"There is no such folder.","tr":"Böyle bir klasör yok."}}`)
	gocker(t, "create", "Site", dir, "--dir=none").want(t, 1, "There is no such folder.")
	gocker(t, "create", "Site", "--template=postgres", "--dir=apps/web").want(t, 2, "takes no folder")
}

// homeLink is another way to write the home folder; where there are no links, the folder itself.
func homeLink(t *testing.T) string {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	if link := filepath.Join(t.TempDir(), "me"); os.Symlink(home, link) == nil {
		return link
	}
	return home
}

func TestCreateMakesNothing(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	newApp(f)
	dir := project(t)
	empty := t.TempDir()
	gocker(t, "create", "blog", dir).want(t, 1, "There is an app called Blog already", "gocker deploy blog")
	gocker(t, "create", "Site", filepath.Join(dir, "none")).want(t, 1, "There is no folder or file called")
	gocker(t, "create", "Site", empty).want(t, 1, "There are no files to send")
	gocker(t, "create", "Site", homeLink(t)).want(t, 1, "is not the folder of a project")
	f.json("POST /uploads", arrived+`{"dockerfile":true}}`)
	gocker(t, "create", "Site", dir, "--no-container").want(t, 1, "without a container")
	f.json("POST /uploads", arrived+"null}")
	gocker(t, "create", "Site", dir).want(t, 1, "could not recognise this code")
	f.json("POST /uploads", arrived+`{"detected":"","notes":[]}}`)
	gocker(t, "create", "Site", dir).want(t, 1, "could not recognise this code")
	f.json("POST /uploads", strings.Replace(arrived, `"problem":{"en":"","tr":""}`, `"problem":{"en":"The folder is strange.","tr":"x"}`, 1)+"null}")
	gocker(t, "create", "Site", dir).want(t, 1, "The folder is strange.")
	f.answer("POST /uploads", 400, `{"error":{"code":"upload_too_big","message":{"en":"This is too big.","tr":"x"}}}`)
	gocker(t, "create", "Site", dir).want(t, 1, "This is too big.")
	before := len(f.requests())
	f.json("GET /drivers", `{"items":[{"name":"docker","available":false,"problem":{"en":"Docker is not running.","tr":"x"},"fix":{"en":"Start it.","tr":"x"}}]}`)
	gocker(t, "create", "Site", dir).want(t, 1, "Docker is not running. Start it. To run", "--no-container")
	if strings.Contains(strings.Join(f.requests()[before:], " "), "/uploads") {
		t.Error("sent for nothing")
	}
	if got := f.body("POST /apps"); got != "" {
		t.Errorf("an app was made: %s", got)
	}
}

func TestDeployFolder(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	deploying(f)
	newApp(f)
	dir := project(t)
	gocker(t, "deploy", "blog", dir, "--no-wait").want(t, 1, "does not run code that was sent by hand")
	f.json("GET /apps", `{"items":[{"id":"app_site","slug":"site","name":"Site","source":"upload","state":"running"}]}`)
	f.json("POST /apps/app_site/deploy", `{"deployment":{"id":"dep_1","number":1,"status":"queued"}}`)
	f.json("POST /uploads", arrived+"null}")
	gocker(t, "deploy", "site", dir).want(t, 0, "Sending site", "Version 1 of Site is live.")
	if got := f.body("POST /apps/app_site/deploy"); got != `{"uploadId":"code_1"}` {
		t.Error(got)
	}
	gocker(t, "deploy", "site", "--no-wait").want(t, 0, "once more", "gocker deploy site .")
	if got := f.body("POST /apps/app_site/deploy"); got != `{"commitSha":""}` {
		t.Error(got)
	}

	// A packed file goes as it is, and the panel does what is left to do.
	zip := filepath.Join(t.TempDir(), "my site.zip")
	content := append([]byte("PK\x03\x04"), bytes.Repeat([]byte{0, 1, 2, 255}, 5000)...)
	if err := os.WriteFile(zip, content, 0o600); err != nil {
		t.Fatal(err)
	}
	gocker(t, "deploy", "site", zip, "--no-wait").want(t, 0, "Sending my site.zip")
	if f.body("POST /uploads") != string(content) {
		t.Error("the file was changed on its way")
	}
	q := url.Values{"appId": {"app_site"}, "name": {"my site.zip"}}
	if all := strings.Join(f.requests(), "\n") + "\n"; !strings.Contains(all, "POST /uploads?"+q.Encode()+"\n") || !strings.Contains(all, "POST /uploads?appId=app_site&asIs=1&name=site\n") {
		t.Error(all)
	}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		if err := os.Chmod(filepath.Join(dir, "index.html"), 0); err != nil {
			t.Fatal(err)
		}
		gocker(t, "deploy", "site", dir, "--no-wait").want(t, 1, "We could not read index.html")
	}
}
