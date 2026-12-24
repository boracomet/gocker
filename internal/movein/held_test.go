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

	// Containers that stay, whoever they belong to.
	all := []core.Neighbor{box("mine", "x", bind("/data/coolify/mine", "/m"), bind("/srv", "/s"), volume("old", "/o")), box("other", "x", bind("/data/coolify/mine/", "/m"))}
	got := Mounted(Coolify, all...)
	same(t, "mounted", strings.Join(got.Paths, " ")+" "+strings.Join(got.Volumes, " "), "/data/coolify/mine old")
}

func TestPathsInTexts(t *testing.T) {
	for in, want := range map[string]string{
		"${UP:-/etc/dokploy/shared/up}:/up":                     "/etc/dokploy/shared/up",
		"${UP-/etc/dokploy/shared/up}:/up":                      "/etc/dokploy/shared/up",
		"${UP:+/etc/dokploy/up}":                                "/etc/dokploy/up",
		"/etc//dokploy///shared/up:/up":                         "/etc/dokploy/shared/up",
		"file:///etc/dokploy/a and /etc/dokploy/b/":             "/etc/dokploy/a /etc/dokploy/b",
		"${ROOT}/etc/dokploy/a":                                 "/etc/dokploy/a", // ROOT may be empty
		"'/etc/dokploy'":                                        "/etc/dokploy",
		"/etc/dokploy-old/up /srv/etc/dokploy/up ./etc/dokploy": "",
	} {
		same(t, in, strings.Join(Uses(Dokploy, in), " "), want)
	}
}

func TestContainersBehindTheOldWebServer(t *testing.T) {
	rule := labels("traefik.enable", "true", "traefik.http.routers.a.rule", "Host(`a.example.com`)")
	f := Found{Panel: Coolify, Own: []string{"coolify"}, Proxy: []string{"coolify-proxy"}}
	all := []core.Neighbor{box("coolify", "x", rule), box("mine", "x", rule), box("known", "x", rule), box("silent", "x")}
	same(t, "behind", strings.Join(f.Behind(all, []Holding{{Old: all[2:3]}}), "; "), "mine (a.example.com)")
}
