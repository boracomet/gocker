// Package compose understands compose files: what a project consists of, what of it would reach beyond its own
// containers, and what has to change so that it runs as an app of the panel. It starts nothing itself.
package compose

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Names are what a compose file is usually called, in the order in which Docker looks for them.
var Names = []string{"compose.yaml", "compose.yml", "docker-compose.yml", "docker-compose.yaml"}

// MaxText is the longest compose file the panel keeps.
const MaxText = 256 << 10

// Outline is what a compose file shows at first sight, before Docker has worked out its variables.
type Outline struct {
	File     string `json:"file"` // inside the folder it was found in, "" when somebody typed it
	Services []Part `json:"services"`
	Service  string `json:"service"` // our guess at the part that answers the visitors, "" when there is none
	Port     int    `json:"port"`

	Variables []string `json:"variables"` // it asks for and has no value of its own for
}

// Part is one service of a project.
type Part struct {
	Name  string `json:"name"`
	Image string `json:"image"` // "" when it is built from the project's own code
	Ports []int  `json:"ports"` // it listens on, as far as the file says so
}

func badFile(err error) error {
	why := core.T("The compose file cannot be read. Check its indentation: YAML uses spaces, not tabs.",
		"Compose dosyası okunamıyor. Girintileri kontrol edin: YAML'da sekme değil boşluk kullanılır.")
	if line := lineOf(err); line > 0 {
		why = core.Tf("The compose file cannot be read; the mistake is around line %d. Check the indentation there: YAML uses spaces, not tabs.",
			"Compose dosyası okunamıyor; hata %d. satır civarında. Oradaki girintileri kontrol edin: YAML'da sekme değil boşluk kullanılır.", line)
	}
	return core.Bad("composeText", "bad_compose", why).With(err)
}

var errorPlace = lazyre.New(`^\[(\d+):\d+\]`)

func lineOf(err error) int {
	if m := errorPlace.FindStringSubmatch(fmt.Sprint(err)); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

var errNoServices = core.Bad("composeText", "no_services", core.T(
	"This compose file names no services, so there is nothing to run.",
	"Bu compose dosyasında hiç servis yok, bu yüzden çalıştırılacak bir şey de yok."))

var errGrows = core.Bad("composeText", "compose_too_long", core.T(
	"This compose file repeats parts of itself (with * and &) so often that it would become far too long. Write it without that.",
	"Bu compose dosyası kendi bölümlerini (* ve & ile) o kadar çok yineliyor ki aşırı uzun olurdu. Dosyayı bunlar olmadan yazın."))

// ServiceName is what a service may be called.
var ServiceName = lazyre.New(`^[a-zA-Z0-9._-]{1,100}$`)

// Peek reads a compose file as it was written.
func Peek(text []byte) (Outline, error) {
	o := Outline{Services: []Part{}, Variables: []string{}}
	if len(text) > MaxText {
		return o, core.Bad("composeText", "compose_too_long", core.Tf("The compose file may have at most %d KB.", "Compose dosyası en fazla %d KB olabilir.", MaxText>>10))
	}
	if Grows(text) {
		return o, errGrows
	}
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return o, badFile(err)
	}
	if len(doc.Services) == 0 {
		return o, errNoServices
	}
	for _, name := range slices.Sorted(maps.Keys(doc.Services)) {
		if !ServiceName.MatchString(name) {
			return o, core.Bad("composeText", "bad_service", core.Tf("“%s” cannot be the name of a service.", "“%s” bir servis adı olamaz.", name))
		}
		s := doc.Services[name]
		p := Part{Name: name, Ports: []int{}}
		if s["build"] == nil {
			p.Image = settled(fmt.Sprint(cmp.Or(s["image"], any(""))))
		}
		for _, key := range []string{"ports", "expose"} {
			list, _ := s[key].([]any)
			for _, v := range list {
				if n := target(v); n > 0 && !slices.Contains(p.Ports, n) {
					p.Ports = append(p.Ports, n)
				}
			}
		}
		o.Services = append(o.Services, p)
	}
	o.Service, o.Port = Guess(o.Services)
	o.Variables = asked(string(text))
	return o, nil
}

var mention = lazyre.New(`\$\$|\$\{([A-Za-z_][A-Za-z0-9_]*)(:?[-+])?|\$([A-Za-z_][A-Za-z0-9_]*)`)

// asked lists the variables a file cannot do without, in the order it mentions them.
func asked(text string) []string {
	out := []string{}
	for line := range strings.Lines(text) {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range mention.FindAllStringSubmatch(line, -1) {
			name := cmp.Or(m[1], m[3])
			if name != "" && m[2] == "" && name != "COMPOSE_PROJECT_NAME" && !slices.Contains(out, name) && len(out) < 100 {
				out = append(out, name)
			}
		}
	}
	return out
}

var variable = lazyre.New(`\$\{[A-Za-z_][A-Za-z0-9_]*(?::?-([^{}]*))?[^{}]*\}`)

// settled puts the default of every variable in its place, which is all that is known before a project runs.
func settled(s string) string { return variable.ReplaceAllString(s, "$1") }

// target is the port inside the container that an entry of "ports" or "expose" stands for, 0 when it is not TCP.
func target(v any) int {
	if m, ok := v.(map[string]any); ok {
		if p := fmt.Sprint(m["protocol"]); m["protocol"] != nil && p != "tcp" {
			return 0
		}
		v = m["target"]
	}
	s, proto, _ := strings.Cut(settled(fmt.Sprint(v)), "/")
	if proto != "" && proto != "tcp" {
		return 0
	}
	s = s[strings.LastIndexByte(s, ':')+1:]
	s, _, _ = strings.Cut(s, "-")
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// behind are images that visitors never talk to directly.
var behind = []string{"postgres", "postgis", "timescale", "pgvector", "mysql", "mariadb", "mongo", "redis", "valkey", "memcached", "rabbitmq", "nats", "kafka",
	"zookeeper", "elasticsearch", "opensearch", "clickhouse", "influxdb", "etcd", "mailhog", "mailpit", "meilisearch", "typesense", "busybox", "alpine"}

// inFront are names people give to the part that receives the visitors, the best first.
var inFront = []string{"proxy", "nginx", "caddy", "traefik", "gateway", "web", "frontend", "front", "www", "app", "site", "ui", "client", "server", "api", "backend"}

// notPages are ports where something other than web pages answers, or only encrypted ones.
var notPages = []int{22, 25, 53, 443, 465, 587, 853, 993}

// forPeople chooses the port of the web pages: the first one that may be it.
func forPeople(ports []int) int {
	if i := slices.IndexFunc(ports, func(n int) bool { return !slices.Contains(notPages, n) }); i >= 0 {
		return ports[i]
	}
	return ports[0]
}

// Guess picks the service that most likely answers the visitors. Nobody has to accept it.
func Guess(parts []Part) (service string, port int) {
	best := -1
	for _, p := range parts {
		name := strings.ToLower(path.Base(strings.SplitN(p.Image, ":", 2)[0]))
		if len(p.Ports) == 0 || slices.ContainsFunc(behind, func(s string) bool { return strings.Contains(name, s) }) {
			continue
		}
		score := 1
		for i, s := range inFront {
			if strings.Contains(strings.ToLower(p.Name), s) {
				score = 1 + len(inFront) - i
				break
			}
		}
		if score > best {
			best, service, port = score, p.Name, forPeople(p.Ports)
		}
	}
	return service, port
}
