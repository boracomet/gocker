package movein

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// serviceOf is what the compose file calls a container.
func serviceOf(c core.Neighbor, host string) string {
	if c.Service != "" {
		return strings.TrimPrefix(c.Service, host+"_")
	}
	return c.Labels["com.docker.compose.service"]
}

// project takes over an app of several containers.
func (h *Holding) project(live []core.Neighbor) {
	parts := map[string]core.Neighbor{}
	for _, c := range live {
		name := serviceOf(c, h.Host)
		if _, ok := parts[name]; !ok && name != "" && !strings.EqualFold(c.Labels["com.docker.compose.oneoff"], "true") {
			parts[name] = c
		}
	}
	if h.Source == core.SourceGit && h.Compose.Text != "" && h.needsText(live) {
		h.Item = h.typed()
		h.note(core.T(
			"Its compose file asks for things of the old panel. So it is kept here from now on, and changes in the repository do not come by themselves.",
			"Compose dosyası eski panele ait şeyler istiyor. Bu yüzden artık burada tutulur, depodaki değişiklikler kendiliğinden gelmez."))
	}
	h.fill(live)
	var doc yaml.MapSlice
	if h.Compose.Text != "" && yaml.UnmarshalWithOptions([]byte(h.Compose.Text), &doc, yaml.UseOrderedMap()) != nil {
		doc = nil // the reader of compose files says what is wrong with it
	}
	once(doc)
	services, _ := value(doc, "services").(yaml.MapSlice)
	h.Adopt = map[string]string{}
	for name, c := range parts {
		h.Adopt[inText(services, name)] = c.ID
	}
	p := &project{Holding: h, doc: doc, typed: h.Source == core.SourceCompose && doc != nil, env: map[string]string{"COMPOSE_PROJECT_NAME": h.Host}, files: map[string]string{}}
	for _, v := range h.Env {
		p.env[v.Key] = v.Value
	}
	for _, name := range slices.Sorted(keysOf(parts)) {
		p.service(inText(services, name), parts[name])
	}
	if p.typed {
		p.apart()
		if out, err := yaml.Marshal(p.doc); err == nil {
			h.Compose.Text = string(out)
		}
	}
	if len(h.Copies) > 0 {
		// A folder is emptied before its copy arrives, so the ones inside of others come after them.
		slices.SortStableFunc(h.Copies, func(a, b Copy) int {
			return cmp.Or(strings.Compare(a.Volume, b.Volume), strings.Compare(a.Into, b.Into))
		})
		if h.forget(noteFiles, noteData); !p.lost {
			h.forget(noteMade)
		}
	}
	h.forget(noteProject) // on the same machine its storage comes along
	p.reaches(live)
}

// inText finds the service of the file. Dokploy can put a random part behind its name.
func inText(services yaml.MapSlice, name string) string {
	best := ""
	for _, s := range services {
		key := fmt.Sprint(s.Key)
		if key == name {
			return name
		}
		if strings.HasPrefix(name, key+"-") && len(key) > len(best) {
			best = key
		}
	}
	return cmp.Or(best, name)
}

// needsText tells whether the file of a repository cannot work here the way it is.
func (h *Holding) needsText(live []core.Neighbor) bool {
	return hasTheirs(h.Compose.Text) || slices.ContainsFunc(live, func(c core.Neighbor) bool {
		return slices.ContainsFunc(c.Mounts, func(m core.NeighborMount) bool {
			return m.Kind == core.MountBind && below(m.Source, "/etc/dokploy/compose/"+h.Host+"/files")
		})
	})
}

func (h *Holding) typed() Item {
	i := h.Item
	i.Notes = slices.Clone(i.Notes)
	i.setCompose(i.Compose.Text)
	i.Compose.File, i.Repo, i.RepoKey, i.App.Branch = "", "", "", ""
	i.forget(noteTheirNetwork)
	return i
}

// Typed is the same project with its compose file kept here instead of in its repository. Its files lie elsewhere then,
// so this changes more than the source. It is false when nobody could read the file.
func (h Holding) Typed() (Holding, bool) {
	if h.Kind != KindCompose || h.told.Compose.Text == "" {
		return h, false
	}
	told := h.told
	was := Holding{Item: told}
	return hold(was.typed(), h.near, h.apps), true
}

// fill takes the values from the containers that the old panel did not tell.
func (h *Holding) fill(live []core.Neighbor) {
	for n := range h.Env {
		v := &h.Env[n]
		if v.Value != "" && !strings.Contains(v.Value, "{{") {
			continue
		}
		for _, c := range live {
			if real := c.Env[v.Key]; real != "" {
				v.Value, v.Secret = real, v.Secret || private(v.Key, real)
				break
			}
		}
	}
	h.opened()
}

// project is a compose project while its file is made to say what really runs.
type project struct {
	*Holding
	doc   yaml.MapSlice
	typed bool // we may change the file
	env   map[string]string
	files map[string]string // where files of the machine go, by where they were
	lost  bool              // some of the files could not be found
}

func value(m yaml.MapSlice, key string) any {
	for _, x := range m {
		if x.Key == key {
			return x.Value
		}
	}
	return nil
}

func set(m yaml.MapSlice, key string, v any) yaml.MapSlice {
	for n := range m {
		if m[n].Key == key {
			m[n].Value = v
			return m
		}
	}
	return append(m, yaml.MapItem{Key: key, Value: v})
}

func without(m yaml.MapSlice, key string) yaml.MapSlice {
	return slices.DeleteFunc(m, func(x yaml.MapItem) bool { return x.Key == key })
}

// stored is one entry under "volumes" of a service.
type stored struct{ source, target string }

func (p *project) stored(v any) (s stored) {
	switch v := v.(type) {
	case string:
		at := strings.Split(p.settled(v), ":")
		if len(at) == 1 {
			return stored{"", path.Clean(at[0])}
		}
		return stored{at[0], path.Clean(at[1])}
	case yaml.MapSlice:
		return stored{p.settled(word(value(v, "source"))), path.Clean(p.settled(word(value(v, "target"))))}
	}
	return s
}

func word(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

// moved is an entry with another source.
func moved(v any, source string) any {
	switch v := v.(type) {
	case string:
		// The source can hold a variable with a ":" in it.
		depth := 0
		for n := range len(v) {
			switch {
			case v[n] == '{':
				depth++
			case v[n] == '}':
				depth--
			case v[n] == ':' && depth == 0:
				return source + v[n:]
			}
		}
		return source + ":" + v
	case yaml.MapSlice:
		return set(slices.Clone(v), "source", source)
	}
	return v
}

func (p *project) service(name string, c core.Neighbor) {
	services, _ := value(p.doc, "services").(yaml.MapSlice)
	s, inFile := value(services, name).(yaml.MapSlice)
	list, _ := value(s, "volumes").([]any)
	list = slices.Clone(list)
	for _, m := range c.Mounts {
		m.Path = path.Clean(m.Path)
		at := slices.IndexFunc(list, func(v any) bool { return p.stored(v).target == m.Path })
		if at < 0 && p.shares(c, m) {
			continue // a secret or a setting, which has a place of its own in the file
		}
		source := ""
		if at >= 0 {
			source = p.stored(list[at]).source
		}
		if source = p.keep(name, source, m, at >= 0); source == "" || !p.typed || !inFile {
			continue
		}
		if at >= 0 {
			list[at] = moved(list[at], source)
			continue
		}
		entry := yaml.MapSlice{{Key: "type", Value: m.Kind}, {Key: "source", Value: source}, {Key: "target", Value: m.Path}}
		if m.ReadOnly {
			entry = append(entry, yaml.MapItem{Key: "read_only", Value: true})
		}
		list = append(list, entry)
	}
	if !p.typed || !inFile {
		return
	}
	if len(list) > 0 {
		s = set(s, "volumes", list)
	}
	if env := p.environment(name, value(s, "environment"), c); len(env) > 0 {
		s = set(s, "environment", env)
	}
	s = without(s, "env_file") // everything it gave is above
	p.doc = set(p.doc, "services", set(services, name, s))
}

// shares tells whether a mount stands for one of the "secrets" or "configs" of the file.
func (p *project) shares(c core.Neighbor, m core.NeighborMount) bool {
	if m.Kind != core.MountBind {
		return false
	}
	for _, kind := range []string{"secrets", "configs"} {
		all, _ := value(p.doc, kind).(yaml.MapSlice)
		for _, x := range all {
			o, _ := x.Value.(yaml.MapSlice)
			if file := p.settled(word(value(o, "file"))); file != "" && p.absolute(file) == path.Clean(m.Source) {
				if into, ok := p.place(m); ok {
					p.take(m, compose.FilesStore, into)
					p.files[path.Clean(m.Source)] = into
				}
				return true
			}
		}
	}
	return false
}

// root is the folder of the machine in which the compose file lay.
func (p *project) root() string {
	if len(p.Old) > 0 {
		if dir := p.Old[0].Labels["com.docker.compose.project.working_dir"]; path.IsAbs(dir) && !below(dir, "/artifacts") {
			return path.Clean(dir)
		}
	}
	return p.told.root
}

func (p *project) absolute(file string) string {
	if path.IsAbs(file) {
		return path.Clean(file)
	}
	return path.Join(p.root(), file)
}

// place says where a file or folder of the machine goes among the files of the project.
func (p *project) place(m core.NeighborMount) (into string, ok bool) {
	from, dir := path.Clean(m.Source), ""
	if !p.typed {
		dir = path.Dir(p.Compose.File)
	}
	if into, ok := p.files[from]; ok {
		return into, true
	}
	inside := func(root string) (string, bool) {
		rel, in := compose.Within(root, from)
		if rel == "." {
			rel = ""
		}
		return rel, in && path.IsAbs(root)
	}
	if code := path.Join(p.told.folder, "code"); !p.typed && below(p.told.root, code) { // the whole repository lies there
		return inside(code)
	}
	if rel, in := inside(p.root()); in {
		if into = path.Join(dir, rel); into == "." {
			into = ""
		}
		return into, true
	}
	if rel, in := inside(p.told.folder); in && p.typed {
		return rel, true
	}
	if !p.typed || socket(m) || ofSystem(from) {
		return "", false
	}
	base := cmp.Or(strings.Trim(notFile.ReplaceAllString(path.Base(from), "-"), "-"), "data")
	for n := 1; ; n++ {
		into = "files/" + base
		if n > 1 {
			into = fmt.Sprintf("files/%d-%s", n, base)
		}
		if !slices.ContainsFunc(p.Copies, func(c Copy) bool { return c.Volume == compose.FilesStore && c.Into == into }) {
			return into, true
		}
	}
}

var notFile = lazyre.New(`[^A-Za-z0-9._-]+`)

func (p *project) take(m core.NeighborMount, volume, into string) {
	if !slices.ContainsFunc(p.Copies, func(c Copy) bool { return c.Volume == volume && c.Into == into }) {
		p.Copies = append(p.Copies, Copy{m, volume, into})
	}
}

// keep brings the storage of one mount along and returns what its source is called from now on.
func (p *project) keep(service, source string, m core.NeighborMount, written bool) string {
	if m.Kind == core.MountBind {
		into, ok := p.place(m)
		if !ok {
			return m.Source // it stays outside, and a person has to agree
		}
		p.files[path.Clean(m.Source)] = into
		p.take(m, compose.FilesStore, into)
		return "./" + into
	}
	key := source
	if !written || key == "" {
		if !p.typed && p.doc != nil {
			p.note(core.Tf("%s stores something at %s, but its compose file does not name that. It stays behind.",
				"%s, %s konumunda bir şey depoluyor ama compose dosyasında bu yazmıyor. O geride kalır.", service, m.Path))
			return ""
		}
		if key = service + "-" + cmp.Or(strings.Trim(notPlain.ReplaceAllString(strings.ToLower(path.Base(m.Path)), "-"), "-"), "data"); p.doc == nil {
			// Nobody could read the file. The old panel and Docker put the name of the project in front.
			key = strings.TrimPrefix(strings.TrimPrefix(m.Name, p.Host+"_"), p.Host+"-")
		}
	}
	p.take(m, compose.StoreName(key), "")
	if p.typed {
		all, _ := value(p.doc, "volumes").(yaml.MapSlice)
		p.doc = set(p.doc, "volumes", set(all, key, yaml.MapSlice{})) // one that belonged to nobody becomes its own
	}
	return key
}

// apart looks at the paths that no container could explain.
func (p *project) apart() {
	fix := func(file string) string {
		rel, theirs := strings.CutPrefix(file, "../files/")
		switch {
		case theirs:
			file = "./files/" + rel
		case path.IsAbs(file):
			if into, ok := p.files[path.Clean(file)]; ok {
				return "./" + into
			}
			return file
		}
		if !slices.ContainsFunc(p.Copies, func(c Copy) bool {
			return c.Volume == compose.FilesStore && below(path.Clean(file), path.Clean(c.Into))
		}) {
			p.lost = true
			p.note(noteMade)
		}
		return file
	}
	for _, kind := range []string{"secrets", "configs"} {
		all, _ := value(p.doc, kind).(yaml.MapSlice)
		for n := range all {
			if o, _ := all[n].Value.(yaml.MapSlice); word(value(o, "file")) != "" {
				all[n].Value = set(o, "file", fix(word(value(o, "file"))))
			}
		}
	}
	services, _ := value(p.doc, "services").(yaml.MapSlice)
	for n := range services {
		s, _ := services[n].Value.(yaml.MapSlice)
		list, _ := value(s, "volumes").([]any)
		for at := range list {
			if from := p.stored(list[at]).source; strings.HasPrefix(from, ".") {
				if to := fix(from); to != from {
					list[at] = moved(list[at], to)
				}
			}
		}
	}
}

// environment writes the variables of a service so that it gets exactly those that its container has.
func (p *project) environment(service string, was any, c core.Neighbor) (out yaml.MapSlice) {
	known := map[string]bool{}
	add := func(key string, raw any, given bool) {
		if known[key] {
			return
		}
		known[key] = true
		real, there := c.Env[key]
		if !there {
			if raw != nil || p.env[key] != "" { // it is new and has not been published yet
				out = append(out, yaml.MapItem{Key: key, Value: raw})
			}
			return
		}
		if given && raw != nil && p.settled(word(raw)) == real || given && raw == nil && p.env[key] == real {
			out = append(out, yaml.MapItem{Key: key, Value: raw})
			return
		}
		out = append(out, yaml.MapItem{Key: key, Value: p.say(service, key, real)})
	}
	switch was := was.(type) {
	case yaml.MapSlice:
		for _, x := range was {
			add(fmt.Sprint(x.Key), x.Value, true)
		}
	case []any:
		for _, x := range was {
			key, v, ok := strings.Cut(word(x), "=")
			if ok {
				add(key, v, true)
			} else {
				add(key, nil, true)
			}
		}
	}
	for _, key := range slices.Sorted(keysOf(c.OwnEnv)) {
		if v := c.OwnEnv[key]; !p.theirs(key, v) && !strings.HasPrefix(key, "SERVICE_NAME_") && !strings.ContainsRune(v, 0) {
			add(key, nil, false)
		}
	}
	return out
}

// say writes a value into the file. A secret goes to the variables of the app, where it is not shown.
func (p *project) say(service, key, real string) string {
	if real == "" {
		return ""
	}
	if v, ok := p.env[key]; ok && v == real {
		return "${" + key + "}"
	}
	if !private(key, real) || !envKey.MatchString(key) {
		return strings.ReplaceAll(real, "$", "$$")
	}
	name := key
	if _, taken := p.env[name]; taken {
		name = strings.ToUpper(strings.Trim(notPlain.ReplaceAllString(strings.ToLower(service), "_"), "_")) + "_" + key
		if v, taken := p.env[name]; !envKey.MatchString(name) || taken && v != real {
			return strings.ReplaceAll(real, "$", "$$")
		}
	}
	if _, ok := p.env[name]; !ok {
		p.env[name] = real
		p.Env = append(p.Env, core.EnvVar{Key: name, Value: real, Secret: true})
	}
	return "${" + name + "}"
}

// settled puts in the variables the way Compose does.
func (p *project) settled(s string) string {
	var out strings.Builder
	for {
		at := strings.IndexByte(s, '$')
		if at < 0 || at == len(s)-1 {
			out.WriteString(s)
			return out.String()
		}
		out.WriteString(s[:at])
		s = s[at+1:]
		if s[0] == '$' {
			out.WriteByte('$')
			s = s[1:]
			continue
		}
		name, rest, braced := "", "", s[0] == '{'
		if braced {
			end, depth := -1, 0
			for n := range len(s) {
				if s[n] == '{' {
					depth++
				} else if s[n] == '}' {
					if depth--; depth == 0 {
						end = n
						break
					}
				}
			}
			if end < 0 {
				out.WriteString("$" + s)
				return out.String()
			}
			name, s = s[1:end], s[end+1:]
			cut := strings.IndexFunc(name, func(r rune) bool { return !letter(r) })
			if cut >= 0 {
				name, rest = name[:cut], name[cut:]
			}
		} else {
			cut := strings.IndexFunc(s, func(r rune) bool { return !letter(r) })
			if cut < 0 {
				cut = len(s)
			}
			if name, s = s[:cut], s[cut:]; name == "" {
				out.WriteByte('$')
				continue
			}
		}
		v, there := p.env[name]
		if strings.HasPrefix(rest, ":") {
			rest, there = rest[1:], v != ""
		}
		switch {
		case strings.HasPrefix(rest, "-") && !there:
			v = p.settled(rest[1:])
		case strings.HasPrefix(rest, "+") && there:
			v = p.settled(rest[1:])
		}
		out.WriteString(v)
	}
}

func letter(r rune) bool {
	return r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
}

// reaches asks the reader of compose files what the project wants from the machine.
func (p *project) reaches(live []core.Neighbor) {
	if p.doc == nil {
		for _, c := range live {
			for _, m := range c.Mounts {
				if _, ok := p.place(m); m.Kind == core.MountBind && !ok {
					p.reach(core.Tf("%s uses a file or folder of the machine that is not part of the project: %s",
						"%s, makinenin projeye ait olmayan bir dosyasını ya da klasörünü kullanıyor: %s", serviceOf(c, p.Host), m.Source))
				}
			}
		}
		return
	}
	const dir = "/project"
	at := func(file string) string {
		if file == "" || path.IsAbs(file) || strings.Contains(file, "://") {
			return file
		}
		return path.Join(dir, path.Dir(p.Compose.File), file)
	}
	doc, _ := p.plain(p.doc).(map[string]any)
	for _, key := range []string{"include", "version", "name"} {
		delete(doc, key)
	}
	object := func(v any) map[string]any { m, _ := v.(map[string]any); return m }
	for _, kind := range []string{"secrets", "configs"} {
		for _, x := range object(doc[kind]) {
			if o := object(x); o["file"] != nil {
				o["file"] = at(word(o["file"]))
			}
		}
	}
	for _, x := range object(doc["services"]) {
		s := object(x)
		delete(s, "extends")
		if v, ok := s["build"].(string); ok {
			s["build"] = map[string]any{"context": at(v)}
		} else if b := object(s["build"]); b != nil {
			b["context"] = at(cmp.Or(word(b["context"]), "."))
		}
		for _, key := range []string{"networks", "sysctls"} {
			if l, ok := s[key].([]any); ok {
				m := map[string]any{}
				for _, v := range l {
					k, _, _ := strings.Cut(word(v), "=")
					m[k] = nil
				}
				s[key] = m
			}
		}
		for _, key := range []string{"secrets", "configs"} {
			for n, v := range list(s[key]) {
				if name, ok := v.(string); ok {
					list(s[key])[n] = map[string]any{"source": name}
				}
			}
		}
		for n, v := range list(s["volumes"]) {
			o := object(v)
			if short, ok := v.(string); ok {
				from, to, two := strings.Cut(short, ":")
				if !two {
					from, to = "", from
				}
				o = map[string]any{"source": from, "target": to}
			}
			from := word(o["source"])
			if o["type"] == nil {
				if o["type"] = core.MountVolume; strings.HasPrefix(from, "/") || strings.HasPrefix(from, ".") || strings.HasPrefix(from, "~") {
					o["type"] = core.MountBind
				}
			}
			if o["type"] == core.MountBind {
				o["source"] = at(from)
			}
			list(s["volumes"])[n] = o
		}
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return
	}
	f, err := compose.Parse(raw)
	if err != nil {
		return
	}
	for _, t := range f.Reaches(dir) {
		p.reach(t)
	}
}

func list(v any) []any {
	l, _ := v.([]any)
	return l
}

// plain is the file with all variables put in, for a reader that expects every $ twice.
func (p *project) plain(v any) any {
	switch v := v.(type) {
	case yaml.MapSlice:
		out := make(map[string]any, len(v))
		for _, x := range v {
			out[fmt.Sprint(x.Key)] = p.plain(x.Value)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for n, x := range v {
			out[n] = p.plain(x)
		}
		return out
	case string:
		return strings.ReplaceAll(p.settled(v), "$", "$$")
	}
	return v
}
