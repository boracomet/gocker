package runtime

import (
	"archive/tar"
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const pgData = "/var/lib/postgresql/data"

func dataSpec(deployment string) core.InstanceSpec {
	return core.InstanceSpec{App: core.App{ID: "app_1", Slug: "db", Port: 5432}, DeploymentID: deployment, Artifact: "postgres:17"}
}

func databaseImage() *image {
	i := &image{ID: "sha256:pg"}
	i.Config.Volumes = map[string]struct{}{pgData: {}, "/dev/shm/": {}}
	return i
}

// A database without storage in its settings must not lose its data with the next deployment.
func TestDataOfAnImageSurvivesDeployments(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images["postgres:17"] = databaseImage()
	volume := volumeName("app_1", autoVolume(pgData))

	first, err := d.Start(bg, dataSpec("dep_1"))
	if err != nil {
		t.Fatal(err)
	}
	if m := f.containers[first.ID].req.HostConfig.Mounts; len(m) != 1 || m[0].Source != volume || m[0].Target != pgData || m[0].ReadOnly {
		t.Fatalf("mounts %+v", m)
	}
	if !volumePattern.MatchString(autoVolume(pgData)) || !f.volumes[volume].ours(sharedPanel) {
		t.Error("the volume cannot be found again")
	}
	second, err := d.Start(bg, dataSpec("dep_2"))
	if err != nil {
		t.Fatal(err)
	}
	if m := f.containers[second.ID].req.HostConfig.Mounts; len(m) != 1 || m[0].Source != volume {
		t.Errorf("the new version has other data: %+v", m)
	}
	if f.containers[first.ID].running {
		t.Error("two versions write to the same files")
	}

	// A version that does not start leaves everything as it was.
	f.startError = "boom"
	f.forget()
	_, err = d.Start(bg, dataSpec("dep_3"))
	wantCode(t, err, "start_failed")
	if !f.did("POST /containers/"+second.ID+"/start") || f.volumes[volume] == nil || len(f.containers) != 2 {
		t.Error("the version before was not started again, or its data is gone")
	}
	f.startError = ""

	for _, id := range []string{first.ID, second.ID} {
		if err := d.Remove(bg, id); err != nil {
			t.Fatal(err)
		}
		if q := f.queries["DELETE /containers/"+id]; strings.Contains(q, "v=") {
			t.Errorf("the engine was told to delete volumes too: %s", q)
		}
	}
	if f.volumes[volume] == nil {
		t.Error("the data went with the container")
	}

	// Only when the app itself goes with its data.
	f.volumes["gocker_app_1_uploads"] = volumeLabels(sharedPanel, "app_1", "uploads")
	f.volumes["gocker_app_2_"+autoPrefix+"x"] = volumeLabels(sharedPanel, "app_2", autoPrefix+"x")
	if err := d.RemoveData(bg, "app_1"); err != nil || f.volumes[volume] != nil || len(f.volumes) != 2 {
		t.Errorf("%v, left %v", err, f.volumes)
	}
}

func TestKeepsData(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images["postgres:17"], f.images["nginx:1"] = databaseImage(), &image{}
	for _, c := range []struct {
		image, path string
		want        bool
	}{{"postgres:17", "", true}, {"postgres:17", "/other", true}, {"postgres:17", pgData, false}, {"nginx:1", "", false}} {
		var v []core.Volume
		if c.path != "" {
			v = []core.Volume{{Name: "data", Path: c.path}}
		}
		if got, err := d.KeepsData(bg, c.image, v); err != nil || got != c.want {
			t.Errorf("%+v: %v %v", c, got, err)
		}
	}
	_, err := d.KeepsData(bg, "missing:1", nil)
	wantCode(t, err, "artifact_missing")
}

// People follow the hint and add storage at the path of the image. What was kept there until now moves along.
func TestNewStorageTakesTheDataOver(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images["postgres:17"], f.images[helperImage] = databaseImage(), &image{}
	f.volumes[volumeName("app_1", autoVolume(pgData))] = volumeLabels(sharedPanel, "app_1", autoVolume(pgData))
	f.archives["/volume"] = makeTar(t, entry{name: "volume/", kind: tar.TypeDir}, entry{name: "volume/PG_VERSION", body: "17"})
	s := dataSpec("dep_2")
	s.Volumes = []core.Volume{{Name: "data", Path: pgData}}
	in, err := d.Start(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	if m := f.containers[in.ID].req.HostConfig.Mounts; len(m) != 1 || m[0].Source != "gocker_app_1_data" {
		t.Errorf("mounts %+v", m)
	}
	copied := false
	for _, b := range f.put {
		copied = copied || bytes.Contains(b, []byte("PG_VERSION"))
	}
	if !copied {
		t.Error("the new storage is empty")
	}
	f.put = map[string][]byte{}
	if _, err := d.Start(bg, s); err != nil || len(f.put) != 0 {
		t.Errorf("copied again over newer data: %v", err)
	}

	delete(f.volumes, "gocker_app_1_data")
	f.waitCode = 1
	_, err = d.Start(bg, s)
	wantCode(t, err, "volume_failed")
	if f.volumes["gocker_app_1_data"] != nil {
		t.Error("half a copy was left; the next deployment would take it for the data")
	}
}

func TestPullTellsAboutData(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	f.images["postgres:17"], f.pullStream = databaseImage(), "unreachable"
	var log bytes.Buffer
	if _, err := d.Pull(bg, "postgres:17", &log); err != nil || !strings.Contains(log.String(), "keeps data in "+pgData+".") {
		t.Errorf("%q %v", log.String(), err)
	}
	f.images[appImage] = ownImage(sharedPanel, "app_1", "/uploads")
	f.buildReply = `{"stream":"ok\n"}`
	log.Reset()
	if _, err := d.Build(bg, buildRequest(t), &log); err != nil || !strings.Contains(log.String(), "keeps data in /uploads.") {
		t.Errorf("%q %v", log.String(), err)
	}
	if got := databaseImage().dataFolders(nil); !slices.Equal(got, []string{pgData}) {
		t.Errorf("%q", got)
	}
}

func TestNamesInTheArchiveOfAVolume(t *testing.T) {
	for name, want := range map[string]string{
		"volume/": ".", "volume/a/b": "a/b", "volume/volume/x": "volume/x", // from Docker
		"/": ".", "/a/b": "a/b", "/volume/x": "volume/x", // from Podman
	} {
		if got, err := inVolume(name); err != nil || got != want {
			t.Errorf("%q: %q %v", name, got, err)
		}
	}
	for _, name := range []string{"../x", "/../x", "//x", "volume/../../x", "/a\x00"} {
		if got, err := inVolume(name); err == nil {
			t.Errorf("%q became %q", name, got)
		}
	}
}

// What a deleted app left behind can be found again, and nothing else is in that list.
func TestStoredOfDeletedApps(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	panel := panelOf(t, d)
	for _, v := range [][2]string{{"app_1", "data"}, {"app_1", "cache"}, {"app_2", "data"}} {
		f.volumes[volumeName(v[0], v[1])] = volumeLabels(panel, v[0], v[1])
	}
	f.volumes["somebody"] = labels{}
	f.volumes[volumeName("app_3", "data")] = volumeLabels("another panel", "app_3", "data")
	f.volumes["copied"] = volumeLabels(panel, "app_4", "data")
	f.sizes = map[string]int64{volumeName("app_1", "data"): 42}
	got, err := d.StoredOf(bg, func(id string) bool { return id == "app_2" })
	if err != nil || len(got) != 1 || !slices.Equal(got["app_1"], []Stored{{"cache", -1}, {"data", 42}}) {
		t.Errorf("%+v, %v", got, err)
	}
	f.forget()
	if got, err = d.StoredOf(bg, func(string) bool { return true }); err != nil || len(got) != 0 || f.did("GET /system/df") {
		t.Errorf("%+v, %v: the engine counts files for nothing", got, err)
	}
}

// A compose app that the panel no longer has is removed from a machine that was away.
func TestEndGoneComposeApp(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver("")
	c := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir(), Store: &oneApp{}})
	panel := panelOf(t, d)
	part := func(app, project string) string {
		return f.add(labels{labelPanel: panel, labelManaged: "true", labelApp: app, labelService: "db", labelProject: project})
	}
	gone, other := part("app_1", "gocker-one"), part("app_2", "gocker-two")
	f.grouped = map[string]labels{"n1": {labelProject: "gocker-one"}, "n2": {labelProject: "gocker-two"}}
	mine, theirs := volumeName("app_1", "data"), volumeName("app_2", "data")
	f.volumes[mine], f.volumes[theirs] = volumeLabels(panel, "app_1", "data"), volumeLabels(panel, "app_2", "data")
	if err := c.EndGone(bg, "app_1", false); err != nil {
		t.Fatal(err)
	}
	if f.containers[gone] != nil || f.containers[other] == nil || f.grouped["n1"] != nil || f.grouped["n2"] == nil || f.volumes[mine] == nil {
		t.Errorf("containers %v, networks %v, volumes %v", len(f.containers), f.grouped, f.volumes)
	}
	if err := c.EndGone(bg, "app_1", true); err != nil || f.volumes[mine] != nil || f.volumes[theirs] == nil {
		t.Errorf("%v: %v", err, f.volumes)
	}
}
