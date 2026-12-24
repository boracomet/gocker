package runtime

import (
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func dockerCommand(t *testing.T) func(args ...string) string {
	return func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
}

// TestRealNeighbor takes an app over that somebody started by hand, and gives it back.
func TestRealNeighbor(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the real engine of this machine")
	}
	run := dockerCommand(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	name, id := "old-"+core.NewSecret(6), core.NewID("app")
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	e, panel, err := d.connect(bg)
	must(err)
	ref := ""
	t.Cleanup(func() {
		all, _ := d.List(bg)
		for _, in := range all {
			_ = d.Remove(bg, in.ID)
		}
		_ = d.RemoveArtifact(bg, ref)
		_ = exec.Command("docker", "rm", "-f", "-v", name).Run()
		_ = exec.Command("docker", "volume", "rm", "-f", name).Run()
		_ = exec.Command("docker", "rmi", "-f", name).Run()
		_ = d.RemoveVolume(bg, id, "data")
		_ = d.RemoveData(bg, id)
		_ = e.call(bg, "DELETE", "/networks/"+networkFor(panel), nil, nil, nil)
	})
	run("build", "-q", "-t", name, writeFiles(t, t.TempDir(), map[string]string{
		"Dockerfile": "FROM busybox:1.37\nENV GIVEN=1\nVOLUME /cache\nWORKDIR /srv\nENTRYPOINT [\"sh\", \"-c\"]\nCMD [\"exit 1\"]\n"}))
	run("run", "--rm", "-v", name+":/data", "busybox:1.37", "sh", "-c",
		"cd /data; mkdir deep; echo one > a; ln a twin; ln -s deep link; echo two > deep/b; chown -R 70:71 .; chmod 2750 deep; chmod 4750 a; touch -t 202001010000 a deep")
	command := "trap 'exit 0' TERM; echo up > state; while :; do sleep 1; done"
	run("run", "-d", "--name", name, "--restart", "always", "--user", "70:71", "-w", "/data", "-e", "OWN=1", "-v", name+":/data", name, command)

	all, err := d.Neighbors(bg)
	must(err)
	at := slices.IndexFunc(all, func(n core.Neighbor) bool { return n.Name == name })
	if at < 0 {
		t.Fatalf("not found in %+v", all)
	}
	n := all[at]
	if !n.Running || n.Restart != "always" || n.Image != name || !maps.Equal(n.OwnEnv, map[string]string{"OWN": "1"}) || !slices.Equal(n.Command, []string{command}) || len(n.Mounts) != 2 {
		t.Fatalf("%+v", n)
	}
	if got, err := d.AskNeighbor(bg, n.ID, strings.NewReader("hello"), "cat"); err != nil || got != "hello" {
		t.Errorf("%q %v", got, err)
	}
	ref, err = d.Adopt(bg, core.App{ID: id, Slug: name, Source: core.SourceGit}, n.ID, "dep_1")
	must(err)
	if left := run("ps", "-aq", "--filter", "name=gocker-adopt-"+panel); left != "" {
		t.Errorf("still there: %s", left)
	}
	state := func() string {
		return run("inspect", "-f", "{{.State.Running}} {{.HostConfig.RestartPolicy.Name}}", name)
	}
	must(d.RestNeighbor(bg, n.ID))
	if got := state(); got != "false no" {
		t.Errorf("at rest: %s", got)
	}
	if raw, err := d.ReadNeighborFile(bg, n.ID, "/data/link/b"); err != nil || string(raw) != "two\n" {
		t.Errorf("%q %v", raw, err)
	}
	data := n.Mounts[slices.IndexFunc(n.Mounts, func(m core.NeighborMount) bool { return m.Path == "/data" })]
	if size, err := d.SizeOfNeighbor(bg, data); err != nil || size <= 0 || size > 1<<20 {
		t.Errorf("%d bytes, %v", size, err)
	}
	for range 2 {
		must(d.CopyFromNeighbor(bg, data, id, "data", ""))
	}
	looks := func(volume string) string {
		return run("run", "--rm", "-v", volume+":/v:ro", "-w", "/v", "busybox:1.37", "sh", "-c", // BusyBox gives a link the time at which it was made anew. Nobody reads that one.
			"find . ! -type l -exec stat -c '%n %F %u:%g %a %Y %h' {} + | sort; stat -c '%N %u:%g' link; cat a deep/b state")
	}
	if a, b := looks(name), looks(volumeName(id, "data")); a != b {
		t.Errorf("the copy differs:\n%s\n\n%s", a, b)
	}

	// The command in the settings must not count: the image knows it.
	in, err := d.Start(bg, core.InstanceSpec{App: core.App{ID: id, Slug: name, RunCmd: "exit 3"}, DeploymentID: "dep_1", Artifact: ref, Volumes: []core.Volume{{Name: "data", Path: "/data"}}})
	must(err)
	if got := run("inspect", "-f", "{{.State.Running}} {{.Config.User}} {{.Config.WorkingDir}} {{json .Config.Entrypoint}} {{.Config.Env}}", in.ID); !strings.HasPrefix(got, `true 70:71 /data ["sh","-c"] `) || !strings.Contains(got, "GIVEN=1") || strings.Contains(got, "OWN=1") {
		t.Errorf("ours: %s", got)
	}
	must(d.Remove(bg, in.ID))
	must(d.WakeNeighbor(bg, n.ID, n.Restart, true))
	must(d.WakeNeighbor(bg, n.ID, n.Restart, true))
	if got := state(); got != "true always" {
		t.Errorf("awake: %s", got)
	}
	must(d.RemoveArtifact(bg, ref))
	if got := state(); got != "true always" {
		t.Errorf("without our image: %s", got)
	}
}

// TestRealSwarmNeighbor turns Swarm on, so it only runs on a machine that is thrown away afterwards.
func TestRealSwarmNeighbor(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" || os.Getenv("CI") != "true" {
		t.Skip("this changes the engine; it runs in CI with GOCKER_DOCKER_TEST=1")
	}
	run := dockerCommand(t)
	if run("info", "-f", "{{.Swarm.LocalNodeState}}") != "inactive" {
		t.Skip("Swarm is in use here")
	}
	d := NewDocker(DockerOptions{Dir: t.TempDir()})
	if got, err := d.NeighborServices(bg); got != nil || err != nil {
		t.Errorf("without Swarm: %v %v", got, err)
	}
	run("swarm", "init", "--advertise-addr", "127.0.0.1")
	t.Cleanup(func() { run("swarm", "leave", "--force") })
	name := "old-" + core.NewSecret(6)
	run("service", "create", "--name", name, "--label", "a=<b>", "--stop-grace-period", "2s", "busybox:1.37", "sleep", "1000")
	spec := func() string { return run("service", "inspect", "-f", "{{json .Spec}}", name) }
	up := func() string { return run("ps", "-q", "--filter", "label="+labelSwarmService+"="+name) }
	before := spec()
	got, err := d.NeighborServices(bg)
	if err != nil || len(got) != 1 || got[0].Name != name || got[0].Image != "busybox:1.37" || got[0].Replicas != 1 || got[0].Labels["a"] != "<b>" {
		t.Fatalf("%+v %v", got, err)
	}
	if err := d.ScaleNeighbor(bg, name, 0); err != nil {
		t.Fatal(err)
	}
	if left := up(); left != "" {
		t.Errorf("still running: %s", left)
	}
	if err := d.ScaleNeighbor(bg, name, 1); err != nil {
		t.Fatal(err)
	}
	eventually(t, "it runs again", func() bool { return up() != "" })
	if after := spec(); after != before {
		t.Errorf("the service changed:\n%s\n%s", before, after)
	}
}
