package compose

import (
	"encoding/json"
	"fmt"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Run is what a "docker run" command asks for. Many programs tell people to install them with such a command.
type Run struct {
	Name     string        `json:"name"`
	Image    string        `json:"image"`
	Port     int           `json:"port"` // inside the container; 0 = none
	Env      []core.EnvVar `json:"env"`
	Volumes  []core.Volume `json:"volumes"`
	MemoryMB int           `json:"memoryMb"`
	CPUMilli int           `json:"cpuMilli"`
	Compose  string        `json:"compose"` // the same as a compose file, when the command asks for more than the fields above
	Notes    []core.Text   `json:"notes"`   // what becomes different here
}

// Options of docker run that need nothing here: Gocker decides them itself, or they only matter at a terminal.
var (
	runSkipped = strings.Fields("-d --detach -i --interactive -t --tty --rm --init -P --publish-all -q --quiet --no-healthcheck --sig-proxy")
	runDropped = strings.Fields("--restart --pull --platform --hostname -h --log-driver --log-opt --stop-timeout --cidfile --network-alias --detach-keys --domainname --ip --health-cmd --health-interval --health-retries --health-timeout --health-start-period --health-start-interval --memory-swappiness --oom-score-adj")
	// Those a compose file has a word for. A list takes every value, the others the last one.
	runWords = map[string]string{"-u": "user", "--user": "user", "-w": "working_dir", "--workdir": "working_dir", "--shm-size": "shm_size", "--stop-signal": "stop_signal", "--pid": "pid", "--ipc": "ipc", "--gpus": "gpus", "--pids-limit": "pids_limit", "--memory-reservation": "mem_reservation", "--runtime": "runtime"}
	runLists = map[string]string{"--cap-add": "cap_add", "--cap-drop": "cap_drop", "--device": "devices", "--add-host": "extra_hosts", "--dns": "dns", "--security-opt": "security_opt", "--tmpfs": "tmpfs", "-l": "labels", "--label": "labels", "--expose": "expose", "--sysctl": "sysctls", "--group-add": "group_add"}
	runTakes = strings.Fields("-e --env -v --volume -p --publish --mount -m --memory --cpus --name --network --net --env-file --memory-swap --link --volumes-from --entrypoint --ulimit")

	homeFolder = lazyre.New(`^(?:\.|~|\$|%cd%|[A-Za-z]:[\\/])`)
	lineGoesOn = lazyre.New("[\\\\`^][ \t]*\r?\n")
	notInNames = lazyre.New(`[^a-z0-9]+`)
	plainKey   = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// asIs keeps compose from reading a dollar sign as the start of a variable.
func asIs(s string) string { return strings.ReplaceAll(s, "$", "$$") }

func badRun(text core.Text) error { return core.Bad("command", "bad_run_command", text) }

// ReadRun reads a docker run command.
func ReadRun(text string) (Run, error) {
	r := Run{Env: []core.EnvVar{}, Volumes: []core.Volume{}, Notes: []core.Text{}}
	if len(text) > MaxText {
		return r, badRun(core.T("This command is too long.", "Bu komut çok uzun."))
	}
	words, err := shellWords(lineGoesOn.ReplaceAllString(strings.TrimSpace(text), " "))
	if err != nil {
		return r, err
	}
	at := slices.IndexFunc(words, func(w string) bool { return w == "docker" || w == "podman" })
	if at < 0 || at > 2 { // "$ sudo docker"
		return r, badRun(core.T("Paste a command that begins with docker run.", "docker run ile başlayan bir komut yapıştırın."))
	}
	if words = words[at+1:]; len(words) > 0 && words[0] == "container" {
		words = words[1:]
	}
	if len(words) == 0 || words[0] != "run" && words[0] != "create" {
		return r, badRun(core.T("Paste a command that begins with docker run.", "docker run ile başlayan bir komut yapıştırın."))
	}
	return r, r.read(words[1:])
}

func (r *Run) read(words []string) error {
	service, more := object{}, false // more: a plain image app cannot do all of it
	var ports, volumes []any
	volumeNames := map[string]int{} // occupied managed names and their next suffix
	var answers []int               // the ports that are not only for UDP
	env := object{}
	for len(words) > 0 && strings.HasPrefix(words[0], "-") {
		name, value, given := strings.Cut(words[0], "=")
		words = words[1:]
		if !strings.HasPrefix(name, "--") && len(name) > 2 { // -dp 80:80, -p80:80, -it
			short := name[:2]
			if slices.Contains(runSkipped, short) {
				words = append([]string{"-" + strings.TrimPrefix(name, short)}, words...)
				if given {
					words[0] += "=" + value
				}
				continue
			}
			value, given = strings.TrimPrefix(name, short)+strings.TrimPrefix("="+value, map[bool]string{false: "="}[given]), true
			name = short
		}
		if slices.Contains(runSkipped, name) {
			continue
		}
		if name == "--privileged" || name == "--read-only" {
			if value != "false" {
				service[map[string]string{"--privileged": "privileged", "--read-only": "read_only"}[name]], more = true, true
			}
			continue
		}
		known := slices.Contains(runDropped, name) || slices.Contains(runTakes, name) || runWords[name] != "" || runLists[name] != ""
		if !known {
			return badRun(core.Tf("Gocker does not know the option %s. Take it out of the command and try again.", "Gocker %s seçeneğini tanımıyor. Onu komuttan çıkarıp yeniden deneyin.", name))
		}
		if !given {
			if len(words) == 0 {
				return badRun(core.Tf("The option %s has no value.", "%s seçeneğinin değeri yok.", name))
			}
			value, words = words[0], words[1:]
		}
		switch {
		case slices.Contains(runDropped, name):
		case runWords[name] != "":
			service[runWords[name]], more = asIs(value), true
		case runLists[name] != "":
			list, _ := service[runLists[name]].([]any)
			service[runLists[name]], more = append(list, asIs(value)), true
		case name == "--entrypoint": // one program, also when there is a space in its name; "" = not that of the image
			start := []any{}
			if value != "" {
				start = append(start, asIs(value))
			}
			service["entrypoint"], more = start, true
		case name == "--ulimit":
			of, limits, _ := strings.Cut(value, "=")
			low, high, two := strings.Cut(limits, ":")
			if !two {
				high = low
			}
			soft, err := strconv.Atoi(low)
			hard, err2 := strconv.Atoi(high)
			if err != nil || err2 != nil {
				return badRun(core.Tf("The option %s has no value.", "%s seçeneğinin değeri yok.", name))
			}
			all, _ := service["ulimits"].(object)
			if all == nil {
				all = object{}
			}
			all[of] = object{"soft": soft, "hard": hard}
			service["ulimits"], more = all, true
		case name == "--name":
			r.Name = value
		case name == "-e" || name == "--env":
			key, v, set := strings.Cut(value, "=")
			if !set || strings.HasPrefix(v, "$") {
				v = ""
				r.note(core.Tf("The command takes the value of %s from your computer. Write it here.", "Komut %s değerini bilgisayarınızdan alıyor. Onu buraya yazın.", key))
			}
			r.Env = slices.DeleteFunc(r.Env, func(o core.EnvVar) bool { return o.Key == key })
			r.Env = append(r.Env, core.EnvVar{Key: key, Value: v})
			if env[key] = asIs(v); plainKey.MatchString(key) { // the value stays among the app's variables, not in the file
				env[key] = "${" + key + "}"
			}
		case name == "--env-file":
			r.note(core.Tf("The variables in the file %s are not here. Add them under Variables.", "%s dosyasındaki değişkenler burada yok. Onları Değişkenler bölümüne ekleyin.", value))
		case name == "-p" || name == "--publish":
			ports = append(ports, asIs(value))
			inside, proto, _ := strings.Cut(value[strings.LastIndex(value, ":")+1:], "/")
			n, err := strconv.Atoi(inside)
			if len(ports) > 1 || err != nil || proto != "" && proto != "tcp" {
				more = true
			}
			if err == nil && proto != "udp" {
				answers = append(answers, n)
				r.Port = forPeople(answers)
			}
		case name == "-v" || name == "--volume":
			from, rest, two := cutVolume(value)
			if !two {
				from, rest = "", value
			}
			to, how, _ := strings.Cut(rest, ":")
			more = r.store(&volumes, volumeNames, from, to, how == "ro" || strings.HasPrefix(how, "ro,")) || more
		case name == "--mount":
			m := map[string]string{}
			for _, part := range strings.Split(value, ",") {
				k, v, _ := strings.Cut(part, "=")
				m[k] = v
			}
			from, to := m["source"]+m["src"], m["target"]+m["destination"]+m["dst"]
			if m["type"] == "tmpfs" {
				list, _ := service["tmpfs"].([]any)
				service["tmpfs"], more = append(list, asIs(to)), true
				continue
			}
			_, a := m["readonly"]
			_, b := m["ro"]
			more = r.store(&volumes, volumeNames, from, to, a || b) || more
		case name == "-m" || name == "--memory":
			r.MemoryMB = megabytes(value)
			service["mem_limit"] = value
		case name == "--cpus":
			n, _ := strconv.ParseFloat(value, 64)
			r.CPUMilli = int(math.Round(n * 1000))
			service["cpus"] = value
		case name == "--network" || name == "--net":
			switch value {
			case "host", "none":
				service["network_mode"], more = value, true
			case "bridge", "default":
			default:
				r.note(core.Tf("The network %s is not needed: here apps reach each other by their names.", "%s ağına gerek yok: uygulamalar burada birbirine adlarıyla ulaşır.", value))
			}
		case name == "--link" || name == "--volumes-from":
			r.note(core.Tf("%s was left out. Here apps reach each other by their names.", "%s atlandı. Uygulamalar burada birbirine adlarıyla ulaşır.", name+" "+value))
		}
	}
	if len(words) == 0 {
		return badRun(core.T("The command names no image.", "Komutta bir imaj adı yok."))
	}
	r.Image = words[0]
	if strings.ContainsAny(r.Image, "$<>") {
		return badRun(core.Tf("Put the real name of the image in place of %s.", "%s yerine imajın gerçek adını yazın.", r.Image))
	}
	if len(words) > 1 { // these go to the program in the image, which only a compose file can tell it the same way
		more = true
		args := []any{}
		for _, w := range words[1:] {
			args = append(args, asIs(w))
		}
		service["command"] = args
	}
	if !more {
		return nil
	}
	return r.write(service, env, ports, volumes)
}

func (r *Run) note(t core.Text) { r.Notes = append(r.Notes, t) }

// store adds one place that keeps data. It tells whether a plain image app cannot have it like that.
func (r *Run) store(all *[]any, names map[string]int, from, to string, readOnly bool) (more bool) {
	suffix := ""
	if readOnly {
		suffix = ":ro"
	}
	if strings.HasPrefix(from, "/") {
		*all = append(*all, asIs(from+":"+to)+suffix)
		return true
	}
	name := from
	if from == "" || homeFolder.MatchString(from) {
		if from != "" {
			r.note(core.Tf("The folder %s of your computer becomes storage that Gocker keeps. It is empty at first.", "Bilgisayarınızdaki %s klasörünün yerini Gocker’ın koruduğu bir alan alır. Başta boştur.", from))
		}
		name = path.Base(to)
	}
	name = strings.Trim(notInNames.ReplaceAllString(strings.ToLower(name), "-"), "-")
	name = strings.Trim(name[:min(len(name), 30)], "-")
	if name == "" {
		name = "data"
	}
	if next := names[name]; next != 0 {
		base := name
		// Names are never removed; earlier suffixes cannot become available.
		for {
			name = base + "-" + strconv.Itoa(next)
			next++
			if names[name] == 0 {
				names[base] = next
				break
			}
		}
	}
	names[name] = 2
	r.Volumes = append(r.Volumes, core.Volume{Name: name, Path: to})
	*all = append(*all, name+":"+asIs(to)+suffix)
	return readOnly
}

// write makes the compose file. Values are written as JSON, which is YAML too and leaves no doubt about types.
func (r *Run) write(service, env object, ports, volumes []any) error {
	service["image"], service["restart"] = r.Image, "unless-stopped"
	if len(env) > 0 {
		service["environment"] = env
	}
	if len(ports) > 0 {
		service["ports"] = ports
	}
	if len(volumes) > 0 {
		service["volumes"] = volumes
	}
	var b strings.Builder
	b.WriteString("services:\n  app:\n")
	keys := []string{"image", "command"}
	rest := []string{}
	for k := range service {
		if !slices.Contains(keys, k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	line := func(indent, key string, v any) error {
		raw, err := json.Marshal(v)
		fmt.Fprintf(&b, "%s%s: %s\n", indent, key, raw)
		return err
	}
	for _, k := range append(keys, rest...) {
		v, there := service[k]
		if !there {
			continue
		}
		if err := line("    ", k, v); err != nil {
			return err
		}
	}
	if len(r.Volumes) > 0 {
		b.WriteString("volumes:\n")
		for _, v := range r.Volumes {
			fmt.Fprintf(&b, "  %s: {}\n", v.Name)
		}
	}
	r.Compose = b.String()
	return nil
}

// cutVolume splits "from:to[:how]" and leaves the drive letter of Windows alone.
func cutVolume(s string) (from, rest string, ok bool) {
	skip := 0
	if len(s) > 2 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		skip = 2
	}
	from, rest, ok = strings.Cut(s[skip:], ":")
	return s[:skip] + from, rest, ok
}

func megabytes(s string) int {
	s = strings.TrimSuffix(strings.ToLower(s), "b")
	unit := 1.0 / (1 << 20)
	if s != "" {
		if u := map[byte]float64{'k': 1.0 / 1024, 'm': 1, 'g': 1024}[s[len(s)-1]]; u > 0 {
			s, unit = s[:len(s)-1], u
		}
	}
	n, _ := strconv.ParseFloat(s, 64)
	return int(math.Ceil(n * unit))
}

// shellWords splits a command the way a shell does, but runs and replaces nothing in it.
func shellWords(s string) (out []string, err error) {
	var word strings.Builder
	in, quote, deep := false, rune(0), 0
	escaped := false
	for _, c := range s {
		switch {
		case escaped:
			if quote == '"' && !strings.ContainsRune("\"\\$`", c) {
				word.WriteRune('\\')
			}
			word.WriteRune(c)
			escaped = false
		case c == '\\' && quote != '\'':
			escaped, in = true, true
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				word.WriteRune(c)
			}
		case c == '\'' || c == '"':
			quote, in = c, true
		case deep == 0 && strings.ContainsRune(" \t\r\n", c):
			if in {
				out = append(out, word.String())
				word.Reset()
			}
			in = false
		case deep == 0 && strings.ContainsRune(";|&", c):
			return nil, badRun(core.T("Paste one command only, without &&, ; or |.", "Yalnızca tek bir komut yapıştırın; &&, ; ya da | olmasın."))
		default:
			if c == '(' {
				deep++
			} else if c == ')' && deep > 0 {
				deep--
			}
			word.WriteRune(c)
			in = true
		}
	}
	if quote != 0 || escaped {
		return nil, badRun(core.T("The command ends in the middle of a quote. Was all of it copied?", "Komut bir tırnağın ortasında bitiyor. Tamamı kopyalandı mı?"))
	}
	if in {
		out = append(out, word.String())
	}
	return out, nil
}
