package movein

import (
	"cmp"
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Folder is where a panel keeps its files on the machine.
func Folder(panel string) string {
	return map[string]string{Coolify: "/data/coolify", Dokploy: "/etc/dokploy"}[panel]
}

// Held is what of the old panel has to stay after an app has come along: the app still uses it, or it holds data that
// was not copied. Nobody may be told to delete it.
type Held struct {
	Paths   []string `json:"paths"` // below the folder of the panel
	Volumes []string `json:"volumes"`
}

// Held looks at the item as it is made here. When in doubt, something is held.
func (h Holding) Held(panel string) (out Held) {
	folder := Folder(panel)
	code := h.Kind == KindCompose && h.Source == core.SourceGit // we cannot change its compose file
	live := h.live
	if h.Kind != KindCompose {
		live = live[:min(1, len(live))]
	}
	for _, c := range live {
		for _, m := range c.Mounts {
			from := path.Clean(m.Source)
			switch {
			case m.Kind == core.MountVolume:
				// One with a name of its own comes from outside of the project, and the file still asks for it.
				if code && !strings.HasPrefix(m.Name, h.Host+"_") && !strings.HasPrefix(m.Name, h.Host+"-") {
					out.Volumes = append(out.Volumes, m.Name)
				}
			case below(from, folder) && (!h.brought(m) || code && h.Compose.Text == ""):
				out.Paths = append(out.Paths, from)
			}
		}
	}
	if h.Kind == KindCompose {
		out.Paths = append(out.Paths, mentions(h.Compose.Text, folder)...)
		for _, v := range h.Env { // the file can build a path from them
			out.Paths = append(out.Paths, mentions(v.Value, folder)...)
		}
	}
	return Held{plain(out.Paths), plain(out.Volumes)}
}

// brought tells whether what lies behind a mount was copied, or is a file of the app now.
func (h Holding) brought(m core.NeighborMount) bool {
	return slices.ContainsFunc(h.Copies, func(c Copy) bool {
		return c.From.Kind == core.MountBind && below(path.Clean(m.Source), path.Clean(c.From.Source))
	}) || slices.ContainsFunc(append(slices.Clone(h.Files), h.told.Files...), func(f core.ConfigFile) bool { return path.Clean(f.Path) == path.Clean(m.Path) })
}

// Uses finds what texts name of the folder of a panel: compose files, variables, commands.
func Uses(panel string, texts ...string) (out []string) {
	for _, t := range texts {
		out = append(out, mentions(t, Folder(panel))...)
	}
	return plain(out)
}

// Mounted is what containers use of the folder of a panel and of the storage on the machine.
func Mounted(panel string, all ...core.Neighbor) (out Held) {
	for _, n := range all {
		for _, m := range n.Mounts {
			switch from := path.Clean(m.Source); {
			case m.Kind == core.MountVolume:
				out.Volumes = append(out.Volumes, m.Name)
			case below(from, Folder(panel)):
				out.Paths = append(out.Paths, from)
			}
		}
	}
	return Held{plain(out.Paths), plain(out.Volumes)}
}

// Behind names the containers that visitors reach through the web server of the old panel although it does not know them.
// That ends when ours takes over.
func (f Found) Behind(all []core.Neighbor, items []Holding) (out []string) {
	for _, n := range all {
		if slices.Contains(slices.Concat(f.Own, f.Proxy), n.Name) || (n.Service != "" && slices.Contains(slices.Concat(f.OwnServices, f.ProxyServices), n.Service)) ||
			slices.ContainsFunc(items, func(h Holding) bool {
				return slices.ContainsFunc(h.Old, func(o core.Neighbor) bool { return o.ID == n.ID })
			}) {
			continue
		}
		var hosts []string
		for _, r := range routes(n.Labels) {
			hosts = append(hosts, r.host)
		}
		if len(hosts) > 0 && n.Running {
			out = append(out, cmp.Or(n.Service, n.Name)+" ("+strings.Join(hosts, ", ")+")")
		}
	}
	return plain(out)
}

// mentions finds paths below a folder in a text.
func mentions(text, folder string) (out []string) {
	inPath := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._-@+/", c) >= 0
	}
	// A default follows a sign: ${UP:-/etc/dokploy/up}, ${UP+/etc/dokploy/up}.
	before := func(c byte) bool { return inPath(c) && strings.IndexByte("-+@/", c) < 0 }
	text = slashes.ReplaceAllString(text, "/")
	for from := 0; ; {
		at := strings.Index(text[from:], folder)
		if at < 0 {
			return out
		}
		at += from
		end := at
		for end < len(text) && inPath(text[end]) {
			end++
		}
		if p := path.Clean(text[at:end]); below(p, folder) && (at == 0 || !before(text[at-1])) {
			out = append(out, p)
		}
		from = end
	}
}

var slashes = lazyre.New(`/{2,}`)

func plain(all []string) []string {
	slices.Sort(all)
	return append([]string{}, slices.Compact(all)...)
}
