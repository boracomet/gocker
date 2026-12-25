package runtime

import (
	"bytes"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// warnings collects what is logged for the operator during a test.
func warnings(t *testing.T) *bytes.Buffer {
	var b bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &b
}

// The images of other apps are on the same engine. Their names must not work as an image to deploy.
func TestReservedImageNames(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images[appImage], f.pullStream = ownImage(sharedPanel, "app_2"), "unreachable"
	for _, ref := range []string{appImage, "docker.io/" + appImage, "index.docker.io/" + appImage, "Docker.io/" + appImage, "localhost/" + appImage, "sha256:" + strings.Repeat("a", 64), "sha256:abc"} {
		_, err := d.Pull(bg, ref, io.Discard)
		wantCode(t, err, "image_reserved")
	}
	if len(f.calls) != 0 {
		t.Errorf("asked the engine: %q", f.calls)
	}
	// Neither may a deployment carry them, nor an image that another panel built.
	s := dockerSpec()
	_, err := d.Start(bg, s)
	wantCode(t, err, "artifact_missing")
	f.images[appImage] = ownImage("pnl_other", "app_1")
	_, err = d.Start(bg, s)
	wantCode(t, err, "artifact_missing")
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	if _, err = d.Start(bg, s); err != nil {
		t.Error(err)
	}
	// One that was tried in another app may, when the deployment says so.
	f.images[appImage], s.MadeFor = ownImage(sharedPanel, "app_2"), "app_2"
	if _, err = d.Start(bg, s); err != nil {
		t.Error(err)
	}
	s.MadeFor = "app_3"
	_, err = d.Start(bg, s)
	wantCode(t, err, "artifact_missing")
}

// Somebody runs an app's image by hand. The engine copies the image's labels to that container.
func TestContainersFromOurImagesAreNotOurs(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images[appImage], f.buildReply = ownImage(sharedPanel, "app_1"), `{"stream":"ok\n"}`
	if _, err := d.Build(bg, buildRequest(t), io.Discard); err != nil {
		t.Fatal(err)
	}
	if q := f.queries["POST /build"]; !strings.Contains(q, labelImagePanel) || strings.Contains(q, labelManaged) || strings.Contains(q, labelPanel+"%22") {
		t.Errorf("the image looks like an instance: %s", q)
	}
	f.add(f.images[appImage].Config.Labels)
	if all, err := d.List(bg); err != nil || len(all) != 0 {
		t.Errorf("took a stranger for an instance: %+v %v", all, err)
	}
}

func TestPullPinsFullNames(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.pullStream, f.digestName = `{"status":"Pull complete"}`, "nginx"
	want := "nginx@sha256:" + f.pullSum
	for _, name := range []string{"nginx:1", "library/nginx:1", "docker.io/library/nginx:1", "docker.io/nginx:1", "index.docker.io/library/nginx:1"} {
		if ref, err := d.Pull(bg, name, io.Discard); err != nil || ref != want {
			t.Errorf("%s: %q %v", name, ref, err)
		}
	}
	f.digestName = "docker.io/library/nginx" // as Podman lists it
	if ref, err := d.Pull(bg, "nginx:1", io.Discard); err != nil || ref != "docker.io/library/"+want {
		t.Errorf("%q %v", ref, err)
	}
	said := warnings(t)
	f.digestName = "elsewhere/x"
	if ref, err := d.Pull(bg, "nginx:1", io.Discard); err != nil || ref != "nginx:1" || !strings.Contains(said.String(), "no digest") {
		t.Errorf("%q %v, logged %q", ref, err, said)
	}
}

func TestDownloadedImagesGoCompletely(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	f.pullStream = `{"status":"Pull complete"}`
	pull := func(ref, id, sum string) string {
		t.Helper()
		f.pullID, f.pullSum = "sha256:"+id, strings.Repeat(sum, 32)
		pinned, err := d.Pull(bg, ref, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		return pinned
	}
	old := pull("nginx:1", "a", "aa")
	fresh := pull("nginx:1", "b", "bb") // the tag has moved
	if err := d.RemoveArtifact(bg, old); err != nil || f.images[old] != nil || f.images["nginx:1"] == nil {
		t.Errorf("%v: the old version must go, and the tag stays with the new one", err)
	}
	f.inUse = "nginx:1"
	wantCode(t, d.RemoveArtifact(bg, fresh), "artifact_in_use")
	f.inUse = ""
	// Also after a restart of the panel.
	if err := f.driver(d.opts.Dir).RemoveArtifact(bg, fresh); err != nil {
		t.Error(err)
	}
	for ref := range f.images {
		t.Errorf("%s is still there", ref)
	}

	// A tag the person had before is theirs, even when our download moved it.
	d = f.driver(t.TempDir())
	f.images["redis:8"] = &image{ID: "sha256:theirs"}
	mine := pull("redis:8", "c", "cc")
	if err := d.RemoveArtifact(bg, mine); err != nil || f.images["redis:8"] == nil {
		t.Errorf("their tag is gone: %v", err)
	}
}

func TestUnheldLimitsAreReported(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images[appImage] = ownImage(sharedPanel, "app_1")
	f.warnings = []string{"Your kernel does not support memory limit capabilities. Limitation discarded."}
	said := warnings(t)
	if _, err := d.Start(bg, dockerSpec()); err != nil || !strings.Contains(said.String(), "Limitation discarded") {
		t.Errorf("%v, logged %q", err, said)
	}
	if ok, err := d.LimitsMemory(bg); err != nil || !ok {
		t.Errorf("%v %v", ok, err)
	}
}

func TestPlainName(t *testing.T) {
	for name, want := range map[string]string{"nginx": "nginx", "docker.io/library/nginx": "nginx", "docker.io/a/b": "a/b", "ghcr.io/library/x": "ghcr.io/library/x", "docker.io/": "docker.io/"} {
		if got := plainName(name); got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
	if reservedName("registry.example.com/gocker/x") || reservedName("gockerx/y") {
		t.Error("an image of somebody else was refused")
	}
}

func TestImagesOfAnApp(t *testing.T) {
	for ref, want := range map[string]string{
		"nginx:1.27@sha256:" + strings.Repeat("a", 64):  "nginx:1.27",
		"ghcr.io/a/b@sha256:" + strings.Repeat("a", 64): "ghcr.io/a/b",
		"postgres":                          "postgres",
		"gocker/shop:3-abcdef":              "",
		"localhost/gocker/shop-web:3-abcd":  "",
		"sha256:" + strings.Repeat("a", 64): "",
	} {
		if got := writtenName(ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
	for _, c := range []struct {
		name string
		tags []string
		want string
	}{
		{"postgres", []string{"postgres@sha256:" + strings.Repeat("a", 64), "postgres:latest", "other/postgres:9", "postgres:18"}, "postgres:18"},
		{"postgres", []string{"docker.io/library/postgres:17", "postgres:latest"}, "postgres:17"}, // the way Podman writes it
		{"registry.example.com:5000/a", []string{"registry.example.com:5000/a:2"}, "registry.example.com:5000/a:2"},
		{"postgres", nil, "postgres"}, // the tag belongs to a newer image now
		{"postgres:16", []string{"postgres:16-alpine"}, "postgres:16"},
	} {
		if got := withTag(c.name, c.tags); got != c.want {
			t.Errorf("%s with %v: %q", c.name, c.tags, got)
		}
	}
	part := func(id, service, image string, running bool) composePart {
		var x composePart
		x.ID, x.Config.Image, x.State.Running = id, image, running
		x.Config.Labels = labels{labelService: service}
		return x
	}
	got := imagesOf([]composePart{part("1", "job", "busybox:1", false), part("2", "web", "gocker/shop-web:1-a", true), part("3", "worker", "gocker/shop-web:1-a", true), part("4", "old", "redis:7", false), part("5", "cache", "redis:7", true)})
	want := []core.Image{{Container: "2", Service: "web"}, {Container: "5", Name: "redis:7", Service: "cache"}, {Container: "1", Name: "busybox:1", Service: "job"}}
	if !slices.Equal(got, want) {
		t.Errorf("%+v", got)
	}
}
