package compose

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Whoever writes a compose file can ask for the whole machine: it takes one line. Most projects never do, so an app
// from a compose file only gets what every other app gets, unless somebody who may run programs on the machine says
// that this file is trusted. What is not known here counts as reaching out: new settings appear every year.

var plainKeys = keys(`attach cap_drop command container_name cpu_count cpu_percent cpu_period cpu_quota cpu_shares cpus cpuset
	depends_on develop dns dns_opt dns_search domainname entrypoint env_file environment expose extra_hosts group_add healthcheck hostname
	image init labels label_file links logging mac_address mem_limit mem_reservation mem_swappiness memswap_limit pids_limit platform ports profiles
	pull_policy read_only restart scale shm_size stdin_open stop_grace_period stop_signal tmpfs tty ulimits user working_dir`)

// checkedKeys are fine as long as their value is.
var checkedKeys = map[string]func(*check, any){
	"build":          (*check).build,
	"cap_add":        (*check).capabilities,
	"configs":        nil, // looked at on their own
	"secrets":        nil,
	"deploy":         (*check).deploy,
	"ipc":            (*check).namespace,
	"network_mode":   (*check).namespace,
	"networks":       (*check).attached,
	"pid":            (*check).namespace,
	"post_start":     (*check).hooks,
	"pre_stop":       (*check).hooks,
	"privileged":     (*check).off,
	"security_opt":   (*check).security,
	"sysctls":        (*check).kernel,
	"use_api_socket": (*check).off,
	"volumes":        (*check).mounts,
	"volumes_from":   (*check).borrowed,
}

// startCaps are rights containers have anyway, except those that every app does without.
var startCaps = keys("CHOWN DAC_OVERRIDE FSETID FOWNER SETGID SETUID SETPCAP NET_BIND_SERVICE SYS_CHROOT KILL")

func keys(s string) map[string]bool {
	m := map[string]bool{}
	for _, k := range strings.Fields(s) {
		m[k] = true
	}
	return m
}

type check struct {
	dir   string
	f     *File
	name  string // of the service
	key   string
	held  []string
	found []core.Text
}

// Reaches lists in plain words what of the project would reach beyond its containers and its own files, which lie in
// dir. An empty list means that it is as harmless as any other app. held are folders that containers may change which
// run already.
func (f *File) Reaches(dir string, held ...string) []core.Text {
	c := &check{dir: dir, f: f, held: held}
	for _, c.name = range f.Services() {
		s := f.service(c.name)
		for _, c.key = range slices.Sorted(maps.Keys(s)) {
			if strings.HasPrefix(c.key, "x-") || plainKeys[c.key] || empty(s[c.key]) {
				continue
			}
			if look, known := checkedKeys[c.key]; !known {
				c.setting()
			} else if look != nil {
				look(c, s[c.key])
			}
		}
		if d := text(child(s, "logging"), "driver"); d != "" && !slices.Contains([]string{"json-file", "local", "none", "journald"}, d) {
			c.key = "logging"
			c.setting()
		}
	}
	c.project()
	return c.found
}

func empty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case []any:
		return len(v) == 0
	case object:
		return len(v) == 0
	}
	return false
}

func entries(v any) []any {
	l, _ := v.([]any)
	return l
}

func (c *check) add(t core.Text) { c.found = append(c.found, t) }

// setting refuses the setting we are at.
func (c *check) setting() {
	c.add(core.Tf("%s asks for more than an app normally gets: %s", "%s, bir uygulamanın normalde aldığından fazlasını istiyor: %s", c.name, c.key))
}

func (c *check) value(v string) {
	c.add(core.Tf("%s asks for more than an app normally gets: %s", "%s, bir uygulamanın normalde aldığından fazlasını istiyor: %s", c.name, c.key+": "+v))
}

func (c *check) outside(p string) {
	c.add(core.Tf("%s uses a file or folder of the machine that is not part of the project: %s",
		"%s, makinenin projeye ait olmayan bir dosyasını ya da klasörünü kullanıyor: %s", c.name, p))
}

func (c *check) off(any) { c.setting() }

func (c *check) namespace(v any) {
	switch s := fmt.Sprint(v); {
	case s == "none" || s == "private" || s == "shareable" || (s == "bridge" && c.key == "network_mode"):
	case strings.HasPrefix(s, "service:") && c.f.service(strings.TrimPrefix(s, "service:")) != nil:
	default:
		c.value(s)
	}
}

func (c *check) capabilities(v any) {
	for _, x := range entries(v) {
		if s := strings.TrimPrefix(strings.ToUpper(fmt.Sprint(x)), "CAP_"); !startCaps[s] {
			c.value(s)
		}
	}
}

func (c *check) security(v any) {
	for _, x := range entries(v) {
		if s := strings.ReplaceAll(fmt.Sprint(x), "=", ":"); s != "no-new-privileges" && s != "no-new-privileges:true" {
			c.value(s)
		}
	}
}

func (c *check) kernel(v any) {
	m, _ := v.(object)
	for k := range m {
		if !strings.HasPrefix(k, "net.") { // those belong to the container's own network
			c.value(k)
		}
	}
	if m == nil {
		c.setting()
	}
}

func (c *check) borrowed(v any) {
	for _, x := range entries(v) {
		if s := fmt.Sprint(x); strings.HasPrefix(s, "container:") {
			c.value(s)
		}
	}
}

func (c *check) hooks(v any) {
	for _, x := range entries(v) {
		if m, _ := x.(object); yes(m, "privileged") {
			c.value("privileged")
		}
	}
}

func (c *check) deploy(v any) {
	m, _ := v.(object)
	res := child(m, "resources")
	for _, kind := range []string{"limits", "reservations"} {
		for k, x := range child(res, kind) {
			if k != "cpus" && k != "memory" && k != "pids" && !empty(x) {
				c.value(k)
			}
		}
	}
}

func (c *check) attached(v any) {
	m, _ := v.(object)
	for _, x := range m {
		if n, _ := x.(object); !empty(n["driver_opts"]) {
			c.value("driver_opts")
		}
	}
}

func (c *check) mounts(v any) {
	for _, x := range entries(v) {
		m, _ := x.(object)
		switch kind := text(m, "type"); kind {
		case "tmpfs":
		case "volume":
			if _, own := child(c.f.doc, "volumes")[text(m, "source")]; !own && text(m, "source") != "" {
				c.value(text(m, "source"))
			}
		case "bind":
			c.path(text(m, "source"))
			if p := text(child(m, "bind"), "propagation"); p != "" && p != "rprivate" && p != "private" {
				c.value(p)
			}
		default:
			c.value(kind)
		}
	}
}

func (c *check) path(p string) {
	if _, ok := Within(c.dir, p); !ok {
		c.outside(p)
	}
}

func (c *check) build(v any) {
	b, _ := v.(object)
	if b == nil {
		c.setting()
		return
	}
	for _, k := range slices.Sorted(maps.Keys(b)) {
		if empty(b[k]) || strings.HasPrefix(k, "x-") {
			continue
		}
		switch k {
		case "args", "cache_from", "dockerfile_inline", "extra_hosts", "labels", "no_cache", "platforms", "pull", "shm_size", "tags", "target", "ulimits", "no_cache_filter", "provenance", "sbom":
		case "context":
			c.source(text(b, k))
		case "dockerfile":
			if p := text(b, k); path.IsAbs(p) {
				c.path(p)
			} else if ctx := text(b, "context"); path.IsAbs(ctx) {
				c.path(path.Join(ctx, p))
			}
		case "additional_contexts":
			for _, p := range child(b, k) {
				c.source(strings.ReplaceAll(fmt.Sprint(p), "$$", "$"))
			}
		case "network":
			if n := text(b, k); n != "none" && n != "default" {
				c.value("build.network: " + n)
			}
		default:
			c.value("build." + k)
		}
	}
}

// source is where code for an image comes from.
func (c *check) source(p string) {
	for _, far := range []string{"https://", "http://", "git://", "docker-image://", "service:", "target:"} {
		if strings.HasPrefix(p, far) {
			return
		}
	}
	if !path.IsAbs(p) {
		c.value("build: " + p)
		return
	}
	c.path(p)
}

// project looks at what the services share.
func (c *check) project() {
	for _, key := range slices.Sorted(maps.Keys(c.f.doc)) {
		if !slices.Contains([]string{"name", "version", "services", "volumes", "networks", "secrets", "configs"}, key) && !strings.HasPrefix(key, "x-") && !empty(c.f.doc[key]) {
			c.name, c.key = strconv.Quote(key), key
			c.setting()
		}
	}
	each := func(kind string, look func(o object)) {
		all := child(c.f.doc, kind)
		for _, c.name = range slices.Sorted(maps.Keys(all)) {
			c.key = kind
			if o, _ := all[c.name].(object); o != nil {
				look(o)
			}
		}
	}
	each("volumes", func(o object) {
		if foreignStore(o) {
			c.add(core.Tf("The storage “%s” does not belong to the project, or lies somewhere special.", "“%s” depolama alanı projeye ait değil ya da özel bir yerde duruyor.", c.name))
		}
	})
	each("networks", func(o object) {
		if d := text(o, "driver"); yes(o, "external") || (d != "" && d != "bridge") || !empty(o["driver_opts"]) {
			c.add(core.Tf("The network “%s” does not belong to the project, or is a special one.", "“%s” ağı projeye ait değil ya da özel bir ağ.", c.name))
		}
	})
	for _, kind := range []string{"secrets", "configs"} {
		each(kind, func(o object) {
			if yes(o, "external") || !empty(o["driver"]) || !empty(o["driver_opts"]) || !empty(o["template_driver"]) {
				c.setting()
			}
			if p := text(o, "file"); p != "" {
				c.path(p)
			}
		})
	}
	// Somebody who may write into a folder can put a link in it. Docker would follow that link when it gives a part
	// of the folder to another container.
	binds, open := c.f.Binds(), slices.Clone(c.held)
	for _, b := range binds {
		if !b.ReadOnly {
			open = append(open, b.Source)
		}
	}
	for _, b := range binds {
		if slices.ContainsFunc(open, func(dir string) bool { rel, in := Within(dir, b.Source); return in && rel != "." }) {
			c.add(core.Tf("%s uses a part of a folder that a container may change: %s", "%s, bir konteynerin değiştirebildiği bir klasörün parçasını kullanıyor: %s", b.Service, b.Source))
		}
	}
}
