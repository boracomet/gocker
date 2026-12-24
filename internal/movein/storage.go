package movein

import (
	"iter"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

func keysOf[V any](m map[string]V) iter.Seq[string] { return maps.Keys(m) }

// storage gives an app the folders its container has, with what is in them.
func (h *Holding) storage(c core.Neighbor) {
	mounts := slices.Clone(c.Mounts)
	slices.SortStableFunc(mounts, func(a, b core.NeighborMount) int { return strings.Compare(a.Path, b.Path) })
	for _, m := range mounts {
		m.Path = path.Clean(m.Path)
		if n := slices.IndexFunc(h.Files, func(f core.ConfigFile) bool { return path.Clean(f.Path) == m.Path }); n >= 0 {
			// The panel here does not keep files inside of storage: it goes into the storage itself.
			if v, into, ok := h.inside(m.Path); ok {
				h.Files = slices.Delete(h.Files, n, n+1)
				h.Copies = append(h.Copies, Copy{m, v, into})
			}
			continue
		}
		switch {
		case clock(m.Path):
			continue
		case socket(m):
			h.reach(core.T(
				"In the old panel it could steer Docker itself. Here it runs without that.",
				"Eski panelde Docker'ın kendisini yönetebiliyordu. Burada bu olmadan çalışır."))
			continue
		case m.Kind == core.MountBind && ofSystem(m.Source), !storable(m.Path):
			h.reach(core.Tf("In the old panel it saw %s of the machine as %s. Here it runs without that.",
				"Eski panelde makinenin %s konumunu %s olarak görüyordu. Burada bu olmadan çalışır.", m.Source, m.Path))
			h.Volumes = slices.DeleteFunc(h.Volumes, func(v core.Volume) bool { return v.Path == m.Path })
			continue
		}
		from := ""
		if m.Kind == core.MountBind {
			from = m.Source
		}
		h.addVolume(m.Name, from, m.Path)
		if n := slices.IndexFunc(h.Volumes, func(v core.Volume) bool { return v.Path == m.Path }); n >= 0 {
			h.Copies = append(h.Copies, Copy{m, h.Volumes[n].Name, ""})
		}
	}
}

// inside finds the storage in which a path lies.
func (h *Holding) inside(p string) (volume, into string, ok bool) {
	at := ""
	for _, v := range h.Volumes {
		if rel, in := strings.CutPrefix(p, strings.TrimSuffix(v.Path, "/")+"/"); in && len(v.Path) > len(at) {
			at, volume, into, ok = v.Path, v.Name, rel, true
		}
	}
	return volume, into, ok
}

func socket(m core.NeighborMount) bool {
	return strings.HasSuffix(m.Source, "docker.sock") || strings.HasSuffix(m.Path, "docker.sock")
}

// clock are files that tell a container the time zone of the machine.
func clock(p string) bool { return p == "/etc/localtime" || p == "/etc/timezone" }

func below(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

// ofSystem recognises folders of the machine that belong to its system and not to an app.
func ofSystem(p string) bool {
	p = path.Clean(p)
	if below(p, "/etc/dokploy/compose") || below(p, "/etc/dokploy/applications") || clock(p) {
		return false
	}
	for _, dir := range []string{"/etc", "/proc", "/sys", "/dev", "/run", "/var/run", "/boot", "/bin", "/sbin", "/lib", "/lib64", "/usr", "/tmp", "/var/log", "/var/lib/docker"} {
		if below(p, dir) {
			return true
		}
	}
	return slices.Contains([]string{"/", "/var", "/var/lib", "/home", "/root", "/opt", "/srv", "/mnt", "/media", "/data", "/data/coolify"}, p)
}

// storable tells whether an app here can have storage at this place.
func storable(p string) bool {
	switch p {
	case "/", "/etc", "/bin", "/sbin", "/lib", "/lib64", "/usr", "/usr/bin", "/usr/sbin", "/usr/lib", "/usr/local", "/usr/local/bin", "/usr/local/lib", "/boot", "/run", "/var", "/var/run":
		return false
	}
	return !below(p, "/proc") && !below(p, "/sys") && !below(p, "/dev") && !strings.ContainsAny(p, "\\:,\"\r\n")
}
