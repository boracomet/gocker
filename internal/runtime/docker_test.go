package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

type ctxT = context.Context

var bg = context.Background()

const appImage = "gocker/blog:3"

func dockerSpec() core.InstanceSpec {
	return core.InstanceSpec{
		App:          core.App{ID: "app_1", Slug: "blog", Port: 3000, MemoryMB: 256, CPUMilli: 9000, RunCmd: "npm start && true"},
		DeploymentID: "dep_1", Artifact: appImage,
		Env:     []core.EnvVar{{Key: "TOKEN", Value: "a=b c"}, {Key: "PORT", Value: "1"}},
		Volumes: []core.Volume{{Name: "data", Path: "/srv/data"}},
	}
}

func panelOf(t *testing.T, d *Docker) string {
	t.Helper()
	_, panel, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	return panel
}

func TestDockerStart(t *testing.T) {
	f := newFakeEngine(t)
	f.user = "node"
	f.archives["/etc/passwd"] = makeTar(t, entry{name: "passwd", body: "root:x:0:0:root:/root:/bin/sh\nnode:x:1000:1001::/home/node:/bin/sh\n"})
	d := f.driver(t.TempDir())
	f.images[appImage] = ownImage(panelOf(t, d), "app_1")
	in, err := d.Start(bg, dockerSpec())
	if err != nil {
		t.Fatal(err)
	}
	c := f.containers[in.ID]
	if in.Addr != "127.0.0.1:"+strings.TrimPrefix(in.Addr, "127.0.0.1:") || !strings.HasPrefix(in.Addr, "127.0.0.1:4") || !in.Running || in.AppID != "app_1" || in.DeploymentID != "dep_1" || in.Restarts != 2 || in.StartedAt != 1700000000000 {
		t.Errorf("%+v", in)
	}
	r, h := c.req, c.req.HostConfig
	if r.Labels[labelApp] != "app_1" || r.Labels[labelDeployment] != "dep_1" || r.Labels[labelManaged] != "true" || !strings.HasPrefix(r.Labels[labelPanel], "pnl_") {
		t.Errorf("labels %v", r.Labels)
	}
	if b := h.PortBindings["3000/tcp"]; len(b) != 1 || b[0].HostIp != "127.0.0.1" || b[0].HostPort != "" {
		t.Errorf("published on %v", h.PortBindings)
	}
	if h.Memory != 256<<20 || h.MemorySwap != h.Memory || h.NanoCpus != 2e9 || h.PidsLimit != 512 || h.RestartPolicy.Name != "unless-stopped" || h.Init == nil || !*h.Init {
		t.Errorf("limits %+v", h)
	}
	if !slices.Contains(h.SecurityOpt, "no-new-privileges") || !slices.Contains(h.CapDrop, "NET_RAW") || slices.Contains(h.CapDrop, "SETUID") {
		t.Errorf("rights %v %v", h.SecurityOpt, h.CapDrop)
	}
	if len(h.Mounts) != 1 || h.Mounts[0].Type != "volume" || h.Mounts[0].Source != "gocker_app_1_data" || h.Mounts[0].Target != "/srv/data" {
		t.Errorf("mounts %+v", h.Mounts)
	}
	if h.LogConfig.Type != "json-file" || h.LogConfig.Config["max-size"] != "10m" || h.LogConfig.Config["max-file"] != "3" {
		t.Errorf("logs %+v", h.LogConfig)
	}
	if !slices.Equal(r.Env, []string{"TOKEN=a=b c", "PORT=3000"}) || !slices.Equal(r.Entrypoint, []string{"sh", "-c"}) || !slices.Equal(r.Cmd, []string{"npm start && true"}) {
		t.Errorf("env %q entrypoint %q cmd %q", r.Env, r.Entrypoint, r.Cmd)
	}
	if network := "gocker-" + r.Labels[labelPanel]; h.NetworkMode != network || !f.networks[network] || !slices.Equal(r.NetworkingConfig.EndpointsConfig[network].Aliases, []string{"blog"}) {
		t.Errorf("network %q %+v", h.NetworkMode, r.NetworkingConfig)
	}
	if l := f.volumes["gocker_app_1_data"]; l[labelPanel] != r.Labels[labelPanel] || l[labelApp] != "app_1" {
		t.Errorf("volume labels %v", l)
	}
	// New storage belongs to the user the image runs as.
	if dir := tarHeaders(t, f.put[in.ID])["srv/data/"]; dir.Uid != 1000 || dir.Gid != 1001 || dir.Typeflag != tar.TypeDir {
		t.Errorf("owner %d:%d", dir.Uid, dir.Gid)
	}

	// The next container finds its storage and leaves it as it is.
	second, err := d.Start(bg, dockerSpec())
	if err != nil {
		t.Fatal(err)
	}
	if f.put[second.ID] != nil {
		t.Error("existing storage was changed")
	}
	if all, err := d.List(bg); err != nil || len(all) != 2 {
		t.Errorf("%+v %v", all, err)
	}
	if err := d.Stop(bg, in.ID, 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if q := f.queries["POST /containers/"+in.ID+"/stop"]; q != "t=2" {
		t.Errorf("stop asked with %q", q)
	}
	again, err := d.StartExisting(bg, in.ID)
	if err != nil || !again.Running || again.Addr == in.Addr {
		t.Errorf("a new start must report the new port: %+v %v", again, err)
	}
	if err := d.Remove(bg, in.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(bg, in.ID); err != nil {
		t.Errorf("removing twice: %v", err)
	}
	if len(f.volumes) != 1 || f.queries["DELETE /containers/"+in.ID] != "force=1" {
		t.Error("removing a container deleted storage")
	}
	// A panel that starts again still knows its containers; another panel does not see them.
	if all, err := f.driver(d.opts.Dir).List(bg); err != nil || len(all) != 1 {
		t.Errorf("%+v %v", all, err)
	}
	if all, err := f.driver(t.TempDir()).List(bg); err != nil || len(all) != 0 {
		t.Errorf("%+v %v", all, err)
	}
}

func TestDockerStartCleansUp(t *testing.T) {
	f := newFakeEngine(t)
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	f.startError = `exec: "npm": executable file not found in $PATH`
	d := f.driver("")
	_, err := d.Start(bg, dockerSpec())
	wantCode(t, err, "command_not_found")
	if len(f.containers) != 0 || len(f.volumes) != 0 {
		t.Errorf("left %d containers and %d volumes", len(f.containers), len(f.volumes))
	}
	f.volumes["gocker_app_1_data"] = panelLabels(sharedPanel, nil)
	if _, err = d.Start(bg, dockerSpec()); err == nil || len(f.volumes) != 1 {
		t.Error("a failed start deleted storage that was there before")
	}
	f.volumes["gocker_app_1_data"] = labels{}
	_, err = d.Start(bg, dockerSpec())
	wantCode(t, err, "volume_foreign")

	s := dockerSpec()
	s.Volumes, s.Artifact = nil, "gocker/blog:9"
	_, err = d.Start(bg, s)
	wantCode(t, err, "artifact_missing")
	// A downloaded image that was cleaned up is downloaded again.
	f.startError, f.pullStream = "", `{"status":"Pull complete"}`
	s.Artifact = "nginx@sha256:" + strings.Repeat("ab", 32)
	if _, err := d.Start(bg, s); err != nil {
		t.Error(err)
	}
}

func TestDockerNeverTouchesOthers(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	if _, err := d.List(bg); err != nil {
		t.Fatal(err)
	}
	foreign := []string{f.add(nil), f.add(labels{labelManaged: "true", labelPanel: "pnl_other"}), f.add(labels{labelPanel: d.state.Panel})}
	f.volumes["gocker_app_1_data"] = labels{labelManaged: "true", labelPanel: "pnl_other"}
	f.images["postgres:17"] = &image{ID: "sha256:theirs"}
	f.images["gocker/blog:1"] = ownImage("pnl_other", "app_1")
	f.forget()
	ids := append(slices.Clone(foreign), "", "../volumes/x", "ABC", strings.Repeat("f", 64)+"/../x")
	for _, id := range ids {
		if err := d.Stop(bg, id, 0); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("Stop(%q) = %v", id, err)
		}
		if _, err := d.StartExisting(bg, id); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("StartExisting(%q) = %v", id, err)
		}
		if _, err := d.Logs(bg, id, core.LogOptions{}); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("Logs(%q) = %v", id, err)
		}
		if _, err := d.Stats(bg, id); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("Stats(%q) = %v", id, err)
		}
	}
	for _, id := range foreign {
		if err := d.Remove(bg, id); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("Remove(%q) = %v", id, err)
		}
	}
	wantCode(t, d.RemoveVolume(bg, "app_1", "data"), "volume_foreign")
	wantCode(t, d.WriteVolume(bg, "app_1", "data", bytes.NewReader(makeTar(t))), "volume_foreign")
	_, err := d.ReadVolume(bg, "app_1", "data")
	wantCode(t, err, "volume_foreign")
	for _, ref := range []string{"postgres:17", "gocker/blog:1"} {
		if err := d.RemoveArtifact(bg, ref); err != nil {
			t.Error(err)
		}
	}
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			t.Errorf("sent %s", c)
		}
	}
}

func TestDockerPull(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.pullStream = `{"status":"Pulling from library/nginx","id":"1.29"}
{"status":"Downloading","id":"aa","progressDetail":{"current":1}}
{"status":"Pull complete","id":"aa"}
`
	var log bytes.Buffer
	pinned, err := d.Pull(bg, "nginx:1.29", &log)
	if err != nil || pinned != "nginx@sha256:"+strings.Repeat("ab", 32) {
		t.Fatalf("%q %v", pinned, err)
	}
	if log.String() != "1.29: Pulling from library/nginx\naa: Pull complete\n" {
		t.Errorf("log %q", log.String())
	}
	if _, err := d.Pull(bg, "redis", &log); err != nil || f.queries["POST /images/create"] != "fromImage=redis&tag=latest" {
		t.Errorf("without a version: %q %v", f.queries["POST /images/create"], err)
	}
	// We downloaded nginx, so we may delete it; also after a restart of the panel.
	if err := f.driver(d.opts.Dir).RemoveArtifact(bg, pinned); err != nil || !f.did("DELETE /images/"+pinned) {
		t.Errorf("the image was not deleted: %v", err)
	}

	for message, code := range map[string]string{
		"pull access denied for x, repository does not exist":                                                         "image_not_found",
		"manifest for x:9 not found: manifest unknown":                                                                "image_not_found",
		`{"errorDetail":{"message":"no matching manifest for linux/arm64 in the manifest list entries"},"error":"x"}`: "image_wrong_platform",
		"toomanyrequests: You have reached your unauthenticated pull rate limit":                                      "registry_limit",
		`failed to resolve reference "docker.io/library/mongo:8.0": unexpected status from HEAD request to https://registry-1.docker.io/v2/library/mongo/manifests/8.0: 429 Too Many Requests`: "registry_limit",
		`failed to resolve reference "ghcr.io/me/mine:1": unexpected status from HEAD request to https://ghcr.io/v2/me/mine/manifests/1: 403 Forbidden`:                                        "image_not_found",
		`{"errorDetail":{"message":"dial tcp: lookup registry: no such host"},"error":"x"}`:                                                                                                    "pull_failed",
	} {
		f.pullStream = message
		_, err := d.Pull(bg, "mine:1", &log)
		wantCode(t, err, code)
	}
	f.images["mine:1"] = &image{ID: "sha256:mine"}
	if ref, err := d.Pull(bg, "mine:1", &log); err != nil || ref != "mine:1" {
		t.Errorf("a local image is good enough: %q %v", ref, err)
	}
	for _, bad := range []string{"", "a b", "-x", "../x", "nginx:", "x?y=1", "http://x/y", "UPPER", "x@sha256:1", "x\ny"} {
		_, err := d.Pull(bg, bad, &log)
		wantCode(t, err, "bad_image")
	}
	for _, good := range []string{"nginx", "ghcr.io/a/b_c:1.0-x", "localhost:5000/a", "a/b@sha256:" + strings.Repeat("0", 64), "x__y:1"} {
		if !imagePattern.MatchString(good) {
			t.Errorf("%q was refused", good)
		}
	}
}

// The docker command only ends with a number; why is in the last lines it prints.
func TestLimitWatch(t *testing.T) {
	const npm = "#9 12.1 npm error 429 Too Many Requests - GET https://registry.npmjs.org/react\n"
	for said, want := range map[string]bool{
		npm + "ERROR: failed to build: failed to solve: process \"/bin/sh -c npm ci\" did not complete successfully: exit code: 1\n":                                                                                                                                 false,
		"#2 ERROR: failed to copy: 429 Too Many Requests\n------\nERROR: failed to solve: node:22: failed to resolve source metadata for docker.io/library/node:22: unexpected status from GET request to https://registry-1.docker.io/v2/: 429 Too Many Requests\n": true,
		npm + "target web: failed to solve: node:22: toomanyrequests: You have reached your unauthenticated pull rate limit":                                                                                                                                         true, // without an end
		strings.Repeat("x", 20<<10) + "\nnothing of the kind\n": false,
	} {
		var out bytes.Buffer
		w := &limitWatch{Writer: &out}
		for part := range slices.Chunk([]byte(said), 7) {
			if n, err := w.Write(part); n != len(part) || err != nil {
				t.Fatal(n, err)
			}
		}
		if out.String() != said {
			t.Error("the log is not the same any more")
		}
		if got := w.limited(errors.New("exit status 1")); got != want {
			t.Errorf("%v after %q", got, said[max(0, len(said)-200):])
		}
	}
}

func buildRequest(t *testing.T) core.BuildRequest {
	src := writeFiles(t, t.TempDir(), map[string]string{
		"web/package.json": `{"scripts":{"start":"node x"}}`, "web/node_modules/a/b.js": "x", "web/.git/config": "x", "web/.dockerignore": "*.log\n",
		"web/debug.log": "x", "web/src/a.js": "a", "web/" + dockerfileName: "FROM evil", "secret": "x",
	})
	return core.BuildRequest{App: core.App{ID: "app_1", Slug: "blog", RootDir: "web"}, DeploymentID: "dep_1", Number: 3, Dir: src,
		Env: map[string]string{"API_URL": "https://private-value", "LD_PRELOAD": "/tmp/x.so", "docker_host": "tcp://evil", "BAD NAME": "x"}}
}

func TestDockerBuildThroughAPI(t *testing.T) {
	f := newFakeEngine(t)
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	f.buildReply = `{"stream":"Step 1/2 : FROM node\n"}{"stream":" ---\u003e abc\n"}{"aux":{"ID":"sha256:1"}}{"stream":"Successfully built\n"}`
	d := f.driver("")
	var log bytes.Buffer
	ref, err := d.Build(bg, buildRequest(t), &log)
	if random, ok := strings.CutPrefix(ref, appImage+"-"); err != nil || !ok || len(random) < 16 {
		t.Fatalf("%q %v", ref, err)
	}
	if log.String() != "Detected Node.js.\nStep 1/2 : FROM node\n ---> abc\nSuccessfully built\n" {
		t.Errorf("log %q", log.String())
	}
	files := listTar(t, bytes.NewReader(f.built))
	var names []string
	for _, l := range files {
		name, body, _ := strings.Cut(l, "=")
		names = append(names, name)
		if name == dockerfileName && (!strings.Contains(body, "ARG API_URL") || strings.Contains(body, "private-value") || strings.Contains(body, "LD_PRELOAD")) {
			t.Errorf("Dockerfile\n%s", body)
		}
	}
	if !slices.Equal(names, []string{".dockerignore", dockerfileName, "package.json", "src/", "src/a.js"}) {
		t.Errorf("sent %q", names)
	}
	q, _ := http.NewRequest("GET", "/?"+f.queries["POST /build"], nil)
	if v := q.URL.Query(); v.Get("t") != ref || v.Get("dockerfile") != dockerfileName || v.Get("buildargs") != `{"API_URL":"https://private-value"}` || !strings.Contains(v.Get("labels"), `"dev.gocker.image.panel":"default"`) {
		t.Errorf("asked for %v", v)
	}

	f.buildReply = `{"stream":"npm run build\n"}{"errorDetail":{"code":1,"message":"The command returned 1"},"error":"The command returned 1"}`
	log.Reset()
	_, err = d.Build(bg, buildRequest(t), &log)
	wantCode(t, err, "build_failed")
	if !strings.HasSuffix(log.String(), "npm run build\nThe command returned 1\n") {
		t.Errorf("log %q", log.String())
	}
	f.buildReply = `{"errorDetail":{"message":"toomanyrequests: You have reached your unauthenticated pull rate limit."},"error":"x"}`
	_, err = d.Build(bg, buildRequest(t), &log)
	wantCode(t, err, "registry_limit")
	secret := buildRequest(t)
	secret.Secrets = map[string]string{"NPM_TOKEN": "very-private"}
	f.queries["POST /build"] = ""
	_, err = d.Build(bg, secret, &log)
	wantCode(t, err, "secrets_need_buildkit")
	if f.queries["POST /build"] != "" || strings.Contains(log.String(), "very-private") {
		t.Error("a secret went to the old builder")
	}
	f.buildReply = `{"error":"the --mount option requires BuildKit. Refer to https://docs.docker.com/go/buildkit/"}`
	_, err = d.Build(bg, buildRequest(t), io.Discard)
	wantCode(t, err, "needs_buildkit")

	f.srv.Close()
	_, err = d.Build(bg, buildRequest(t), io.Discard)
	wantCode(t, err, "containers_unavailable")
	if strings.Contains(err.Error(), "private-value") {
		t.Errorf("the error holds a variable: %v", err)
	}
}

func TestDockerBuildThroughCLI(t *testing.T) {
	t.Setenv("GOCKER_SECRET", "panel secret")
	f := newFakeEngine(t)
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	d := f.driver("")
	d.cli = func(ctxT) string { return os.Args[0] }
	var log bytes.Buffer
	r := buildRequest(t)
	if _, err := d.Build(bg, r, &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	for _, want := range []string{
		"args build --progress=plain --tag gocker/blog:3-", " --file " + dockerfileName + " --label dev.gocker.image.app=app_1", " --build-arg API_URL -\n",
		"env API_URL=https://private-value\n", "env DOCKER_HOST=" + d.opts.Host + "\n", "env DOCKER_BUILDKIT=1\n", "env GOCKER_SECRET=\n", "env LD_PRELOAD=\n", "file src/a.js\n",
	} {
		if !strings.Contains(log.String(), want) {
			t.Errorf("no %q in\n%s", want, log.String())
		}
	}
	if f.did("POST /build") {
		t.Error("the engine's old builder was used too")
	}
	log.Reset()
	r.Secrets, r.SecretsMark = map[string]string{"NPM_TOKEN": "very-private", "LD_PRELOAD": "/tmp/y.so"}, "00ff"
	if _, err := d.Build(bg, r, &log); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if l := log.String(); !strings.Contains(l, " --secret id=LD_PRELOAD,env=BUILD_SECRET_0 --secret id=NPM_TOKEN,env=BUILD_SECRET_1 -\n") || !strings.Contains(l, "env LD_PRELOAD=\n") || strings.Contains(l, "very-private") {
		t.Errorf("secrets of the build:\n%s", l)
	}
	r.Env["API_URL"] = "fail"
	_, err := d.Build(bg, r, &log)
	wantCode(t, err, "build_failed")
	if !strings.Contains(log.String(), "ERROR: failed to solve\n") {
		t.Error("the reason is missing in the log")
	}
}

func TestDockerUsesOwnDockerfile(t *testing.T) {
	f := newFakeEngine(t)
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	d := f.driver("")
	src := writeFiles(t, t.TempDir(), map[string]string{"go.mod": "module x", "main.go": "package main", "Dockerfile": "FROM top\nARG KEY\n", "docker/web.Dockerfile": "FROM web\n", ".dockerignore": "docker\n"})
	built := func(change func(*core.App)) string {
		t.Helper()
		r := core.BuildRequest{App: core.App{ID: "app_1", Slug: "blog"}, DeploymentID: "dep_1", Number: 3, Dir: src, Env: map[string]string{"KEY": "k", "OTHER": "o"}}
		change(&r.App)
		if _, err := d.Build(bg, r, io.Discard); err != nil {
			t.Fatal(err)
		}
		for _, l := range listTar(t, bytes.NewReader(f.built)) {
			if text, ok := strings.CutPrefix(l, dockerfileName+"="); ok {
				return strings.SplitN(text, "\n", 2)[0]
			}
		}
		return ""
	}
	if got := built(func(a *core.App) { a.BuildMethod = core.BuildAuto }); got != "FROM top" || strings.Contains(f.queries["POST /build"], "OTHER") {
		t.Errorf("%q %s", got, f.queries["POST /build"])
	}
	if got := built(func(a *core.App) { a.BuildMethod, a.Dockerfile = core.BuildDockerfile, "docker/web.Dockerfile" }); got != "FROM web" {
		t.Errorf("%q", got)
	}
	if got := built(func(a *core.App) { a.BuildCmd = "go build -o x" }); got != "# Written by Gocker for Go" {
		t.Errorf("%q", got)
	}
	_, err := d.Build(bg, core.BuildRequest{App: core.App{ID: "app_1", Slug: "blog", BuildMethod: core.BuildDockerfile, Dockerfile: "../x"}, DeploymentID: "dep_1", Number: 1, Dir: src}, io.Discard)
	wantCode(t, err, "dockerfile_missing")
}

func TestDockerLogs(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	id := f.add(panelLabels(sharedPanel, nil))
	f.logs = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, frame(1, "one\ntw")+frame(2, "err\x1b[0mor\n")+frame(1, "o\nthree"))
	}
	r, err := d.Logs(bg, id, core.LogOptions{Tail: 50})
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	r.Close()
	if string(got) != "one\nerror\ntwo\nthree\n" || err != nil {
		t.Errorf("%q %v", got, err)
	}
	if q := f.queries["GET /containers/"+id+"/logs"]; q != "stderr=1&stdout=1&tail=50" {
		t.Errorf("asked %q", q)
	}
	f.logs = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, frame(1, "2026-12-25T10:00:00.5Z one\n"))
	}
	r, err = d.Logs(bg, id, core.LogOptions{Tail: 50, Stamped: true, Since: time.Unix(5, 7), Until: time.Unix(9, 0)})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); string(got) != "2026-12-25T10:00:00.5Z one\n" || err != nil {
		t.Errorf("%q %v", got, err)
	}
	if q := f.queries["GET /containers/"+id+"/logs"]; q != "since=5.000000007&stderr=1&stdout=1&tail=50&timestamps=1&until=9.000000000" {
		t.Errorf("asked %q", q)
	}
	f.logs = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, frame(1, "whole\n")+frame(1, "cut off")[:10])
	}
	r, _ = d.Logs(bg, id, core.LogOptions{})
	if got, err := io.ReadAll(r); err == nil || !strings.HasPrefix(string(got), "whole\n") {
		t.Errorf("a broken stream gave %q %v", got, err)
	}
	f.logs = func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "not framed at all") }
	r, _ = d.Logs(bg, id, core.LogOptions{})
	if _, err := io.ReadAll(r); err == nil {
		t.Error("an unknown stream was accepted")
	}
}

func TestDockerLogsKeepRecordBoundaries(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	id := f.add(panelLabels(sharedPanel, nil))
	const stamp = "2026-12-25T10:00:00Z "
	const first, last = "boundary-", "test-value"
	prefix := strings.Repeat("x", (16<<10)-len(stamp)-len(first))
	f.logs = func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, frame(1, stamp+prefix+first)+
			frame(2, stamp+"stderr\n")+frame(1, last+"\n")+
			frame(2, stamp+strings.Repeat("y", maxLine)+"\n"+stamp+"next\n"))
	}
	r, err := d.Logs(bg, id, core.LogOptions{Stamped: true})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var lines []stampedLine
	readStamped(r, func(line stampedLine) bool { lines = append(lines, line); return true })
	want := []stampedLine{
		{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), "stderr"},
		{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), prefix + first + last},
		{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), "…"},
		{time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC), "next"},
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("stamped output did not preserve the expected records (got %d)", len(lines))
	}
}

func TestDockerLogsFollowRestarts(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	id := f.add(panelLabels(sharedPanel, nil))
	asked := make(chan string, 8)
	f.logs = func(w http.ResponseWriter, r *http.Request) {
		asked <- r.URL.RawQuery
		if r.URL.Query().Get("since") == "" {
			io.WriteString(w, frame(1, "first run\n"))
			return // the container ended
		}
		io.WriteString(w, frame(1, "second run\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}
	ctx, cancel := context.WithCancel(bg)
	defer cancel()
	r, err := d.Logs(ctx, id, core.LogOptions{Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	r.(*dockerLogs).retry = time.Millisecond
	buf := make([]byte, 100)
	if n, _ := r.Read(buf); string(buf[:n]) != "first run\n" {
		t.Errorf("%q", buf[:n])
	}
	f.mu.Lock()
	f.containers[id].started = time.Unix(1700000100, 7).UTC()
	f.mu.Unlock()
	if n, _ := r.Read(buf); string(buf[:n]) != "second run\n" {
		t.Errorf("%q", buf[:n])
	}
	if a, b := <-asked, <-asked; !strings.Contains(a, "follow=1") || !strings.Contains(b, "since=1700000100.000000007") {
		t.Errorf("asked %q then %q", a, b)
	}
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := r.Read(buf); err != io.EOF {
		t.Errorf("ended with %v", err)
	}
}

func TestDockerStats(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	id := f.add(panelLabels(sharedPanel, nil))
	f.containers[id].req.HostConfig.Memory = 1 << 28
	reading := func(second, cpu string, stats string) string {
		return `{"read":"2026-01-01T00:00:` + second + `Z","cpu_stats":{"cpu_usage":{"total_usage":` + cpu + `}},"memory_stats":{"usage":1000,"limit":99999,"stats":` + stats + `},"networks":{"eth0":{"rx_bytes":5,"tx_bytes":7},"eth1":{"rx_bytes":1,"tx_bytes":1}}}`
	}
	f.stats = []string{
		reading("00", "1000000000", `{"inactive_file":100}`), reading("02", "4000000000", `{"inactive_file":100}`), // the first call reads twice
		reading("12", "9000000000", `{"cache":900,"total_inactive_file":300}`),
		reading("13", "10", `{}`), // restarted: the counter began again
	}
	for i, want := range []core.InstanceStats{{CPUPercent: 150, MemoryBytes: 900}, {CPUPercent: 50, MemoryBytes: 700}, {CPUPercent: 0, MemoryBytes: 1000}} {
		want.MemoryLimit, want.NetRxBytes, want.NetTxBytes = 1<<28, 6, 8
		if got, err := d.Stats(bg, id); err != nil || got != want {
			t.Errorf("reading %d: %+v %v", i, got, err)
		}
	}
}

func TestDockerVolumes(t *testing.T) {
	f := newFakeEngine(t)
	f.images[helperImage] = &image{}
	d := f.driver("")
	if _, err := d.ReadVolume(bg, "app_1", "data"); err != core.ErrNotFound {
		t.Errorf("a missing volume gave %v", err)
	}
	f.archives["/volume"] = makeTar(t, entry{name: "volume/", kind: tar.TypeDir}, entry{name: "volume/db/", kind: tar.TypeDir}, entry{name: "volume/db/a", body: "1"},
		entry{name: "volume/l", kind: tar.TypeSymlink, link: "/etc/x"}, entry{name: "volume/h", kind: tar.TypeLink, link: "volume/db/a"}, entry{name: "volume/fifo", kind: tar.TypeFifo})
	f.volumes["gocker_app_1_data"] = panelLabels(sharedPanel, nil)
	r, err := d.ReadVolume(bg, "app_1", "data")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Error(err)
	}
	if got := listTar(t, bytes.NewReader(raw)); !slices.Equal(got, []string{"./", "db/", "db/a=1", "h->db/a", "l->/etc/x"}) {
		t.Errorf("got %q", got)
	}
	if h := tarHeaders(t, raw)["db/a"]; h.Uid != 70 || h.Gid != 71 {
		t.Error("the owners were lost")
	}
	if len(f.containers) != 0 {
		t.Error("the helper is still there")
	}

	if err := d.WriteVolume(bg, "app_1", "fresh", bytes.NewReader(raw)); err != nil {
		t.Fatal(err)
	}
	if !f.volumes["gocker_app_1_fresh"].ours(sharedPanel) {
		t.Error("the volume was not created with our labels")
	}
	var sent []byte
	for _, b := range f.put {
		sent = b
	}
	got := listTar(t, bytes.NewReader(sent))
	stage := strings.TrimSuffix(got[0], ".ok=") // sorts first
	if want := []string{stage + "/", stage + "/", stage + "/db/", stage + "/db/a=1", stage + "/h->" + stage + "/db/a", stage + "/l->/etc/x", stage + ".ok="}; !strings.HasPrefix(stage, ".gocker-restore-") || !sameItems(got, want) {
		t.Errorf("sent %q", got)
	}

	f.forget()
	wantCode(t, d.WriteVolume(bg, "app_1", "data", strings.NewReader("")), "bad_archive")
	if f.did("POST /containers/create") {
		t.Error("an empty file reached the volume")
	}
	for name, bad := range map[string][]byte{
		"cut off": raw[:len(raw)-1024], "leaves": makeTar(t, entry{name: "../x", body: "x"}), "hard link out": makeTar(t, entry{name: "x", kind: tar.TypeLink, link: "/etc/passwd"}),
	} {
		f.forget()
		f.put = map[string][]byte{}
		wantCode(t, d.WriteVolume(bg, "app_1", "data", bytes.NewReader(bad)), "bad_archive")
		for _, b := range f.put {
			if bytes.Contains(b, []byte(".ok")) {
				t.Errorf("%s: marked as complete", name)
			}
		}
		if !f.did("POST /containers/") || len(f.containers) != 0 {
			t.Errorf("%s: not cleaned up", name)
		}
	}
	f.waitCode = 1
	wantCode(t, d.WriteVolume(bg, "app_1", "data", bytes.NewReader(raw)), "volume_failed")
	if err := d.RemoveVolume(bg, "app_1", "data"); err != nil || f.volumes["gocker_app_1_data"] != nil {
		t.Errorf("not removed: %v", err)
	}
	if err := d.RemoveVolume(bg, "app_1", "data"); err != nil {
		t.Errorf("removing twice: %v", err)
	}
}

func sameItems(a, b []string) bool {
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

func TestUserOf(t *testing.T) {
	f := newFakeEngine(t)
	id := f.add(nil)
	f.archives["/etc/passwd"] = makeTar(t, entry{name: "passwd", body: "broken\napp:x:500:600::/:/bin/sh\n"})
	f.archives["/etc/group"] = makeTar(t, entry{name: "group", body: "web:x:700:\n"})
	e, _, err := f.driver("").connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	for user, want := range map[string][2]int{"": {0, 0}, "root": {0, 0}, "0:5": {0, 0}, "10:20": {10, 20}, "500": {500, 600}, "77": {77, 0}, "app": {500, 600}, "app:web": {500, 700}, "app:9": {500, 9}} {
		if uid, gid, err := e.userOf(bg, id, user); err != nil || uid != want[0] || gid != want[1] {
			t.Errorf("%q: %d:%d %v", user, uid, gid, err)
		}
	}
	if _, _, err := e.userOf(bg, id, "nobody"); err == nil {
		t.Error("an unknown user was accepted")
	}
}

func TestNegotiate(t *testing.T) {
	for _, c := range []struct {
		server, min, want string
		old               bool
	}{
		{server: "1.55", min: "1.40", want: newestAPI}, {server: "1.41", min: "1.24", want: "1.41"}, {server: "1.99", min: "1.60", want: "1.60"},
		{server: "", want: oldestAPI}, {server: "1.39", min: "1.12", old: true}, {server: "2.0", min: "1.44", want: newestAPI},
	} {
		got, err := negotiate(c.server, c.min)
		if got != c.want || errors.Is(err, errOldEngine) != c.old {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
}

func TestParseHost(t *testing.T) {
	for host, want := range map[string]string{
		"unix:///var/run/docker.sock": "unix /var/run/docker.sock", "tcp://127.0.0.1:2375": "tcp 127.0.0.1:2375", "http://localhost:1/": "tcp localhost:1",
		"tcp://[::1]:2": "tcp [::1]:2", "npipe:////./pipe/docker_engine": `npipe \\.\pipe\docker_engine`,
		"tcp://10.0.0.5:2375": "", "ssh://me@host": "", "tcp://example.com:1": "", "": "", "unix://": "", "tcp://127.0.0.1": "", "/var/run/docker.sock": "",
	} {
		network, addr, err := parseHost(host)
		if got := strings.TrimSpace(network + " " + addr); got != want || (err != nil) != (want == "") {
			t.Errorf("%q: %q %v", host, got, err)
		}
	}
	for goos, want := range map[string]string{"darwin": "unix:///Users/a/.orbstack/run/docker.sock", "linux": "unix:///run/user/5/podman/podman.sock", "freebsd": "unix:///var/run/podman/podman.sock", "windows": "npipe:////./pipe/podman-machine-default"} {
		home := map[string]string{"darwin": "/Users/a"}[goos]
		if hosts := usualHosts(goos, home, map[string]string{"linux": "/run/user/5"}[goos]); !slices.Contains(hosts, want) {
			t.Errorf("%s looks at %q", goos, hosts)
		}
	}
}

func TestDockerStatus(t *testing.T) {
	f := newFakeEngine(t)
	f.component = "Podman Engine"
	d := f.driver("")
	if s := d.Status(bg); !s.Available || s.Engine != "Podman" || s.Version != "29.1" || !s.Problem.IsZero() {
		t.Errorf("%+v", s)
	}
	f.srv.Close()
	if s := d.Status(bg); s.Available || s.Problem.TR == "" || s.Fix.EN == "" || s.HelpURL == "" {
		t.Errorf("%+v", s)
	}
	_, err := d.List(bg)
	wantCode(t, err, "containers_unavailable")

	// The engine comes back at the same address: no restart of the panel is needed.
	l, err := net.Listen("tcp", strings.TrimPrefix(d.opts.Host, "tcp://"))
	if err != nil {
		t.Skip("the port was taken meanwhile")
	}
	back := httptest.NewUnstartedServer(f)
	back.Listener.Close()
	back.Listener = l
	back.Start()
	defer back.Close()
	d.failedAt = time.Time{}
	if s := d.Status(bg); !s.Available {
		t.Errorf("%+v", s)
	}
	f.os = "windows"
	if s := f.driverAt(back.URL).Status(bg); s.Available || !strings.Contains(s.Problem.EN, "Windows containers") {
		t.Errorf("%+v", s)
	}
}

func (f *fakeEngine) driverAt(url string) *Docker {
	return NewDocker(DockerOptions{Host: "tcp://" + strings.TrimPrefix(url, "http://")})
}

func TestDockerOverUnixSocket(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("Docker uses named pipes there")
	}
	dir, err := os.MkdirTemp("", "gk") // t.TempDir is too long for a socket's address
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeEngine(t)
	s := httptest.NewUnstartedServer(f)
	s.Listener.Close()
	s.Listener = l
	s.Start()
	defer s.Close()
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(dir, "d.sock"))
	if st := NewDocker(DockerOptions{}).Status(bg); !st.Available || st.Engine != "Docker" {
		t.Errorf("%+v", st)
	}
}

func TestExplainEverySituation(t *testing.T) {
	seen := map[string]bool{}
	for _, goos := range []string{"linux", "darwin", "windows", "freebsd"} {
		for _, err := range []error{fs.ErrNotExist, syscall.ECONNREFUSED, fs.ErrPermission, errRemoteEngine, errOldEngine, errWindowsContainers} {
			for _, installed := range []bool{true, false} {
				h := explain(err, goos, installed)
				if h.problem.EN == "" || h.problem.TR == "" || h.fix.EN == "" || h.fix.TR == "" || !strings.HasPrefix(h.url, "https://") {
					t.Errorf("%s, %v: %+v", goos, err, h)
				}
				seen[h.problem.EN] = true
			}
		}
	}
	if len(seen) < 8 {
		t.Errorf("only %d different explanations", len(seen))
	}
}

func TestPanelNameIsKept(t *testing.T) {
	f := newFakeEngine(t)
	dir := t.TempDir()
	if _, err := f.driver(dir).List(bg); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, "docker.json")
	raw, err := os.ReadFile(name)
	var st panelState
	if err != nil || json.Unmarshal(raw, &st) != nil || !strings.HasPrefix(st.Panel, "pnl_") {
		t.Fatalf("%s %v", raw, err)
	}
	if err := os.WriteFile(name, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := f.driver(dir)
	_, err = d.List(bg)
	wantCode(t, err, "docker_state_damaged")
	if s := d.Status(bg); s.Available || s.Problem.TR == "" {
		t.Errorf("%+v", s)
	}
	if raw, _ := os.ReadFile(name); string(raw) != "{" {
		t.Error("a damaged file was replaced, which would orphan every app")
	}

	// With the name in the database, a damaged file is no reason to stand still.
	d = f.driver(dir)
	d.opts.Store = oneSetting{settingPanel: st.Panel}
	if name, err := d.PanelName(); err != nil || name != st.Panel {
		t.Fatalf("%q %v", name, err)
	}
	if name, err := f.driver(dir).PanelName(); err != nil || name != st.Panel {
		t.Errorf("the file was not repaired: %q %v", name, err)
	}
	kept := oneSetting{}
	d = f.driver(dir)
	d.opts.Store = kept
	if _, err := d.PanelName(); err != nil || kept[settingPanel] != st.Panel {
		t.Errorf("no second copy: %q %v", kept, err)
	}

	// The file of another machine only repeats the name.
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d = f.driver(dir)
	d.opts.Panel = func() (string, error) { return "pnl_main", nil }
	if name, err := d.PanelName(); err != nil || name != "pnl_main" {
		t.Errorf("%q %v", name, err)
	}
}

func TestBuildArgNames(t *testing.T) {
	env := map[string]string{"A": "", "_b2": "", "PATH": "", "Path": "", "ld_preload": "", "DOCKER_CONFIG": "", "GODEBUG": "", "a-b": "", "a.b": "", "1a": "", "x\ny": "", "NEXT_PUBLIC_API": ""}
	if got := buildArgNames(env); !slices.Equal(got, []string{"A", "NEXT_PUBLIC_API", "_b2"}) {
		t.Errorf("%q", got)
	}
}

// A copy of a large volume may take many hours. Its helper stays, one that a dead panel left behind goes.
func TestOldHelpersAreRemoved(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	busy, left := f.add(panelLabels(sharedPanel, labels{labelHelper: "volume"})), f.add(panelLabels(sharedPanel, labels{labelHelper: "volume"}))
	d.helpers[busy] = true
	if got, err := d.List(bg); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if f.containers[busy] == nil || f.containers[left] != nil {
		t.Errorf("in use: %v, left behind: %v", f.containers[busy] != nil, f.containers[left] != nil)
	}
}

// Code that nobody has looked at yet starts in a network of its own. The front of a server has to be in there too.
func TestDockerApart(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	panel := panelOf(t, d)
	f.images[appImage] = ownImage(panel, "app_1")
	s, name := dockerSpec(), "gocker-"+panel+"-apart"
	s.Volumes, s.Apart = nil, true
	in, err := d.Start(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	r := f.containers[in.ID].req
	if e := r.NetworkingConfig.EndpointsConfig; r.HostConfig.NetworkMode != name || len(e) != 1 || !slices.Equal(e[name].Aliases, []string{"blog"}) || f.networks["gocker-"+panel] {
		t.Errorf("%q %+v %v", r.HostConfig.NetworkMode, e, f.networks)
	}
	if slices.Contains(f.calls, "POST /networks/"+name+"/connect") {
		t.Error("something else was let in")
	}
	f.mu.Lock()
	f.addLocked(createRequest{Labels: panelLabels(panel, labels{labelFront: "true"})}, frontName(panel))
	f.mu.Unlock()
	s.DeploymentID = "dep_2"
	if _, err := d.Start(bg, s); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.calls, "POST /networks/"+name+"/connect") {
		t.Errorf("visitors cannot get there: %v", f.calls)
	}
}

func TestDockerKeepsApart(t *testing.T) {
	start := func(f *fakeEngine) (*Docker, error) {
		d := f.driver(t.TempDir())
		f.images[appImage] = ownImage(panelOf(t, d), "app_1")
		s := dockerSpec()
		s.Volumes, s.Apart = nil, true
		_, err := d.Start(bg, s)
		return d, err
	}
	f := newFakeEngine(t)
	d, err := start(f)
	if err != nil || f.isolate != "" {
		t.Errorf("Docker got the option %q, %v", f.isolate, err)
	}
	if apart, err := d.KeepsApart(bg); err != nil || apart != ownKernel(goruntime.GOOS) {
		t.Errorf("%v %v", apart, err)
	}
	d.opts.Dial = func(context.Context) (net.Conn, error) { return nil, errors.New("not asked again") }
	if apart, err := d.KeepsApart(bg); err != nil || !apart {
		t.Errorf("on a server: %v %v", apart, err)
	}

	f = newFakeEngine(t)
	f.platform = "Docker Desktop 4.87.0 (1)"
	d, err = start(f)
	if err != nil {
		t.Fatal(err)
	}
	d.opts.Dial = func(context.Context) (net.Conn, error) { return nil, errors.New("not asked again") } // on Linux too
	if apart, err := d.KeepsApart(bg); err != nil || apart {
		t.Errorf("Docker Desktop: %v %v", apart, err)
	}
	off := NewDocker(DockerOptions{Host: "unix://" + filepath.Join(t.TempDir(), "none.sock"), Dir: t.TempDir()})
	if apart, err := off.KeepsApart(bg); apart || (err != nil) != ownKernel(goruntime.GOOS) {
		t.Errorf("while the engine is off: %v %v", apart, err)
	}

	f = newFakeEngine(t)
	f.component = "Podman Engine"
	if d, err = start(f); err != nil || f.isolate != "strict" {
		t.Errorf("Podman got the option %q, %v", f.isolate, err)
	}
	if apart, err := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir()}).KeepsApart(bg); err != nil || apart {
		t.Errorf("compose with Podman: %v %v", apart, err)
	}
	f = newFakeEngine(t)
	f.component, f.noStrict = "Podman Engine", true
	_, err = start(f)
	wantCode(t, err, "podman_too_old")
	if len(f.containers) != 0 {
		t.Error("it was started without protection")
	}
}
