package compose

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// File is a project the way Docker Compose itself reads it: every variable, file and short form is worked out, and
// every path is a full one. It comes from "docker compose config --format json".
type File struct{ doc map[string]any }

type object = map[string]any

// Parse takes the answer of Compose.
func Parse(raw []byte) (*File, error) {
	in := json.NewDecoder(bytes.NewReader(raw))
	in.UseNumber() // nothing may change just because we looked at it
	f := &File{}
	if err := in.Decode(&f.doc); err != nil {
		return nil, fmt.Errorf("the answer of Compose is not understood: %w", err)
	}
	if len(f.services()) == 0 {
		return nil, errNoServices
	}
	for name := range f.services() {
		if !ServiceName.MatchString(name) {
			return nil, fmt.Errorf("service %q", name)
		}
	}
	return f, nil
}

// JSON is the file for Compose. JSON is YAML, too.
func (f *File) JSON() ([]byte, error) { return json.Marshal(f.doc) }

func child(o object, key string) object {
	c, _ := o[key].(object)
	return c
}

func list(o object, key string) []any {
	l, _ := o[key].([]any)
	return l
}

// text returns a value as Docker will see it: Compose writes every $ twice, because it reads its own answer again.
func text(o object, key string) string {
	if o[key] == nil {
		return ""
	}
	return strings.ReplaceAll(fmt.Sprint(o[key]), "$$", "$")
}

func yes(o object, key string) bool { return text(o, key) == "true" }

func number(o object, key string) int {
	n, _ := strconv.Atoi(text(o, key))
	return n
}

func (f *File) services() object { return child(f.doc, "services") }

func (f *File) service(name string) object { return child(f.services(), name) }

// Services lists the names of the services.
func (f *File) Services() []string { return slices.Sorted(maps.Keys(f.services())) }

// Built tells whether a service is built from code of the project.
func (f *File) Built(service string) bool { return f.service(service)["build"] != nil }

// Image is the image a service names.
func (f *File) Image(service string) string { return text(f.service(service), "image") }

// Needs lists the variables that Compose reads only when it starts the containers.
func (f *File) Needs() []string {
	var out []string
	for _, kind := range []string{"secrets", "configs"} {
		for name := range child(f.doc, kind) {
			if v := text(child(child(f.doc, kind), name), "environment"); v != "" && !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
	}
	slices.Sort(out)
	return out
}

// Parts describes the services for people.
func (f *File) Parts() []Part {
	out := []Part{}
	for _, name := range f.Services() {
		p := Part{Name: name, Ports: f.ports(name)}
		if !f.Built(name) {
			p.Image = f.Image(name)
		}
		out = append(out, p)
	}
	return out
}

// ports are the TCP ports a service listens on, as far as the file says so.
func (f *File) ports(service string) []int {
	out := []int{}
	for _, key := range []string{"ports", "expose"} {
		for _, v := range list(f.service(service), key) {
			if n := target(v); n > 0 && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	return out
}

// Bind is a file or folder of the machine that a container sees.
type Bind struct {
	Service, Source string
	ReadOnly        bool
}

// Binds lists them, also those that stand for secrets and configs.
func (f *File) Binds() []Bind {
	var out []Bind
	for _, name := range f.Services() {
		s := f.service(name)
		for _, v := range list(s, "volumes") {
			if m, _ := v.(object); text(m, "type") == "bind" {
				out = append(out, Bind{name, path.Clean(text(m, "source")), yes(m, "read_only")})
			}
		}
		for _, kind := range []string{"secrets", "configs"} {
			for _, v := range list(s, kind) {
				m, _ := v.(object)
				if file := text(child(child(f.doc, kind), text(m, "source")), "file"); file != "" {
					out = append(out, Bind{name, path.Clean(file), true})
				}
			}
		}
	}
	return out
}

// Within tells whether a full path lies in dir, and where.
func Within(dir, p string) (rel string, ok bool) {
	p, dir = path.Clean(p), path.Clean(dir)
	if p == dir {
		return ".", path.IsAbs(p)
	}
	rel, ok = strings.CutPrefix(p, strings.TrimSuffix(dir, "/")+"/")
	return rel, ok
}

// Store is a named storage of the project.
type Store struct{ Key, Name string }

// FilesStore is the storage in which the files of a project lie. No storage of the project itself gets this name.
const FilesStore = "compose-files"

var plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,39}$`)

// StoreName is the name under which the panel keeps a storage of the project.
func StoreName(key string) string {
	if plainName.MatchString(key) && key != FilesStore {
		return key
	}
	sum := fnv.New32a()
	_, _ = sum.Write([]byte(key))
	clean := strings.Trim(regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(key, "-"), "-_")
	return strings.TrimPrefix(fmt.Sprintf("%s-%08x", clean[:min(len(clean), 30)], sum.Sum32()), "-")
}

// Stores lists the storage that the panel looks after: everything the project does not take from somewhere else.
func (f *File) Stores() []Store {
	var out []Store
	all := child(f.doc, "volumes")
	for _, key := range slices.Sorted(maps.Keys(all)) {
		if v, _ := all[key].(object); !foreignStore(v) {
			out = append(out, Store{key, StoreName(key)})
		}
	}
	return out
}

func foreignStore(v object) bool {
	d := text(v, "driver")
	return yes(v, "external") || (d != "" && d != "local") || len(child(v, "driver_opts")) > 0
}

// Setup tells how a project becomes an app.
type Setup struct {
	Literal bool // the file is trusted: nothing is taken away from it
	Kept    bool // an existing project that keeps all its names
	Labels  map[string]string
	Service string                      // label that gets the name of the service
	Files   func(service string) string // label value that changes when files change which the service sees
	FileKey string
	Serve   map[string][]int         // ports by service that this machine must reach
	Images  map[string]string        // what runs, by service; "" leaves the image alone
	Store   func(name string) string // the name of a storage on the engine

	BuildLabels map[string]string
}

// droppedCaps are the same rights that every other app of the panel does without.
var droppedCaps = []string{"MKNOD", "NET_RAW", "AUDIT_WRITE", "SETFCAP"}

// Wire changes the project so that it runs as an app: with our marks, without fixed names and open ports, and with an
// address on this machine for every port somebody has to reach.
func (f *File) Wire(s Setup) error {
	for name := range s.Serve {
		if f.service(name) == nil {
			return fmt.Errorf("%w: %s", ErrNoService, name)
		}
	}
	serve := map[string][]int{}
	for _, name := range slices.Sorted(maps.Keys(s.Serve)) {
		at := f.carrier(name)
		for _, n := range s.Serve[name] {
			if !slices.Contains(serve[at], n) {
				serve[at] = append(serve[at], n)
			}
		}
	}
	s.Serve = serve
	for _, name := range f.Services() {
		f.wireService(name, s)
	}
	for _, key := range []string{"name", "version"} {
		delete(f.doc, key)
	}
	if s.Kept {
		return nil
	}
	stores := child(f.doc, "volumes")
	for _, v := range f.Stores() {
		stores[v.Key] = object{"name": s.Store(v.Name), "external": true} // made by us, with our own marks
	}
	if !s.Literal {
		for _, v := range child(f.doc, "networks") {
			if n, ok := v.(object); ok {
				delete(n, "name") // it gets one that no other project has
			}
		}
	}
	return nil
}

// ErrNoService tells that the file does not have a service that something else counts on.
var ErrNoService = errors.New("the compose file has no such service")

func (f *File) wireService(name string, s Setup) {
	svc := f.service(name)
	for _, key := range []string{"profiles", "env_file", "label_file", "develop", "attach", "pull_policy", "extends"} {
		delete(svc, key) // they had their effect already, or have none here
	}
	labels := object{}
	for k, v := range child(svc, "labels") {
		if !strings.HasPrefix(k, "dev.gocker.") && !strings.HasPrefix(k, "com.docker.compose.") {
			labels[k] = v
		}
	}
	for k, v := range s.Labels {
		labels[k] = v
	}
	labels[s.Service] = name
	if s.Files != nil {
		if sum := s.Files(name); sum != "" {
			labels[s.FileKey] = sum
		}
	}
	svc["labels"] = labels
	if image := s.Images[name]; image != "" {
		svc["image"] = image
	}
	if b := child(svc, "build"); b != nil {
		delete(b, "tags") // they could take the name of an image that another app uses
		marks := child(b, "labels")
		if marks == nil {
			marks = object{}
		}
		for k, v := range s.BuildLabels {
			marks[k] = v
		}
		b["labels"] = marks
	}
	f.wirePorts(name, s)
	if s.Kept || s.Literal {
		return
	}
	delete(svc, "container_name") // two apps may use the same
	svc["cap_drop"] = union(list(svc, "cap_drop"), droppedCaps...)
	svc["security_opt"] = union(list(svc, "security_opt"), "no-new-privileges:true")
	limits := child(child(child(svc, "deploy"), "resources"), "limits")
	if svc["pids_limit"] == nil && limits["pids"] == nil {
		svc["pids_limit"] = 512
	}
	if child(svc, "logging") == nil {
		svc["logging"] = object{"driver": "json-file", "options": object{"max-size": "10m", "max-file": "3"}}
	}
}

func union(have []any, more ...string) []any {
	for _, m := range more {
		if !slices.ContainsFunc(have, func(v any) bool { return strings.EqualFold(fmt.Sprint(v), m) }) {
			have = append(have, m)
		}
	}
	return have
}

// carrier is the service whose network a service uses. Only that one can have ports.
func (f *File) carrier(name string) string {
	for range len(f.services()) {
		next, shared := strings.CutPrefix(text(f.service(name), "network_mode"), "service:")
		if !shared || f.service(next) == nil {
			break
		}
		name = next
	}
	return name
}

const maxPorts = 20 // of one service that get an address on this machine

// wirePorts publishes ports only on this machine, unless the file is trusted: Docker opens a port to everybody, past
// the firewall of the machine.
func (f *File) wirePorts(name string, s Setup) {
	svc := f.service(name)
	if m := text(svc, "network_mode"); m != "" && m != "bridge" {
		if !s.Literal && !s.Kept {
			delete(svc, "ports")
		}
		return // it has no ports of its own
	}
	want := slices.Clone(s.Serve[name])
	var ports []any
	if s.Literal || s.Kept {
		ports = list(svc, "ports")
		want = slices.DeleteFunc(want, func(n int) bool { return slices.ContainsFunc(ports, func(v any) bool { return local(v, n) }) })
	} else {
		for _, n := range f.ports(name) {
			if !slices.Contains(want, n) && len(want) < maxPorts {
				want = append(want, n)
			}
		}
	}
	for _, n := range want { // without a number the engine picks a free one
		ports = append(ports, object{"mode": "ingress", "target": n, "protocol": "tcp", "host_ip": "127.0.0.1"})
	}
	if len(ports) == 0 {
		delete(svc, "ports")
		return
	}
	svc["ports"] = ports
}

// local tells whether an entry of "ports" already makes port n reachable from this machine.
func local(v any, n int) bool {
	p, _ := v.(object)
	ip := text(p, "host_ip")
	return target(v) == n && (ip == "" || ip == "0.0.0.0" || ip == "127.0.0.1" || ip == "::")
}

// Finished is the file for starting: the images are there, so nothing is built any more.
func (f *File) Finished() {
	for _, name := range f.Services() {
		delete(f.service(name), "build")
	}
}

// named are the variables a service sets itself. As people write them they are a list or a map.
func named(service object) map[string]bool {
	keys := map[string]bool{}
	for k := range child(service, "environment") {
		keys[k] = true
	}
	for _, v := range list(service, "environment") {
		k, _, _ := strings.Cut(fmt.Sprint(v), "=")
		keys[k] = true
	}
	return keys
}

// Override gives the services that read the file env by themselves the variables of the panel instead. raw is the same
// project before such files were read and variables filled in: what it names itself stays.
func (f *File) Override(raw *File, env string, with map[string]string) {
	for _, name := range f.Services() {
		reads := false
		for _, v := range list(raw.service(name), "env_file") {
			m, _ := v.(object)
			reads = reads || path.Clean(text(m, "path")) == path.Clean(env)
		}
		if !reads {
			continue
		}
		svc, own := f.service(name), named(raw.service(name))
		all := child(svc, "environment")
		if all == nil {
			all = object{}
		}
		for k, v := range with {
			if !own[k] {
				all[k] = strings.ReplaceAll(v, "$", "$$")
			}
		}
		svc["environment"] = all
	}
}
