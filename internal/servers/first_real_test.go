package servers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/rent"
	"github.com/boracomet/gocker/internal/runtime"
)

// TestRealFirstStart starts a machine the way a company that rents them out does: systemd, SSH and cloud-init, which
// finds our key and our script. It runs in CI only, and wants the name of such an image:
//
//	GOCKER_FIRST_TEST=rented go test -run TestRealFirstStart ./internal/servers/
func TestRealFirstStart(t *testing.T) {
	image := os.Getenv("GOCKER_FIRST_TEST")
	if image == "" {
		t.Skip("set GOCKER_FIRST_TEST to an image with systemd, SSH and cloud-init")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v %s", args[0], err, out)
		}
		return strings.TrimSpace(string(out))
	}
	w := newWorld(t)
	local := runtime.NewDocker(runtime.DockerOptions{Dir: w.dir})
	w.s.o.Drivers, w.s.o.Local = core.NewDrivers(map[string]core.Driver{core.DriverDocker: local}), local
	var m rent.Machines = w.s

	secret := core.NewSecret(32)
	script, err := m.FirstStart(secret)
	must(t, err)
	key, err := m.Key()
	must(t, err)
	seed := t.TempDir()
	for name, text := range map[string]string{
		"user-data": script,
		"meta-data": "instance-id: " + core.NewID("i") + "\nlocal-hostname: shop-1\npublic-keys:\n  - " + strings.TrimSpace(key) + "\n",
	} {
		must(t, os.WriteFile(filepath.Join(seed, name), []byte(text), 0o644))
	}
	must(t, os.Chmod(seed, 0o755))
	id := docker("run", "-d", "--privileged", "--cgroupns=private", "--tmpfs", "/run", "--tmpfs", "/run/lock", "-v", "/var/lib/docker", "-v", "/var/lib/containerd",
		"-v", seed+":/var/lib/cloud/seed/nocloud:ro", image)
	t.Cleanup(func() {
		if t.Failed() {
			for _, x := range []string{"cloud-init status --long", "cat /var/log/cloud-init-output.log", "journalctl --no-pager -n 80", "ls -la /root /root/.ssh; sshd -T | grep -i 'permitroot\\|passwordauth'"} {
				out, _ := exec.Command("docker", "exec", id, "sh", "-c", x).CombinedOutput()
				t.Logf("== %s\n%s", x, out)
			}
		}
		_ = exec.Command("docker", "rm", "-fv", id).Run()
	})
	host := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	hostKey, err := m.Meet(ctx, host, 22, secret)
	must(t, err)
	if really := docker("exec", id, "cat", "/etc/ssh/ssh_host_ed25519_key.pub"); !strings.HasPrefix(really, strings.TrimSpace(hostKey)) {
		t.Fatalf("met %s, but the server has %s", hostKey, really)
	}
	for want, line := range map[string]string{"permitrootlogin without-password": "permitrootlogin", "passwordauthentication no": "passwordauthentication"} {
		if got := docker("exec", id, "sh", "-c", "mkdir -p /run/sshd; sshd -T | grep -i '^"+line+" '"); got != want && got != "permitrootlogin prohibit-password" {
			t.Errorf("%s, want %s", got, want)
		}
	}

	run, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { w.s.Run(run); close(done) }()
	t.Cleanup(func() { stop(); <-done })
	j := rent.Joining{ID: core.NewID("srv"), Name: "Shop 1", Host: host, Port: 22, HostKey: hostKey, Direct: true}
	must(t, m.Join(t.Context(), j))
	must(t, m.Join(t.Context(), j)) // as after a restart in between
	if !m.Has(j.ID) {
		t.Fatal("it is not in the list")
	}
	ctx, cancel = context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	if err := m.Prepare(ctx, j.ID); err != nil {
		v := w.s.get(j.ID)
		t.Fatalf("%v\n%+v", err, v.view(0).Job)
	}
	v := w.s.get(j.ID)
	w.s.check(t.Context(), v)
	if got := v.view(0); got.State != "ready" || got.Engine == "" {
		t.Fatalf("%+v", got)
	}
	must(t, m.Leave(t.Context(), j.ID))
	if m.Has(j.ID) {
		t.Error("it is still in the list")
	}
}
