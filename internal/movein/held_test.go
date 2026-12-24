package movein

import (
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestWhatHasToStayInTheOldPanel(t *testing.T) {
	host := "tools-abc123"
	file := func(volume string) string {
		return "services:\n  app:\n    image: x\n    volumes:\n      - " + volume + "\n"
	}
	for name, x := range map[string]struct {
		panel, source, text string
		mount               func(*core.Neighbor)
		paths, volumes      string
	}{
		"shared folder, repository":     {Dokploy, core.SourceGit, file("/etc/dokploy/shared/uploads:/up"), bind("/etc/dokploy/shared/uploads", "/up"), "/etc/dokploy/shared/uploads", ""},
		"folder of another project":     {Dokploy, core.SourceGit, file("/etc/dokploy/compose/other-1/files:/up"), bind("/etc/dokploy/compose/other-1/files", "/up"), "/etc/dokploy/compose/other-1/files", ""},
		"shared folder, Coolify":        {Coolify, core.SourceGit, file("/data/coolify/shared/uploads:/up"), bind("/data/coolify/shared/uploads", "/up"), "/data/coolify/shared/uploads", ""},
		"shared folder, typed":          {Dokploy, core.SourceCompose, file("/etc/dokploy/shared/uploads:/up"), bind("/etc/dokploy/shared/uploads", "/up"), "/etc/dokploy/shared/uploads", ""},
		"its own folder, written whole": {Dokploy, core.SourceGit, file("/etc/dokploy/compose/" + host + "/code/data:/up"), bind("/etc/dokploy/compose/"+host+"/code/data", "/up"), "/etc/dokploy/compose/" + host + "/code/data", ""},
		"its own folder":                {Dokploy, core.SourceGit, file("./data:/up"), bind("/etc/dokploy/compose/"+host+"/code/data", "/up"), "", ""},
		"its own folder, typed":         {Dokploy, core.SourceCompose, file("./data:/up"), bind("/etc/dokploy/compose/"+host+"/code/data", "/up"), "", ""},
		"a file that nobody could read": {Dokploy, core.SourceGit, "", bind("/etc/dokploy/compose/"+host+"/code/data", "/up"), "/etc/dokploy/compose/" + host + "/code/data", ""},
		"outside of the panel":          {Dokploy, core.SourceGit, file("/srv/up:/up"), bind("/srv/up", "/up"), "", ""},
		"a name that only looks alike":  {Coolify, core.SourceGit, file("/data/coolify-old/up:/up"), bind("/data/coolify-old/up", "/up"), "", ""},
		"storage from outside":          {Coolify, core.SourceGit, file("up:/up") + "volumes:\n  up:\n    external: true\n    name: everybody\n", volume("everybody", "/up"), "", "everybody"},
		"storage from outside, typed":   {Coolify, core.SourceCompose, file("up:/up") + "volumes:\n  up:\n    external: true\n    name: everybody\n", volume("everybody", "/up"), "", ""},
		"its own storage":               {Coolify, core.SourceGit, file("up:/up") + "volumes:\n  up:\n", volume(host+"_up", "/up"), "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := &oldServer{all: []core.Neighbor{box(host+"-app-1", "x", labels("com.docker.compose.project", host, "com.docker.compose.service", "app"), x.mount)}, files: map[string]string{}}
			h := one(t, composeItem(x.panel, host, x.source, x.text), s)
			got := h.Held(x.panel)
			same(t, "paths", strings.Join(got.Paths, " "), x.paths)
			same(t, "volumes", strings.Join(got.Volumes, " "), x.volumes)
		})
	}

	// A path that comes from a variable, of a service that does not run.
	i := composeItem(Dokploy, host, core.SourceGit, file("${UP}:/up"))
	i.Env = append(i.Env, core.EnvVar{Key: "UP", Value: "/etc/dokploy/shared/up"})
	same(t, "variable", strings.Join(one(t, i, &oldServer{}).Held(Dokploy).Paths, " "), "/etc/dokploy/shared/up")

	// An app of one container runs without such a folder, but nobody copied what is in it.
	h := one(t, item(Dokploy, KindApp, host), &oldServer{all: []core.Neighbor{box(host, "x", bind("/etc/dokploy/shared/up", "/up"), bind("/etc/dokploy/applications/"+host+"/files/data", "/data"))}, files: map[string]string{}})
	same(t, "single", strings.Join(h.Held(Dokploy).Paths, " "), "/etc/dokploy/shared/up")

	// Containers that belong to nobody.
	f := Found{Panel: Coolify, Own: []string{"coolify"}, Proxy: []string{"coolify-proxy"}}
	all := []core.Neighbor{box("coolify", "x", bind("/data/coolify/source", "/s")), box("coolify-proxy", "x", bind("/data/coolify/proxy", "/p")), box("mine", "x", bind("/data/coolify/mine", "/m"), bind("/srv", "/s"))}
	same(t, "strangers", strings.Join(f.Held(all, nil).Paths, " "), "/data/coolify/mine")
}
