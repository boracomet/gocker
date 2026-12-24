package runtime

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// street is a fake engine on which containers of others run too.
type street struct {
	*fakeEngine
	theirs   map[string]map[string]any // what inspect says about their containers, by ID
	pictures map[string]theirImage     // their images, by ID
	bodies   map[string]string         // the last body of a request
	node     swarmNode
	services map[string]string // by ID, as the engine writes them
	tasks    []string          // what each question for the tasks is answered with; the last one stays
	refuse   string            // a request that does not work
}

func newStreet(t *testing.T) (*street, *Docker) {
	s := &street{fakeEngine: newFakeEngine(t), theirs: map[string]map[string]any{}, pictures: map[string]theirImage{}, bodies: map[string]string{}, services: map[string]string{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	d := s.driverAt(srv.URL)
	d.cli = func(ctxT) string { return "" }
	return s, d
}

// moveIn adds a container of somebody else. inspect is JSON.
func (s *street) moveIn(name string, running bool, inspect string) string {
	s.t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(inspect), &v); err != nil {
		s.t.Fatal(err)
	}
	var l struct{ Config struct{ Labels labels } }
	_ = json.Unmarshal([]byte(inspect), &l)
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.addLocked(createRequest{Labels: l.Config.Labels}, name)
	s.containers[id].running, s.theirs[id] = running, v
	return id
}

func (s *street) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, p, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1."), "/")
	call := r.Method + " /" + p
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(strings.NewReader(string(raw)))
	reply := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	parts := strings.Split(p, "/")
	s.mu.Lock()
	note := func() { s.calls, s.queries[call] = append(s.calls, call), r.URL.RawQuery }
	s.bodies[call] = string(raw)
	if s.refuse != "" && strings.HasPrefix(call, s.refuse) {
		note()
		s.mu.Unlock()
		reply(500, map[string]string{"message": "it does not work"})
		return
	}
	switch {
	case p == "info":
		note()
		reply(200, map[string]any{"NCPU": 2, "MemoryLimit": true, "Swarm": s.node})
	case p == "commit":
		note()
		q := r.URL.Query()
		i := &image{ID: "sha256:committed"}
		_ = json.Unmarshal(raw, &i.Config)
		s.images[q.Get("repo")+":"+q.Get("tag")] = i
		reply(201, map[string]string{"Id": i.ID})
	case p == "services":
		note()
		all := []json.RawMessage{}
		for _, id := range slices.Sorted(maps.Keys(s.services)) {
			all = append(all, json.RawMessage(s.services[id]))
		}
		reply(200, all)
	case parts[0] == "services" && len(parts) == 2:
		note()
		if s.services[parts[1]] == "" {
			reply(404, map[string]string{"message": "service " + parts[1] + " not found"})
			break
		}
		_, _ = io.WriteString(w, s.services[parts[1]])
	case parts[0] == "services" && len(parts) == 3:
		note()
		reply(200, nil)
	case p == "tasks":
		note()
		_, _ = io.WriteString(w, s.tasks[0])
		if len(s.tasks) > 1 {
			s.tasks = s.tasks[1:]
		}
	case p == "containers/json":
		note()
		out := []map[string]any{}
		for id, c := range s.containers {
			if c.running || r.URL.Query().Get("all") == "1" {
				out = append(out, map[string]any{"Id": id, "Labels": c.req.Labels, "Created": 1, "Names": []string{"/" + c.name}, "Mounts": s.theirs[id]["Mounts"]})
			}
		}
		reply(200, out)
	case parts[0] == "containers" && len(parts) == 3 && parts[2] == "update":
		note()
		reply(200, nil)
	case parts[0] == "containers" && len(parts) == 3 && parts[2] == "json" && s.theirs[parts[1]] != nil && s.containers[parts[1]] != nil:
		note()
		v := maps.Clone(s.theirs[parts[1]])
		v["Id"], v["Name"], v["State"] = parts[1], "/"+s.containers[parts[1]].name, map[string]any{"Running": s.containers[parts[1]].running}
		reply(200, v)
	case parts[0] == "images" && r.Method == "GET" && s.pictures[parts[1]].RepoDigests != nil:
		note()
		reply(200, s.pictures[parts[1]])
	case parts[0] == "volumes" && len(parts) == 2 && r.Method == "GET" && s.volumes[parts[1]] != nil:
		note()
		reply(200, map[string]any{"Name": parts[1], "Labels": s.volumes[parts[1]], "Mountpoint": "/var/lib/docker/volumes/" + parts[1] + "/_data"})
	default:
		s.mu.Unlock()
		s.fakeEngine.ServeHTTP(w, r)
		return
	}
	s.mu.Unlock()
}

// order returns the calls that begin like one of these, as they came.
func (s *street) order(like ...string) (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if slices.ContainsFunc(like, func(l string) bool { return strings.HasPrefix(c, l) }) {
			out = append(out, c)
		}
	}
	return out
}

func picture(digests, entrypoint, cmd, env []string, l labels) theirImage {
	i := theirImage{RepoDigests: digests}
	if digests == nil {
		i.RepoDigests = []string{}
	}
	i.Config.Entrypoint, i.Config.Cmd, i.Config.Env, i.Config.Labels = entrypoint, cmd, env, l
	return i
}

func TestNeighbors(t *testing.T) {
	s, d := newStreet(t)
	s.pictures["sha256:pg"] = picture(nil, []string{"entry.sh"}, []string{"postgres"}, []string{"PATH=/bin", "PGDATA=/data", "LANG=C"}, nil)
	db := s.moveIn("db", true, `{"Image":"sha256:pg","Config":{"Image":"postgres:17","Entrypoint":["entry.sh"],"Cmd":["postgres","-c","x=1"],"Env":["PATH=/bin","PGDATA=/other","LANG=C","POSTGRES_PASSWORD=a=b"],"Labels":{"coolify.managed":"true"},"ExposedPorts":{"5432/tcp":{},"8008/tcp":{}}},
		"HostConfig":{"RestartPolicy":{"Name":"on-failure","MaximumRetryCount":3}},
		"NetworkSettings":{"Ports":{"5432/tcp":[{"HostIp":"0.0.0.0","HostPort":"5433"},{"HostIp":"::","HostPort":"5433"}],"9/udp":null},"Networks":{"coolify":{"IPAddress":"10.0.1.2"},"six":{"GlobalIPv6Address":"fd00::2"}}},
		"Mounts":[{"Type":"volume","Name":"pg","Source":"/var/lib/docker/volumes/pg/_data","Destination":"/data","RW":true},{"Type":"tmpfs","Destination":"/tmp"},{"Type":"bind","Source":"/srv/conf","Destination":"/conf","RW":false}]}`)
	s.moveIn("app", false, `{"Image":"sha256:pg","Config":{"Image":"app:latest@sha256:`+strings.Repeat("a", 64)+`","Entrypoint":["sh"],"Cmd":["-c","run"],"Labels":{"com.docker.swarm.service.name":"app-svc"}}}`)
	s.moveIn("same", false, `{"Image":"sha256:pg","Config":{"Entrypoint":["entry.sh"],"Cmd":["postgres"]}}`)
	s.moveIn("orphan", true, `{"Image":"sha256:gone","Config":{"Cmd":["x"],"Env":["A=1"]}}`)
	s.add(panelLabels(sharedPanel, labels{labelApp: "app_1"}))
	s.add(panelLabels(sharedPanel, labels{labelHelper: "volume"}))
	left := s.moveIn(adoptName(sharedPanel)+"old", false, `{}`)

	all, err := d.Neighbors(bg)
	if err != nil || len(all) != 4 {
		t.Fatalf("%+v %v", all, err)
	}
	if s.containers[left] != nil || s.queries["DELETE /containers/"+left] != "force=1&v=1" {
		t.Error("what an earlier run left behind is still there")
	}
	app, n, orphan, same := all[0], all[1], all[2], all[3]
	mounts, err := d.MountsOfAll(bg)
	if err != nil || len(mounts) != 6 {
		t.Fatalf("%+v %v", mounts, err)
	}
	for _, m := range mounts {
		if (m.Labels[labelApp] == "app_1") != (m.AppID == "app_1") || (m.ID == db) != (len(m.Mounts) > 0) {
			t.Errorf("%+v", m)
		}
	}
	if n.ID != db || n.Name != "db" || n.Image != "postgres:17" || n.ImageID != "sha256:pg" || !n.Running || n.Restart != "on-failure:3" || n.Service != "" || n.Labels["coolify.managed"] != "true" {
		t.Errorf("%+v", n)
	}
	if !maps.Equal(n.OwnEnv, map[string]string{"PGDATA": "/other", "POSTGRES_PASSWORD": "a=b"}) || len(n.Env) != 4 || !slices.Equal(n.Command, []string{"postgres", "-c", "x=1"}) {
		t.Errorf("own %v, all %v, command %q", n.OwnEnv, n.Env, n.Command)
	}
	if want := []core.NeighborMount{{Kind: core.MountBind, Source: "/srv/conf", Path: "/conf", ReadOnly: true}, {Kind: core.MountVolume, Name: "pg", Source: "/var/lib/docker/volumes/pg/_data", Path: "/data"}}; !slices.Equal(n.Mounts, want) {
		t.Errorf("mounts %+v", n.Mounts)
	}
	if want := []core.NeighborPort{{Port: 8008, Protocol: "tcp"}, {HostIP: "0.0.0.0", HostPort: 5433, Port: 5432, Protocol: "tcp"}, {HostIP: "::", HostPort: 5433, Port: 5432, Protocol: "tcp"}}; !slices.Equal(n.Ports, want) {
		t.Errorf("ports %+v", n.Ports)
	}
	if !maps.Equal(n.Networks, map[string]string{"coolify": "10.0.1.2", "six": "fd00::2"}) {
		t.Errorf("networks %v", n.Networks)
	}
	if app.Service != "app-svc" || app.Image != "app:latest" || app.Running || app.Restart != "no" || !slices.Equal(app.Command, []string{"sh", "-c", "run"}) {
		t.Errorf("%+v", app)
	}
	if same.Command != nil || same.Labels == nil || len(same.OwnEnv) != 0 {
		t.Errorf("%+v", same)
	}
	if orphan.OwnEnv["A"] != "1" || !slices.Equal(orphan.Command, []string{"x"}) {
		t.Errorf("without its image: %+v", orphan)
	}
}

func TestAskNeighbor(t *testing.T) {
	s, d := newStreet(t)
	id := s.moveIn("panel", true, `{}`)
	s.exec = func(on string, r execRequest, in io.Reader, out io.Writer) int {
		switch r.Cmd[0] {
		case "cat":
			got, _ := io.ReadAll(in)
			_, _ = io.WriteString(out, frame(2, "a warning")+frame(1, "got "+string(got)))
			return 0
		case "endless":
			for piece := frame(1, strings.Repeat("x", 1<<20)); ; {
				if _, err := io.WriteString(out, piece); err != nil {
					return 1
				}
			}
		}
		_, _ = io.WriteString(out, frame(1, "half")+frame(2, strings.Repeat("-", 9000)+"the reason\n"))
		return 7
	}
	if got, err := d.AskNeighbor(bg, "panel", strings.NewReader("a secret"), "cat"); err != nil || got != "got a secret" {
		t.Errorf("%q %v", got, err)
	}
	got, err := d.AskNeighbor(bg, id, nil, "bad", "argument")
	wantCode(t, err, "neighbor_failed")
	if got != "" || !strings.HasSuffix(err.Error(), "the reason") || !strings.Contains(err.Error(), "with 7") || strings.Contains(err.Error(), "argument") || len(err.Error()) > 700 {
		t.Errorf("%q %v", got, err)
	}
	_, err = d.AskNeighbor(bg, id, nil, "endless")
	wantCode(t, err, "neighbor_failed")
	s.mu.Lock()
	s.containers[id].running = false
	s.mu.Unlock()
	_, err = d.AskNeighbor(bg, id, nil, "cat")
	wantCode(t, err, "not_running")
	ours := s.runs(t, d)
	for _, other := range []string{ours, "nobody", "", "../volumes/x", "a/b"} {
		if _, err := d.AskNeighbor(bg, other, nil, "cat"); !errors.Is(err, core.ErrNotFound) {
			t.Errorf("%q: %v", other, err)
		}
	}
}

func TestReadNeighborFile(t *testing.T) {
	s, d := newStreet(t)
	id := s.moveIn("proxy", false, `{}`)
	s.pathStats = map[string]string{"/acme.json": `{"name":"acme.json","size":2,"mode":384}`, "/link": `{"mode":134218239,"linkTarget":"/acme.json"}`,
		"/big": `{"size":99999999,"mode":384}`, "/folder": `{"mode":2147484141}`}
	s.archives["/acme.json"] = makeTar(t, entry{name: "acme.json", body: "{}"})
	s.archives["/folder"] = makeTar(t, entry{name: "folder/", kind: tar.TypeDir})
	for _, name := range []string{"/acme.json", "/link"} {
		if raw, err := d.ReadNeighborFile(bg, id, name); err != nil || string(raw) != "{}" {
			t.Errorf("%s: %q %v", name, raw, err)
		}
	}
	for name, code := range map[string]string{"/big": "file_too_large", "/folder": "no_file", "/missing": "no_file"} {
		_, err := d.ReadNeighborFile(bg, id, name)
		wantCode(t, err, code)
	}
}

func TestNeighborRestsAndWakes(t *testing.T) {
	s, d := newStreet(t)
	id := s.moveIn("shop", true, `{"Config":{"StopTimeout":90}}`)
	update, stop, start := "POST /containers/"+id+"/update", "POST /containers/"+id+"/stop", "POST /containers/"+id+"/start"
	if err := d.RestNeighbor(bg, id); err != nil {
		t.Fatal(err)
	}
	if got := s.order("POST "); !slices.Equal(got, []string{update, stop}) {
		t.Errorf("did %q", got) // in the other order the engine could start it again in between
	}
	if s.bodies[update] != `{"RestartPolicy":{"Name":"no"}}` || s.queries[stop] != "t=90" || s.containers[id].running {
		t.Errorf("%s %s", s.bodies[update], s.queries[stop])
	}
	if err := d.RestNeighbor(bg, id); err != nil {
		t.Errorf("a second time: %v", err)
	}
	for policy, want := range map[string]string{"unless-stopped": `{"Name":"unless-stopped"}`, "on-failure:3": `{"Name":"on-failure","MaximumRetryCount":3}`, "": `{"Name":"no"}`} {
		s.forget()
		if err := d.WakeNeighbor(bg, id, policy, true); err != nil {
			t.Fatal(err)
		}
		if got := s.order("POST "); !slices.Equal(got, []string{update, start}) || s.bodies[update] != `{"RestartPolicy":`+want+`}` || !s.containers[id].running {
			t.Errorf("%q: did %q with %s", policy, got, s.bodies[update])
		}
	}
	for _, bad := range []string{"sometimes", "always:3", "on-failure:x"} {
		if err := d.WakeNeighbor(bg, id, bad, true); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}

	plain := s.moveIn("plain", true, `{"Config":{"StopTimeout":5}}`)
	if err := d.RestNeighbor(bg, plain); err != nil || s.queries["POST /containers/"+plain+"/stop"] != "t=30" {
		t.Errorf("%v %s", err, s.queries["POST /containers/"+plain+"/stop"])
	}
	s.forget()
	wantCode(t, d.RestNeighbor(bg, s.moveIn("once", true, `{"HostConfig":{"AutoRemove":true}}`)), "neighbor_vanishes")
	if err := d.RestNeighbor(bg, s.runs(t, d)); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("one of ours: %v", err)
	}
	if got := s.order("POST "); len(got) != 0 {
		t.Errorf("did %q", got)
	}
	// When its policy cannot be changed, it is not stopped, and it is started all the same.
	s.refuse = update
	wantCode(t, d.RestNeighbor(bg, id), "neighbor_stays")
	if s.did(stop) {
		t.Error("it was stopped although it can come back by itself")
	}
	wantCode(t, d.WakeNeighbor(bg, id, "always", true), "neighbor_sleeps")
	if !s.did(start) {
		t.Error("it stays off")
	}
}

const shopService = `{"ID":"svc1","Version":{"Index":18446744073709551615},"Spec":{"Name":"shop","Labels":{"a":"service","traefik.enable":"true"},
	"TaskTemplate":{"ContainerSpec":{"Image":"shop:latest@sha256:x","Labels":{"a":"container","b":"2"},"StopGracePeriod":5000000000,"Env":["A=<&>"]},"NewThing":{"big":12345678901234567890}},
	"Mode":{"Replicated":{"Replicas":2,"Other":1}},"EndpointSpec":{"Mode":"vip"}}}`

func TestNeighborServices(t *testing.T) {
	s, d := newStreet(t)
	for _, n := range []swarmNode{{LocalNodeState: "inactive"}, {LocalNodeState: "active", NodeID: "n1"}} {
		s.node = n
		if got, err := d.NeighborServices(bg); got != nil || err != nil {
			t.Errorf("%+v: %v %v", n, got, err)
		}
	}
	if s.did("GET /services") {
		t.Error("asked for services without Swarm")
	}
	s.node = swarmNode{NodeID: "n1", LocalNodeState: "active", ControlAvailable: true}
	s.services["svc1"] = shopService
	s.services["svc2"] = `{"ID":"svc2","Spec":{"Name":"agent","Mode":{"Global":{}}}}`
	s.services["svc3"] = `{"ID":"svc3","Spec":{"Name":"one","Mode":{"Replicated":{}}}}`
	got, err := d.NeighborServices(bg)
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if a := got[0]; a.Name != "agent" || !a.Global || a.Replicas != 0 || a.Labels == nil {
		t.Errorf("%+v", a)
	}
	if o := got[1]; o.Name != "one" || o.Replicas != 1 {
		t.Errorf("%+v", o)
	}
	if x := got[2]; x.ID != "svc1" || x.Image != "shop:latest" || x.Replicas != 2 || x.Global || !maps.Equal(x.Labels, map[string]string{"a": "service", "b": "2", "traefik.enable": "true"}) {
		t.Errorf("%+v", x)
	}
}

func TestScaleNeighbor(t *testing.T) {
	s, d := newStreet(t)
	s.node = swarmNode{NodeID: "n1", LocalNodeState: "active", ControlAvailable: true}
	s.services["svc1"], s.services["agent"] = shopService, `{"ID":"agent","Spec":{"Name":"agent","Mode":{"Global":{}}}}`
	s.tasks = []string{`[{"Status":{"State":"running"}},{"Status":{"State":"shutdown"}}]`, `[{"Status":{"State":"preparing"}}]`, `[{"Status":{"State":"shutdown"}},{"Status":{"State":"complete"}}]`}
	if err := d.ScaleNeighbor(bg, "svc1", 0); err != nil {
		t.Fatal(err)
	}
	if got := s.order("GET /tasks"); len(got) != 3 || !strings.Contains(s.queries["GET /tasks"], "n1") || !strings.Contains(s.queries["GET /tasks"], "svc1") {
		t.Errorf("looked %d times, for %s", len(got), s.queries["GET /tasks"])
	}
	if q := s.queries["POST /services/svc1/update"]; q != "version=18446744073709551615" {
		t.Errorf("asked with %q", q)
	}
	read := func(raw string) (v any) {
		in := json.NewDecoder(strings.NewReader(raw))
		in.UseNumber() // a float would hide that a number changed
		if err := in.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	want := read(strings.Replace(shopService, `"Replicas":2`, `"Replicas":0`, 1)).(map[string]any)["Spec"]
	a, _ := json.Marshal(want)
	b, _ := json.Marshal(read(s.bodies["POST /services/svc1/update"]))
	if string(a) != string(b) {
		t.Errorf("sent %s\nwant %s", b, a)
	}

	s.forget()
	if err := d.ScaleNeighbor(bg, "svc1", 3); err != nil || s.did("GET /tasks") || !strings.Contains(s.bodies["POST /services/svc1/update"], `"Replicas":3`) {
		t.Errorf("%v %s", err, s.bodies["POST /services/svc1/update"])
	}
	s.forget()
	if err := d.ScaleNeighbor(bg, "svc1", 2); err != nil || s.did("POST ") {
		t.Errorf("it has that number already: %v", err)
	}
	wantCode(t, d.ScaleNeighbor(bg, "agent", 0), "service_everywhere")
	if err := d.ScaleNeighbor(bg, "nobody", 0); !errors.Is(err, core.ErrNotFound) {
		t.Error(err)
	}
	s.refuse = "POST /services"
	wantCode(t, d.ScaleNeighbor(bg, "svc1", 0), "neighbor_stays")
}

func TestServiceThatDoesNotEnd(t *testing.T) {
	s, d := newStreet(t)
	s.tasks = []string{`[]`}
	id := s.moveIn("shop.1", true, `{"Config":{"Labels":{"com.docker.swarm.service.id":"svc1"}}}`)
	e, _, err := d.connect(bg)
	if err != nil {
		t.Fatal(err)
	}
	wantCode(t, d.awaitEnd(bg, e, "svc1", "shop", 100*time.Millisecond), "neighbor_stays") // its container still writes
	s.mu.Lock()
	s.containers[id].running = false
	s.mu.Unlock()
	if err := d.awaitEnd(bg, e, "svc1", "shop", 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestAdoptPinnedImage(t *testing.T) {
	s, d := newStreet(t)
	sum := "@sha256:" + strings.Repeat("ab", 32)
	id := s.moveIn("db", true, `{"Image":"sha256:pg","Config":{"Image":"docker.io/library/postgres:17","Cmd":["postgres","-c","x"]}}`)
	s.pictures["sha256:pg"] = picture([]string{"gocker/x" + sum, "mirror.example.com/pg" + sum, "postgres" + sum}, nil, []string{"postgres"}, nil, nil)
	app := core.App{ID: "app_1", Slug: "db", Source: core.SourceTemplate, RunCmd: "postgres -c x"}
	ref, err := d.Adopt(bg, app, id, "dep_1")
	if err != nil || ref != "postgres"+sum {
		t.Fatalf("%q %v", ref, err)
	}
	plain := s.moveIn("plain", true, `{"Image":"sha256:pg","Config":{"Image":"postgres:17","Cmd":["postgres"]}}`)
	app.RunCmd = ""
	if ref, err := d.Adopt(bg, app, plain, "dep_1"); err != nil || ref != "postgres"+sum {
		t.Errorf("it starts as its image says: %q %v", ref, err)
	}
	if got := s.order("POST ", "DELETE "); len(got) != 0 {
		t.Errorf("did %q", got)
	}
	// It was here before us, so it stays when the version goes.
	s.images[ref] = &image{ID: "sha256:pg"}
	if err := d.RemoveArtifact(bg, ref); err != nil || s.images[ref] == nil {
		t.Errorf("the image of the person is gone: %v", err)
	}
	if got := pinnedName([]string{"mirror.example.com/pg" + sum}, "sha256:abc"); got != "mirror.example.com/pg"+sum {
		t.Errorf("%q", got)
	}
	// Nobody else would know that it was started with a command of its own.
	s.images["sha256:pg"] = &image{}
	if ref, err := d.Adopt(bg, app, id, "dep_1"); err != nil || !strings.HasPrefix(ref, "gocker/db:adopted-") || !strings.Contains(s.bodies["POST /commit"], `"Cmd":["postgres","-c","x"]`) {
		t.Errorf("%q %v with %s", ref, err, s.bodies["POST /commit"])
	}
}

func TestAdoptOwnImage(t *testing.T) {
	s, d := newStreet(t)
	panel := panelOf(t, d)
	s.pictures["sha256:built"] = picture(nil, []string{"old.sh"}, []string{"old"}, []string{"PATH=/bin"}, labels{"com.docker.compose.project": "theirs", "org.x": "1"})
	s.images["sha256:built"] = &image{}
	id := s.moveIn("shop", true, `{"Image":"sha256:built","Config":{"Image":"shop:abc","Entrypoint":["run.sh"],"Cmd":["web","--all"],"User":"1000:1000","WorkingDir":"/srv","Env":["PATH=/bin","TOKEN=very-private"]}}`)
	app := core.App{ID: "app_1", Slug: "blog", Source: core.SourceGit, RunCmd: "npm start"}
	ref, err := d.Adopt(bg, app, id, "dep_1")
	if err != nil || !strings.HasPrefix(ref, "gocker/blog:adopted-") || !imagePattern.MatchString(ref) {
		t.Fatalf("%q %v", ref, err)
	}
	var made createRequest
	if err := json.Unmarshal([]byte(s.bodies["POST /containers/create"]), &made); err != nil {
		t.Fatal(err)
	}
	if made.Image != "sha256:built" || !slices.Equal(made.Entrypoint, []string{"run.sh"}) || !slices.Equal(made.Cmd, []string{"web", "--all"}) || made.User != "1000:1000" || made.WorkingDir != "/srv" || made.HostConfig.NetworkMode != "none" || len(made.Labels) != 0 {
		t.Errorf("made %+v", made)
	}
	setup := s.bodies["POST /commit"]
	if strings.Contains(setup+s.bodies["POST /containers/create"], "very-private") {
		t.Error("a variable of the old app got into the image")
	}
	if want := `{"User":"1000:1000","WorkingDir":"/srv","Entrypoint":["run.sh"],"Cmd":["web","--all"],"Labels":{"com.docker.compose.project":"","dev.gocker.image.adopted":"true","dev.gocker.image.app":"app_1","dev.gocker.image.deployment":"dep_1","dev.gocker.image.panel":"` + panel + `"}}`; setup != want {
		t.Errorf("commit with %s\nwant %s", setup, want)
	}
	if len(s.containers) != 1 || s.did("POST /containers/"+strings.Repeat("0", 63)+"2/start") {
		t.Errorf("%d containers are left", len(s.containers))
	}

	// Its versions run what the image says, and not the command in the settings of the app.
	in, err := d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_1", Artifact: ref})
	if err != nil {
		t.Fatal(err)
	}
	if r := s.containers[in.ID].req; r.Entrypoint != nil || r.Cmd != nil {
		t.Errorf("starts %q %q", r.Entrypoint, r.Cmd)
	}
	s.images["foreign:1"] = &image{ID: "sha256:f"}
	s.images["foreign:1"].Config.Labels = labels{labelImageAdopted: "true"}
	if in, err = d.Start(bg, core.InstanceSpec{App: app, DeploymentID: "dep_2", Artifact: "foreign:1"}); err != nil || !slices.Equal(s.containers[in.ID].req.Cmd, []string{"npm start"}) {
		t.Errorf("an image of others can switch off the start command: %v", err)
	}
	// It is ours, so it goes with its version.
	if err := d.RemoveArtifact(bg, ref); err != nil || s.images[ref] != nil {
		t.Errorf("the image is still there: %v", err)
	}
}

func TestAdoptEdges(t *testing.T) {
	s, d := newStreet(t)
	app := core.App{ID: "app_1", Slug: "blog", Source: core.SourceUpload}
	// The newer image store gives a digest to what was built here, although no registry has it.
	s.pictures["sha256:built"] = picture([]string{"shop@sha256:" + strings.Repeat("ab", 32)}, []string{"old.sh"}, nil, nil, nil)
	s.images["sha256:built"] = &image{}
	id := s.moveIn("shop", false, `{"Image":"sha256:built","Config":{"Image":"shop:abc","Cmd":["web"]}}`)
	if ref, err := d.Adopt(bg, app, id, "dep_1"); err != nil || !strings.HasPrefix(ref, "gocker/blog:adopted-") {
		t.Errorf("%q %v", ref, err)
	}
	// The container has no entrypoint although its image does, and that must stay so.
	if b := s.bodies["POST /containers/create"]; !strings.Contains(b, `"Entrypoint":[""]`) || strings.Contains(s.bodies["POST /commit"], "Entrypoint") {
		t.Errorf("%s\n%s", b, s.bodies["POST /commit"])
	}
	for _, refuse := range []string{"POST /commit", "GET /images/gocker/"} {
		s.refuse = refuse
		_, err := d.Adopt(bg, app, id, "dep_1")
		wantCode(t, err, "adopt_failed")
		if len(s.containers) != 1 || len(d.helpers) != 0 {
			t.Errorf("%s: %d containers are left", refuse, len(s.containers))
		}
	}
	if !s.did("DELETE /images/gocker/blog:adopted-") {
		t.Error("half an adoption was left")
	}
	s.refuse = ""
	if _, err := d.Adopt(bg, app, "nobody", "dep_1"); !errors.Is(err, core.ErrNotFound) {
		t.Error(err)
	}
	_, err := d.Adopt(bg, app, s.moveIn("odd", true, `{"Image":"sha256:deleted"}`), "dep_1")
	wantCode(t, err, "adopt_failed")
}

func TestSizeOfNeighbor(t *testing.T) {
	s, d := newStreet(t)
	s.images[helperImage] = &image{}
	s.volumes["pg"] = labels{}
	s.logs = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, frame(2, "du: /from/x: No such file or directory\n")+frame(1, "2048\t/from\n"))
	}
	s.waitCode = 1 // a file went away while it counted
	if n, err := d.SizeOfNeighbor(bg, core.NeighborMount{Kind: core.MountVolume, Name: "pg"}); err != nil || n != 2<<20 {
		t.Errorf("%d %v", n, err)
	}
	if len(s.containers) != 0 {
		t.Error("the helper is still there")
	}
	s.logs = func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, frame(2, "broken\n")) }
	_, err := d.SizeOfNeighbor(bg, core.NeighborMount{Kind: core.MountBind, Source: "/srv/x"})
	wantCode(t, err, "size_unknown")
	_, err = d.SizeOfNeighbor(bg, core.NeighborMount{Kind: core.MountVolume, Name: "missing"})
	wantCode(t, err, "data_missing")
	if s.volumes["missing"] != nil {
		t.Error("a volume was made in place of the missing one")
	}
}

func TestCopyFromNeighbor(t *testing.T) {
	s, d := newStreet(t)
	s.images[helperImage] = &image{}
	s.volumes["pg"] = labels{"theirs": "1"}
	s.logs = func(w http.ResponseWriter, r *http.Request) {}
	pg := core.NeighborMount{Kind: core.MountVolume, Name: "pg", Source: "/var/lib/docker/volumes/pg/_data"}
	folder := core.NeighborMount{Kind: core.MountBind, Source: "/data/shop"}
	stuck := s.moveIn("gocker-helper-copy-gocker_app_1_data", true, `{}`) // from before the panel ended
	for _, c := range []struct {
		m          core.NeighborMount
		into, want string
	}{{pg, "", ""}, {pg, "up/loads/", "up/loads"}, {folder, "conf", "conf"}} {
		if err := d.CopyFromNeighbor(bg, c.m, "app_1", "data", c.into); err != nil {
			t.Fatal(err)
		}
		var r createRequest
		if err := json.Unmarshal([]byte(s.bodies["POST /containers/create"]), &r); err != nil {
			t.Fatal(err)
		}
		h := r.HostConfig
		if len(h.Mounts) != 2 {
			t.Fatalf("mounts %+v", h.Mounts)
		}
		old, ours := h.Mounts[0], h.Mounts[1]
		source := c.m.Source
		if c.m.Kind == core.MountVolume {
			source = c.m.Name
		}
		if !old.ReadOnly || old.Type != c.m.Kind || old.Source != source || old.Target != oldSide {
			t.Errorf("their side: %+v", old)
		}
		if ours.ReadOnly || ours.Type != "volume" || ours.Source != "gocker_app_1_data" || ours.Target != "/volume" {
			t.Errorf("our side: %+v", ours)
		}
		if h.NetworkMode != "none" || !slices.Equal(h.CapDrop, []string{"ALL"}) || !slices.Equal(h.CapAdd, []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID"}) || !r.Labels.ours(sharedPanel) || r.Labels[labelHelper] == "" {
			t.Errorf("%+v %v", h, r.Labels)
		}
		if !slices.Equal(r.Cmd, []string{"sh", "-c", copyScript, "sh", c.want}) {
			t.Errorf("runs %q", r.Cmd)
		}
	}
	if s.containers[stuck] != nil || len(s.containers) != 0 || !s.volumes["gocker_app_1_data"].ours(sharedPanel) || s.volumes["pg"]["theirs"] != "1" {
		t.Errorf("left %d containers, volumes %v", len(s.containers), s.volumes)
	}

	s.forget()
	for _, into := range []string{"../x", "/etc", "a/../../b", "a\nb"} {
		wantCode(t, d.CopyFromNeighbor(bg, pg, "app_1", "data", into), "volume_failed")
	}
	self := core.NeighborMount{Kind: core.MountVolume, Name: "gocker_app_1_data"}
	wantCode(t, d.CopyFromNeighbor(bg, self, "app_1", "data", ""), "data_overlaps")
	wantCode(t, d.CopyFromNeighbor(bg, core.NeighborMount{Kind: core.MountBind, Source: "/var/lib"}, "app_1", "data", ""), "data_overlaps")
	wantCode(t, d.CopyFromNeighbor(bg, core.NeighborMount{Kind: core.MountVolume, Name: "gone"}, "app_1", "data", ""), "data_missing")
	if s.did("POST /containers/create") {
		t.Error("something was copied")
	}
	s.logs = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, frame(2, "cp: No space left on device\n"))
	}
	s.waitCode = 1
	err := d.CopyFromNeighbor(bg, pg, "app_1", "data", "")
	wantCode(t, err, "volume_failed")
	if !strings.Contains(err.Error(), "No space left") || len(s.containers) != 0 {
		t.Errorf("%v, %d containers are left", err, len(s.containers))
	}
}

// TestCopyScript runs the script of the helper with the shell of this machine.
func TestCopyScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil || goruntime.GOOS == "windows" {
		t.Skip("no shell")
	}
	if exec.Command("stat", "-c", "%u:%g %a", ".").Run() != nil {
		t.Skip("this system has another stat")
	}
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	from := writeFiles(t, filepath.Join(top, "from"), map[string]string{"a": "1", "deep/b": "2", ".hidden": "3"})
	volume := writeFiles(t, filepath.Join(top, "volume"), map[string]string{"stale/x": "old", ".old": "old"})
	outside := writeFiles(t, filepath.Join(top, "outside"), map[string]string{"mine": "kept"})
	past := time.Unix(1700000000, 0)
	for _, err := range []error{os.Symlink("deep/b", filepath.Join(from, "link")), os.Link(filepath.Join(from, "a"), filepath.Join(from, "twin")), os.Chmod(filepath.Join(from, "deep", "b"), 0o640),
		os.Chtimes(filepath.Join(from, "a"), past, past), os.Chmod(from, 0o750), os.Chtimes(from, past, past)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	run := func(side, into string) error {
		script := strings.NewReplacer("/"+helperMount, volume, oldSide, side).Replace(copyScript)
		out, err := exec.Command(sh, "-c", script, "sh", into).CombinedOutput()
		if err != nil {
			t.Logf("%s: %s", err, out)
		}
		return err
	}
	same := func(at string) {
		t.Helper()
		names := []string{}
		all, err := os.ReadDir(at)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range all {
			names = append(names, f.Name())
		}
		if !slices.Equal(names, []string{".hidden", "a", "deep", "link", "twin"}) {
			t.Errorf("%s holds %q", at, names)
		}
		if to, _ := os.Readlink(filepath.Join(at, "link")); to != "deep/b" {
			t.Errorf("the link leads to %q", to)
		}
		a, _ := os.Stat(filepath.Join(at, "a"))
		twin, _ := os.Stat(filepath.Join(at, "twin"))
		b, _ := os.Stat(filepath.Join(at, "deep", "b"))
		dir, _ := os.Stat(at)
		if !a.ModTime().Equal(past) || !dir.ModTime().Equal(past) || dir.Mode().Perm() != 0o750 || b.Mode().Perm() != 0o640 {
			t.Errorf("times or rights changed: %v %v %v %v", a.ModTime(), dir.ModTime(), dir.Mode(), b.Mode())
		}
		if goruntime.GOOS == "linux" && !os.SameFile(a, twin) { // cp of a Mac does not look for them
			t.Error("two names of one file became two files")
		}
	}
	for range 2 { // it can be repeated
		if err := run(from, ""); err != nil {
			t.Fatal(err)
		}
		same(volume)
	}
	if err := os.Symlink(outside, filepath.Join(volume, "out")); err != nil {
		t.Fatal(err)
	}
	for _, into := range []string{"new/place", "out", "a"} { // a link and a file make room
		if err := run(from, into); err != nil {
			t.Fatal(err)
		}
		same(filepath.Join(volume, into))
	}
	if err := os.Symlink(outside, filepath.Join(volume, "way")); err != nil {
		t.Fatal(err)
	}
	if run(from, "way/x") == nil || run(filepath.Join(from, "a"), "way/x") == nil || run(filepath.Join(from, "a"), "") == nil {
		t.Error("a copy that leads out, or a file without a name, was accepted")
	}
	if raw, _ := os.ReadFile(filepath.Join(outside, "mine")); string(raw) != "kept" {
		t.Error("something outside was deleted")
	}
	if err := run(filepath.Join(from, "a"), "conf/app.ini"); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(volume, "conf", "app.ini")); string(raw) != "1" {
		t.Errorf("%q %v", raw, err)
	}
}

func TestComposeAdopts(t *testing.T) {
	s, d := newStreet(t)
	s.images[cliImage], s.images["sha256:built"] = &image{}, &image{}
	s.pullStream = `{"status":"Pull complete"}`
	sum := "@sha256:" + strings.Repeat("cd", 32)
	s.pictures["sha256:built"] = picture([]string{"shop-web" + sum}, nil, []string{"web"}, nil, nil)
	s.pictures["sha256:pg"] = picture([]string{"postgres" + sum}, nil, []string{"postgres"}, nil, nil)
	web := s.moveIn("web-1", true, `{"Image":"sha256:built","Config":{"Image":"shop-web","Cmd":["web"]}}`)
	db := s.moveIn("db-1", true, `{"Image":"sha256:pg","Config":{"Image":"postgres:17","Cmd":["postgres"]}}`)
	const fromCode = `{"build":{"context":"/var/lib/docker/volumes/gocker_app_1_compose-files/_data"}}`
	services := `"Web_1":` + fromCode + `,"db":{"image":"postgres:17"},"cache":{"image":"redis:8"}`
	var built []string
	code := 0
	s.exec = func(_ string, r execRequest, _ io.Reader, out io.Writer) int {
		if slices.Contains(r.Cmd, "config") {
			_, _ = io.WriteString(out, frame(1, `{"services":{`+services+`}}`))
		}
		if i := slices.Index(r.Cmd, "build"); i > 0 {
			built = r.Cmd[i+1:]
			return code
		}
		return 0
	}
	app := core.App{ID: "app_1", Slug: "shop", Source: core.SourceCompose}
	c := NewCompose(ComposeOptions{Docker: d, Dir: t.TempDir(), Store: &oneApp{apps: map[string]core.App{app.ID: app}}})
	r := core.BuildRequest{App: app, DeploymentID: "dep_1", Number: 1, Dir: writeFiles(t, t.TempDir(), map[string]string{"compose.yaml": "x"}), Adopt: map[string]string{"Web_1": web, "db": db, "gone": "x"}}
	artifact, err := c.Build(bg, r, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	_, v, err := c.load(artifact)
	if err != nil {
		t.Fatal(err)
	}
	ours := v.Images["Web_1"]
	if !strings.HasPrefix(ours, "gocker/shop-web-1:adopted-") || v.Images["db"] != "postgres"+sum || v.Images["cache"] != "redis@sha256:"+s.pullSum || !slices.Equal(v.Built, []string{"Web_1"}) {
		t.Errorf("%+v", v)
	}
	if built != nil {
		t.Errorf("built %q again", built)
	}
	if err := c.RemoveArtifact(bg, artifact); err != nil || s.images[ours] != nil {
		t.Errorf("the adopted image is still there: %v", err)
	}

	services += `,"api":` + fromCode
	r.DeploymentID = "dep_2"
	if _, err = c.Build(bg, r, io.Discard); err != nil || !slices.Equal(built, []string{"api"}) {
		t.Errorf("built %q, %v", built, err)
	}
	// When the rest cannot be built, the adopted image does not stay behind.
	before := len(s.images)
	code, r.DeploymentID = 1, "dep_3"
	_, err = c.Build(bg, r, io.Discard)
	wantCode(t, err, "build_failed")
	if len(s.images) != before {
		t.Errorf("%d images instead of %d", len(s.images), before)
	}
}
