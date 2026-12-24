package scan

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/runtime"
)

// TestRealImages reads the packages out of real containers, one for each way in which systems keep their list.
func TestRealImages(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	d := runtime.NewDocker(runtime.DockerOptions{Dir: t.TempDir()})
	network := "" // the one this panel makes for its apps
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "network", "rm", network).CombinedOutput(); network != "" && err != nil {
			t.Errorf("%v: %s", err, out)
		}
	})
	for image, want := range map[string]struct {
		system, eco string
		packages    []string
		least       int
	}{
		"debian:12":                       {"Debian GNU/Linux 12", "Debian:12", []string{"glibc", "util-linux", "gocker-test"}, 60},
		"ubuntu:24.04":                    {"Ubuntu 24.04", "Ubuntu:24.04", []string{"glibc", "dpkg"}, 60},
		"alpine:latest":                   {"Alpine Linux v3.", "Alpine:v3.", []string{"musl", "openssl", "busybox"}, 10},
		"rockylinux/rockylinux:9-minimal": {"Rocky Linux 9", "Rocky Linux:9", []string{"glibc", "openssl"}, 60},
		"almalinux:9-minimal":             {"AlmaLinux 9", "AlmaLinux:9", []string{"glibc", "openssl-libs"}, 60},
		"busybox:1.37":                    {"", "", nil, 0},
	} {
		t.Run(strings.NewReplacer("/", "-", ":", "-").Replace(image), func(t *testing.T) {
			var ref string
			if pinned, err := exec.Command("docker", "image", "inspect", "-f", "{{index .RepoDigests 0}}", image).Output(); err == nil {
				ref = strings.TrimSpace(string(pinned)) // as Pull writes it, without asking the registry again
			} else if ref, err = d.Pull(ctx, image, io.Discard); err != nil {
				t.Fatal(err)
			}
			id := core.NewID("app")
			in, err := d.Start(ctx, core.InstanceSpec{
				App: core.App{ID: id, Slug: "gocker-scan-" + strings.ToLower(id[4:12]), MemoryMB: 64, CPUMilli: 500,
					// Very small images have a file for each package in this folder, instead of one list.
					RunCmd: `mkdir -p /var/lib/dpkg/status.d; printf 'Package: gocker-test\nVersion: 1.2-3\n' > /var/lib/dpkg/status.d/one; sleep 300`},
				DeploymentID: "dep_1", Artifact: ref,
			})
			if err != nil {
				t.Fatal(err)
			}
			net, err := exec.Command("docker", "inspect", "-f", "{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{end}}", in.ID).Output()
			if err != nil {
				t.Error(err)
			}
			network = strings.TrimSpace(string(net))
			t.Cleanup(func() { _ = errors.Join(d.Remove(context.Background(), in.ID), d.RemoveData(context.Background(), id)) })
			list, err := d.Images(ctx, in.ID)
			if err != nil || len(list) != 1 || list[0].Name != image {
				t.Fatalf("images %+v, %v", list, err)
			}
			if image != "busybox:1.37" { // the list has to be there before it is read
				for range 50 {
					if f, body, err := d.ReadFile(ctx, in.ID, "/var/lib/dpkg/status.d/one"); err == nil {
						body.Close()
						if f.Size > 0 {
							break
						}
					}
					time.Sleep(100 * time.Millisecond)
				}
			}
			im := Image{Name: image, File: image}
			pkgs, err := readImage(ctx, func(ctx context.Context, name string) (core.File, io.ReadCloser, error) {
				return d.ReadFile(ctx, list[0].Container, name)
			}, t.TempDir()+"/rpm", &im)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(im.System, want.system) || im.Packages < want.least || im.Over {
				t.Errorf("image %+v", im)
			}
			for _, name := range want.packages {
				i := slices.IndexFunc(pkgs, func(p pkg) bool { return p.Name == name })
				if i < 0 {
					t.Errorf("%s is missing among %d packages", name, len(pkgs))
				} else if !strings.HasPrefix(pkgs[i].Eco, want.eco) || pkgs[i].Version == "" {
					t.Errorf("%+v", pkgs[i])
				}
			}
			t.Logf("%s: %d packages. %s", im.System, im.Packages, im.Note.EN)
			if t.Failed() {
				out, _ := exec.Command("docker", "exec", list[0].Container, "ls", "-la", "/var/lib/rpm/", "/usr/lib/sysimage/rpm/", "/var/lib/dpkg/", "/lib/apk/db/").CombinedOutput()
				t.Logf("%s", out)
			}
		})
	}
}

// TestRealAnswers asks the real osv.dev about packages whose holes were repaired long ago. It shows that we use the
// names of systems that the service uses, because a wrong one is answered like a package without holes.
func TestRealAnswers(t *testing.T) {
	if os.Getenv("GOCKER_NET_TEST") != "1" {
		t.Skip("set GOCKER_NET_TEST=1 to ask osv.dev")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var pkgs []pkg
	var images []Image
	for _, c := range []struct{ id, version, name, had string }{
		{"debian", "12", "xz-utils", "5.4.1-0.2"},
		{"ubuntu", "24.04", "xz-utils", "5.6.1+really5.4.5-1"},
		{"alpine", "3.20.0", "xz", "5.6.1-r3"},
		{"rocky", "9.0", "xz", "5.2.5-7.el9"},
		{"almalinux", "9.0", "xz-libs", "5.2.5-7.el9"},
		{"rhel", "9.0", "xz-libs", "5.2.5-7.el9"},
		{"wolfi", "20230201", "openssl", "3.5.0-r0"},
		{"chainguard", "20230201", "openssl", "3.5.0-r0"},
	} {
		s := system{id: c.id, version: c.version}
		images = append(images, Image{File: c.id})
		for _, eco := range s.ecosystems() {
			pkgs = append(pkgs, pkg{Eco: eco, Name: c.name, Version: c.had, File: c.id})
		}
	}
	a, err := newOSV(osvAddress).lookup(ctx, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	if a.missed > 0 {
		t.Skipf("osv.dev did not answer about %d packages", a.missed)
	}
	found := a.imageFindings(images, pkgs, readyMade)
	for _, im := range images {
		n, first := 0, Finding{}
		for _, f := range found {
			if f.File == im.File {
				if n++; n == 1 {
					first = f
				}
			}
		}
		if n == 0 {
			t.Errorf("%s: nothing found", im.File)
		}
		t.Logf("%s: %d with a fix, e.g. %s in %s; without one: %+v", im.File, n, first.Advisory, first.FixedIn, im.Unfixed)
	}
}
