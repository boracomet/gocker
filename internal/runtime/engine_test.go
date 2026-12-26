package runtime

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeEngine answers like the Docker Engine API, from memory.
type fakeEngine struct {
	platform string // like "Docker Desktop 4.87.0"
	isolate  string // that option of the network that was made last
	noStrict bool   // an old Podman, which does not know it
	t        *testing.T
	srv      *httptest.Server

	mu              sync.Mutex
	calls           []string // "METHOD /path", without the version
	headers         map[string]http.Header
	queries         map[string]string
	api, minAPI, os string
	component       string
	next            int
	containers      map[string]*fakeContainer
	volumes         map[string]labels
	images          map[string]*image // by reference
	networks        map[string]bool
	netLabels       map[string]labels
	full            string            // why no network can be made any more
	portless        bool              // a container loses its port when it leaves a network
	grouped         map[string]labels // networks of compose projects
	sizes           map[string]int64  // of volumes
	user            string            // of every created container
	archives        map[string][]byte // what GET archive returns, by path
	pathStats       map[string]string // what HEAD archive tells, by path
	put             map[string][]byte // what PUT archive received, by container
	configs         map[string]string // files put there one by one: "0644 /path" and their content
	putError        string
	pullStream      string
	buildReply      string
	built           []byte
	startError      string
	waitCode        int
	logs            func(w http.ResponseWriter, r *http.Request)
	stats           []string
	pullID, pullSum string // what a download brings
	digestName      string // under which the engine lists it, when that differs from the name asked for
	inUse           string // an image that cannot be deleted
	hang            string // requests that begin like this are never answered
	warnings        []string
	exec            func(id string, r execRequest, in io.Reader, out io.Writer) int // runs a command
	execs           map[string]*fakeExec
}

// ownImage is an image that this panel built for an app.
func ownImage(panel, app string, volumes ...string) *image {
	i := &image{ID: "sha256:" + app}
	i.Config.Labels = labels{labelImagePanel: panel, labelImageApp: app}
	i.Config.Volumes = map[string]struct{}{}
	for _, v := range volumes {
		i.Config.Volumes[v] = struct{}{}
	}
	return i
}

// find also knows gocker/blog:3-<random> when a test only gave gocker/blog:3.
func (f *fakeEngine) find(ref string) *image {
	if i := f.images[ref]; i != nil || !strings.HasPrefix(ref, imagePrefix) {
		return i
	}
	name, random, _ := strings.Cut(ref[strings.LastIndex(ref, ":"):], "-")
	if random == "" {
		return nil
	}
	return f.images[ref[:strings.LastIndex(ref, ":")]+name]
}

type fakeContainer struct {
	req     createRequest
	name    string
	running bool
	port    int
	nets    map[string][]string // its networks with its names there
	started time.Time
	image   string // its id
}

func newFakeEngine(t *testing.T) *fakeEngine {
	f := &fakeEngine{t: t, api: "1.51", minAPI: "1.24", os: "linux", component: "Engine", containers: map[string]*fakeContainer{},
		volumes: map[string]labels{}, images: map[string]*image{}, archives: map[string][]byte{}, put: map[string][]byte{}, configs: map[string]string{}, queries: map[string]string{}, headers: map[string]http.Header{},
		networks: map[string]bool{}, netLabels: map[string]labels{}, pullID: "sha256:new", pullSum: strings.Repeat("ab", 32)}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeEngine) driver(dir string) *Docker {
	d := NewDocker(DockerOptions{Host: "tcp://" + strings.TrimPrefix(f.srv.URL, "http://"), Dir: dir})
	d.sampleGap = time.Millisecond
	d.cli = func(ctxT) string { return "" }
	return d
}

func (f *fakeEngine) did(call string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, call) })
}

func (f *fakeEngine) forget() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

func (f *fakeEngine) add(l labels) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addLocked(createRequest{Labels: l}, "")
}

func (f *fakeEngine) addLocked(r createRequest, name string) string {
	f.next++
	id := fmt.Sprintf("%064x", f.next)
	c := &fakeContainer{req: r, name: name, started: time.Unix(1700000000, 5).UTC()}
	if r.NetworkingConfig != nil {
		c.nets = map[string][]string{}
		for name, e := range r.NetworkingConfig.EndpointsConfig {
			c.nets[name] = e.Aliases
		}
	}
	f.containers[id] = c
	return id
}

func (f *fakeEngine) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if rest, ok := strings.CutPrefix(path, "/v1."); ok {
		_, rest, _ = strings.Cut(rest, "/")
		path = "/" + rest
	} else if path != "/version" {
		f.t.Errorf("%s has no API version", path)
	}
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hang != "" && strings.HasPrefix(r.Method+" "+path, f.hang) {
		f.mu.Unlock()
		<-r.Context().Done()
		f.mu.Lock()
		return
	}
	f.calls = append(f.calls, r.Method+" "+path)
	f.queries[r.Method+" "+path] = r.URL.RawQuery
	f.headers[r.Method+" "+path] = r.Header
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if v != nil {
			_ = json.NewEncoder(w).Encode(v)
		}
	}
	missing := func() { reply(404, map[string]string{"message": "No such thing"}) }
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	switch {
	case path == "/version":
		reply(200, map[string]any{"Version": "29.1", "ApiVersion": f.api, "MinAPIVersion": f.minAPI, "Os": f.os, "Platform": map[string]string{"Name": f.platform}, "Components": []map[string]string{{"Name": f.component}}})
	case path == "/_ping":
		reply(200, nil)
	case path == "/info":
		reply(200, map[string]any{"NCPU": 2, "MemoryLimit": true})
	case path == "/networks/create":
		var n struct {
			Name    string
			Labels  labels
			Options map[string]string
		}
		_ = json.Unmarshal(body, &n)
		if f.full != "" {
			reply(500, map[string]string{"message": f.full})
			return
		}
		if f.noStrict && n.Options["isolate"] != "" {
			reply(500, map[string]string{"message": "failed to parse isolate option"})
			return
		}
		f.networks[n.Name], f.netLabels[n.Name], f.isolate = true, n.Labels, n.Options["isolate"]
		reply(201, nil)
	case path == "/networks":
		out := []map[string]any{}
		for id, l := range f.grouped {
			out = append(out, map[string]any{"Id": id, "Labels": l})
		}
		for name, l := range f.netLabels {
			out = append(out, map[string]any{"Id": name, "Name": name, "Labels": l})
		}
		reply(200, out)
	case parts[0] == "networks" && r.Method == "DELETE":
		for _, c := range f.containers {
			if _, in := c.nets[parts[1]]; in && c.running {
				reply(403, map[string]string{"message": "network has active endpoints"})
				return
			}
		}
		delete(f.grouped, parts[1])
		delete(f.networks, parts[1])
		delete(f.netLabels, parts[1])
		reply(204, nil)
	case path == "/system/df":
		var out []map[string]any
		for name, n := range f.sizes {
			out = append(out, map[string]any{"Name": name, "UsageData": map[string]int64{"Size": n}})
		}
		reply(200, map[string]any{"Volumes": out})
	case parts[0] == "networks":
		if !f.networks[parts[1]] {
			missing()
			return
		}
		if len(parts) == 3 {
			var in struct {
				Container      string
				EndpointConfig endpoint
			}
			_ = json.Unmarshal(body, &in)
			c := f.containers[in.Container]
			if c == nil {
				missing()
				return
			}
			if parts[2] == "connect" {
				if c.nets == nil {
					c.nets = map[string][]string{}
				}
				c.nets[parts[1]] = in.EndpointConfig.Aliases
			} else {
				delete(c.nets, parts[1])
				if c.port++; f.portless {
					c.port = 0
				}
			}
		}
		reply(200, map[string]string{"Name": parts[1]})
	case path == "/volumes":
		var out []map[string]any
		for name, l := range f.volumes {
			out = append(out, map[string]any{"Name": name, "Labels": l})
		}
		reply(200, map[string]any{"Volumes": out})
	case path == "/volumes/create":
		var v struct {
			Name   string
			Labels labels
		}
		_ = json.Unmarshal(body, &v)
		f.volumes[v.Name] = v.Labels
		reply(201, v)
	case parts[0] == "volumes":
		l, ok := f.volumes[parts[1]]
		switch {
		case !ok:
			missing()
		case r.Method == "DELETE":
			delete(f.volumes, parts[1])
			reply(204, nil)
		default:
			reply(200, map[string]any{"Name": parts[1], "Labels": l})
		}
	case path == "/build":
		f.built = body
		io.WriteString(w, f.buildReply)
	case path == "/images/prune":
		reply(200, nil)
	case path == "/images/json":
		out := []map[string]any{}
		for ref, i := range f.images {
			if !strings.Contains(ref, "@") {
				out = append(out, map[string]any{"Id": i.ID, "RepoTags": []string{ref}})
			}
		}
		reply(200, out)
	case path == "/auth":
		var l map[string]string
		_ = json.Unmarshal(body, &l)
		if l["password"] != "right" {
			reply(401, map[string]string{"message": "unauthorized: incorrect username or password"})
			return
		}
		reply(200, map[string]string{"Status": "Login Succeeded"})
	case path == "/images/create":
		if strings.HasPrefix(f.pullStream, "{") {
			io.WriteString(w, f.pullStream)
			if !strings.Contains(f.pullStream, "errorDetail") {
				ref := r.URL.Query().Get("fromImage") + ":" + r.URL.Query().Get("tag")
				name := r.URL.Query().Get("fromImage")
				if f.digestName != "" {
					name = f.digestName
				}
				i := &image{ID: f.pullID, RepoDigests: []string{"other@sha256:" + strings.Repeat("00", 32), name + "@sha256:" + f.pullSum}}
				f.images[ref] = i
				f.images[i.RepoDigests[1]] = i
				f.images[strings.Replace(ref, ":sha256:", "@sha256:", 1)] = i
			}
			return
		}
		reply(404, map[string]string{"message": f.pullStream})
	case parts[0] == "images":
		ref := strings.TrimSuffix(strings.TrimPrefix(path, "/images/"), "/json")
		i := f.find(ref)
		switch {
		case i == nil:
			missing()
		case r.Method == "DELETE" && ref == f.inUse:
			reply(409, map[string]string{"message": "image is being used"})
		case r.Method == "DELETE":
			f.untag(ref, i)
			reply(200, []string{})
		default:
			reply(200, i)
		}
	case path == "/containers/create":
		var c createRequest
		if err := json.Unmarshal(body, &c); err != nil {
			f.t.Error(err)
		}
		if f.find(c.Image) == nil {
			reply(404, map[string]string{"message": "No such image: " + c.Image})
			return
		}
		id := f.addLocked(c, r.URL.Query().Get("name"))
		f.containers[id].image = f.find(c.Image).ID
		reply(201, map[string]any{"Id": id, "Warnings": f.warnings})
	case path == "/containers/json":
		out := []map[string]any{}
		for id, c := range f.containers {
			var mounts []map[string]string
			nets := map[string]any{}
			for name := range c.nets {
				nets[name] = map[string]any{}
			}
			for _, m := range c.req.HostConfig.Mounts {
				mounts = append(mounts, map[string]string{"Name": m.Source})
			}
			if c.running || r.URL.Query().Get("all") == "1" {
				out = append(out, map[string]any{"Id": id, "Labels": c.req.Labels, "NetworkSettings": map[string]any{"Networks": nets}, "HostConfig": map[string]any{"NetworkMode": c.req.HostConfig.NetworkMode}, "Created": 1, "Mounts": mounts, "State": map[bool]string{true: "running", false: "exited"}[c.running], "Status": map[bool]string{true: "Up 2 hours", false: "Exited (0) 2 hours ago"}[c.running],
					"Ports": []map[string]any{{"PrivatePort": 80, "PublicPort": c.port, "Type": "tcp"}}})
			}
		}
		reply(200, out)
	case parts[0] == "exec":
		f.serveExec(w, r, parts, body, reply)
	case parts[0] == "containers":
		f.container(w, r, parts, body, reply, missing)
	default:
		f.t.Errorf("unexpected request %s %s", r.Method, path)
		missing()
	}
}

// untag follows the engine: the last tag takes the digests with it, but a digest alone leaves the tags.
func (f *fakeEngine) untag(ref string, i *image) {
	delete(f.images, ref)
	for name, other := range f.images {
		if other.ID == i.ID && !strings.Contains(name, "@") {
			return
		}
	}
	if !strings.Contains(ref, "@") {
		for name, other := range f.images {
			if other.ID == i.ID {
				delete(f.images, name)
			}
		}
	}
}

type fakeExec struct {
	container string
	req       execRequest
	code      int
	sizes     []string
}

// serveExec answers /exec/{id}/start, json and resize.
func (f *fakeEngine) serveExec(w http.ResponseWriter, r *http.Request, parts []string, body []byte, reply func(int, any)) {
	x := f.execs[parts[1]]
	switch parts[2] {
	case "resize":
		x.sizes = append(x.sizes, r.URL.Query().Get("h")+"x"+r.URL.Query().Get("w"))
		reply(200, nil)
	case "json":
		reply(200, map[string]any{"Running": x.code < 0, "ExitCode": max(x.code, 0)})
	case "start":
		if strings.Contains(string(body), `"Detach":true`) { // nobody waits for it
			x.code = 0
			reply(200, nil)
			return
		}
		if !strings.Contains(string(body), `"Detach":false`) || r.Header.Get("Upgrade") != "tcp" {
			f.t.Errorf("start with %s", body)
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			f.t.Error(err)
			return
		}
		f.mu.Unlock()
		defer f.mu.Lock()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.raw-stream\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		code := f.exec(x.container, x.req, buf, conn)
		f.mu.Lock()
		x.code = code
		f.mu.Unlock()
		_ = conn.Close()
	}
}

func (f *fakeEngine) container(w http.ResponseWriter, r *http.Request, parts []string, body []byte, reply func(int, any), missing func()) {
	id := parts[1]
	for other, c := range f.containers { // the engine also knows them by name
		if c.name != "" && c.name == id {
			id = other
		}
	}
	c := f.containers[id]
	if c == nil {
		missing()
		return
	}
	action := ""
	if len(parts) > 2 {
		action = parts[2]
	}
	switch {
	case r.Method == "DELETE":
		delete(f.containers, id)
		reply(204, nil)
	case action == "json":
		reply(200, f.inspect(id, c))
	case action == "rename":
		c.name = r.URL.Query().Get("name")
		reply(204, nil)
	case action == "start" || action == "restart":
		if f.startError != "" {
			reply(400, map[string]string{"message": f.startError})
			return
		}
		c.running, c.port = true, 40000+f.next
		f.next++
		reply(204, nil)
	case action == "stop":
		if !c.running {
			reply(304, nil)
			return
		}
		c.running = false
		reply(204, nil)
	case action == "wait":
		reply(200, map[string]int{"StatusCode": f.waitCode})
	case action == "archive" && r.Method == "PUT":
		if f.putError != "" {
			reply(400, map[string]string{"message": f.putError})
			return
		}
		if r.URL.Query().Get("noOverwriteDirNonDir") == "1" {
			if c.running {
				f.t.Error("a file came after the start")
			}
			tr := tar.NewReader(bytes.NewReader(body))
			for h, err := tr.Next(); err == nil; h, err = tr.Next() {
				text, _ := io.ReadAll(tr)
				f.configs[fmt.Sprintf("%04o %s", h.Mode, path.Join(r.URL.Query().Get("path"), h.Name))] = string(text)
			}
		} else {
			f.put[id] = body
		}
		reply(200, nil)
	case action == "archive" && r.Method == "HEAD":
		s, ok := f.pathStats[r.URL.Query().Get("path")]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("X-Docker-Container-Path-Stat", base64.StdEncoding.EncodeToString([]byte(s)))
	case action == "archive":
		a, ok := f.archives[r.URL.Query().Get("path")]
		if !ok {
			missing()
			return
		}
		_, _ = w.Write(a)
	case action == "logs":
		f.mu.Unlock() // it may stay open while the test goes on
		defer f.mu.Lock()
		f.logs(w, r)
	case action == "exec":
		var r execRequest
		if err := json.Unmarshal(body, &r); err != nil {
			f.t.Error(err)
		}
		f.next++
		eid := fmt.Sprintf("%064x", f.next)
		if f.execs == nil {
			f.execs = map[string]*fakeExec{}
		}
		f.execs[eid] = &fakeExec{container: id, req: r, code: -1}
		reply(201, map[string]string{"Id": eid})
	case action == "stats":
		s := f.stats[0]
		f.stats = f.stats[1:]
		io.WriteString(w, s)
	default:
		f.t.Errorf("unexpected %s %v", r.Method, parts)
		missing()
	}
}

func (f *fakeEngine) inspect(id string, c *fakeContainer) map[string]any {
	ports := map[string]any{}
	if c.running && c.port > 0 {
		for p := range c.req.HostConfig.PortBindings {
			ports[p] = []portBinding{{HostIp: "127.0.0.1", HostPort: fmt.Sprint(c.port)}}
		}
		ports["9999/tcp"] = nil // exposed by the image, not published
	}
	nets := map[string]any{}
	for name, aliases := range c.nets {
		nets[name] = map[string]any{"Aliases": aliases}
	}
	return map[string]any{
		"Id": id, "RestartCount": 2, "Image": c.image,
		"State":           map[string]any{"Running": c.running, "ExitCode": 0, "StartedAt": c.started},
		"Config":          map[string]any{"Labels": c.req.Labels, "User": f.user},
		"HostConfig":      map[string]any{"Memory": c.req.HostConfig.Memory},
		"NetworkSettings": map[string]any{"Ports": ports, "Networks": nets},
	}
}

func frame(stream byte, text string) string {
	n := len(text)
	return string([]byte{stream, 0, 0, 0, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}) + text
}

func tarHeaders(t *testing.T, raw []byte) map[string]tar.Header {
	t.Helper()
	out := map[string]tar.Header{}
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = *h
	}
}
