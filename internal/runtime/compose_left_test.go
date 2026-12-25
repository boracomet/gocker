package runtime

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func leftIn(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A disk that is full while the code is packed must not get fuller with every attempt.
func TestComposePackingThatFailsLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	c := NewCompose(ComposeOptions{Docker: newFakeEngine(t).driver(""), Dir: dir})
	ctx, cancel := context.WithCancel(bg)
	cancel()
	src := writeFiles(t, t.TempDir(), map[string]string{"compose.yaml": "services: {}"})
	r := core.BuildRequest{App: core.App{ID: "app_1", Slug: "blog", Driver: core.DriverCompose}, DeploymentID: "dep_1", Number: 1, Dir: src}
	if _, err := c.Build(ctx, r, io.Discard); err == nil {
		t.Fatal("no error")
	}
	if left := leftIn(t, dir); len(left) > 0 {
		t.Errorf("left behind: %q", left)
	}
}

func TestComposeDiscard(t *testing.T) {
	f := newFakeEngine(t)
	dir := t.TempDir()
	c := NewCompose(ComposeOptions{Docker: f.driver(""), Dir: dir})
	mine, base := imagePrefix+"blog-web:1-abc", "nginx@sha256:12"
	f.images[mine], f.images[base] = ownImage(sharedPanel, "app_1"), &image{ID: "sha256:other"}
	v := packed{Images: map[string]string{"web": mine, "job": imagePrefix + "blog-job:1-abc", "db": base}, Built: []string{"web", "job"}}
	if err := writeJSON(filepath.Join(dir, "app_1", "dep_1.json"), v); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, dir, map[string]string{"app_1/dep_1.tar.gz": "x", "app_1/dep_2.tar.gz": "half"})
	if all := c.Versions(); !slices.Equal(all, []string{"compose/app_1/dep_1", "compose/app_1/dep_2"}) {
		t.Fatalf("%q", all)
	}

	for _, a := range c.Versions() {
		if err := c.Discard(bg, a); err != nil {
			t.Fatal(err)
		}
	}
	if left := leftIn(t, dir); len(left) > 0 {
		t.Errorf("left behind: %q", left)
	}
	if f.images[mine] != nil || f.images[base] == nil {
		t.Errorf("images: %v", f.images)
	}

	// While the engine is away, the list of the images stays for the next start.
	if err := writeJSON(filepath.Join(dir, "app_1", "dep_3.json"), v); err != nil {
		t.Fatal(err)
	}
	c = NewCompose(ComposeOptions{Docker: NewDocker(DockerOptions{Host: "tcp://127.0.0.1:1"}), Dir: dir})
	if err := c.Discard(bg, "compose/app_1/dep_3"); err == nil {
		t.Error("an engine that is away is no success")
	}
	if _, err := os.Stat(filepath.Join(dir, "app_1", "dep_3.json")); err != nil {
		t.Error(err)
	}
}
