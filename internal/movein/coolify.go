package movein

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

type coolifyApp struct {
	UUID, Name, FQDN text
	EnvironmentID    text `json:"environment_id"`
	BuildPack        text `json:"build_pack"`
	GitRepository    text `json:"git_repository"`
	GitFullURL       text `json:"git_full_url"`
	GitBranch        text `json:"git_branch"`
	ImageName        text `json:"docker_registry_image_name"`
	ImageTag         text `json:"docker_registry_image_tag"`
	Install          text `json:"install_command"`
	Build            text `json:"build_command"`
	Start            text `json:"start_command"`
	Ports            text `json:"ports_exposes"`
	Mappings         text `json:"ports_mappings"`
	Base             text `json:"base_directory"`
	Publish          text `json:"publish_directory"`
	HealthOn         text `json:"health_check_enabled"`
	HealthPath       text `json:"health_check_path"`
	Memory           text `json:"limits_memory"`
	CPUs             text `json:"limits_cpus"`
	Dockerfile       text `json:"dockerfile"`
	DockerfileAt     text `json:"dockerfile_location"`
	ComposeAt        text `json:"docker_compose_location"`
	ComposeRaw       text `json:"docker_compose_raw"`
	ComposeNames     text `json:"docker_compose_domains"`
	Before           text `json:"pre_deployment_command"`
	After            text `json:"post_deployment_command"`
	Login            text `json:"is_http_basic_auth_enabled"`
	PrivateKeyID     text `json:"private_key_id"`
	Options          text `json:"custom_docker_run_options"`
}

type coolifyDatabase struct {
	UUID, Name, Image, Type text
	EnvironmentID           text `json:"environment_id"`
	DatabaseType            text `json:"database_type"`
	Memory                  text `json:"limits_memory"`
	CPUs                    text `json:"limits_cpus"`

	PostgresUser     text `json:"postgres_user"`
	PostgresPassword text `json:"postgres_password"`
	PostgresDB       text `json:"postgres_db"`
	MySQLUser        text `json:"mysql_user"`
	MySQLPassword    text `json:"mysql_password"`
	MySQLRoot        text `json:"mysql_root_password"`
	MySQLDB          text `json:"mysql_database"`
	MariaUser        text `json:"mariadb_user"`
	MariaPassword    text `json:"mariadb_password"`
	MariaRoot        text `json:"mariadb_root_password"`
	MariaDB          text `json:"mariadb_database"`
	MongoUser        text `json:"mongo_initdb_root_username"`
	MongoPassword    text `json:"mongo_initdb_root_password"`
	RedisPassword    text `json:"redis_password"`
	KeyDBPassword    text `json:"keydb_password"`
	DragonPassword   text `json:"dragonfly_password"`
}

type coolifyService struct {
	UUID, Name    text
	EnvironmentID text          `json:"environment_id"`
	ComposeRaw    text          `json:"docker_compose_raw"`
	Applications  []coolifyPart `json:"applications"`
}

type coolifyPart struct{ Name, FQDN text }

type coolifyVariable struct {
	Key, Value text
	Real       text  `json:"real_value"`
	Preview    text  `json:"is_preview"`
	Build      text  `json:"is_buildtime"`
	Runtime    *text `json:"is_runtime"`
}

func readCoolify(ctx context.Context, c *client, want func(string) bool) (Result, error) {
	var out Result
	var apps []coolifyApp
	var dbs []coolifyDatabase
	var services []coolifyService
	for path, into := range map[string]any{"/applications": &apps, "/databases": &dbs, "/services": &services} {
		if err := c.get(ctx, path, into); errors.Is(err, errMissing) {
			return out, errOther.With(err)
		} else if err != nil {
			return out, err
		}
	}
	if len(apps)+len(dbs)+len(services) > maxItems {
		return out, errTooMany
	}
	places, err := coolifyPlaces(ctx, c)
	if err != nil {
		return out, err
	}
	hidden := false
	for _, d := range dbs {
		i := Item{ID: d.UUID.s(), Host: d.UUID.s(), Name: d.Name.s()}
		i.Project, i.Environment = places[d.EnvironmentID][0], places[d.EnvironmentID][1]
		i.App.MemoryMB, i.App.CPUMilli = memory(d.Memory.s()), cores(d.CPUs.s())
		x := database{engine: strings.TrimPrefix(cmp.Or(d.DatabaseType, d.Type).s(), "standalone-"), image: d.Image.s()}
		switch x.engine {
		case "postgresql":
			x.name, x.user, x.pass = d.PostgresDB.s(), d.PostgresUser.s(), string(d.PostgresPassword)
		case "mysql":
			x.name, x.user, x.pass, x.master = d.MySQLDB.s(), d.MySQLUser.s(), string(d.MySQLPassword), string(d.MySQLRoot)
		case "mariadb":
			x.name, x.user, x.pass, x.master = d.MariaDB.s(), d.MariaUser.s(), string(d.MariaPassword), string(d.MariaRoot)
		case "mongodb":
			x.user, x.pass = d.MongoUser.s(), string(d.MongoPassword)
		case "redis":
			x.pass = string(d.RedisPassword)
		case "keydb":
			x.pass = string(d.KeyDBPassword)
		case "dragonfly":
			x.pass = string(d.DragonPassword)
		}
		hidden = hidden || (x.pass == "" && ours[x.engine] != "")
		i.setDatabase(x)
		out.Items = append(out.Items, i)
	}
	first := len(out.Items)
	for _, a := range apps {
		i := a.item()
		i.Project, i.Environment = places[a.EnvironmentID][0], places[a.EnvironmentID][1]
		out.Items = append(out.Items, i)
	}
	for _, s := range services {
		i := Item{ID: s.UUID.s(), Host: s.UUID.s(), Name: s.Name.s()}
		i.Project, i.Environment = places[s.EnvironmentID][0], places[s.EnvironmentID][1]
		if s.ComposeRaw == "" {
			i.Kind, i.Blocked, hidden = KindCompose, blockedNoSource, true
		} else {
			i.setCompose(string(s.ComposeRaw))
		}
		out.Items = append(out.Items, i)
	}
	if err := coolifyServers(ctx, c, out.Items); err != nil {
		return out, err
	}
	if err := coolifyKeys(ctx, c, apps, out.Items[first:], want); err != nil {
		return out, err
	}
	// The other questions, one app at a time.
	silent := make([]bool, len(out.Items))
	err = each(ctx, len(out.Items)-first, func(ctx context.Context, n int) error {
		i := &out.Items[first+n]
		if !i.Blocked.IsZero() || !want(i.ID) {
			return nil
		}
		kind := "/applications/"
		if n >= len(apps) {
			kind = "/services/"
			if err := i.coolifyParts(ctx, c, services[n-len(apps)]); err != nil {
				return err
			}
		}
		at := kind + url.PathEscape(i.ID)
		var err error
		if silent[first+n], err = i.coolifyDetails(ctx, c, at); err != nil {
			return err
		}
		return i.coolifyTasks(ctx, c, at)
	})
	if err != nil {
		return out, err
	}
	for _, s := range silent {
		hidden = hidden || s
	}
	if hidden {
		out.Notes = append(out.Notes, noteHidden)
	}
	return out, nil
}

// coolifyServers finds the apps that run on other machines than the panel itself.
func coolifyServers(ctx context.Context, c *client, items []Item) error {
	var servers []struct {
		ID, UUID, Name, IP text
		Own                text `json:"is_coolify_host"`
	}
	if err := c.extra(ctx, "/servers", &servers); err != nil {
		return err
	}
	for _, s := range servers {
		if s.ID == "0" || s.Own.yes() || s.IP == "host.docker.internal" {
			continue
		}
		var there []struct{ UUID text }
		if err := c.extra(ctx, "/servers/"+url.PathEscape(s.UUID.s())+"/resources", &there); err != nil {
			return err
		}
		for _, x := range there {
			for n := range items {
				if items[n].ID == x.UUID.s() {
					items[n].Server = cmp.Or(s.Name, s.IP, s.UUID).s()
				}
			}
		}
	}
	return nil
}

// coolifyKeys asks for the private keys with which repositories are read.
func coolifyKeys(ctx context.Context, c *client, apps []coolifyApp, items []Item, want func(string) bool) error {
	var keys []struct {
		ID      text
		Private text `json:"private_key"`
	}
	asked := false
	for n, a := range apps {
		if a.PrivateKeyID == "" || items[n].Source != core.SourceGit || !want(items[n].ID) {
			continue
		}
		if !asked {
			if err := c.extra(ctx, "/security/keys", &keys); err != nil {
				return err
			}
			asked = true
		}
		for _, k := range keys {
			if k.ID == a.PrivateKeyID {
				items[n].RepoKey = string(k.Private)
			}
		}
	}
	return nil
}

// coolifyPlaces names the project and the environment behind every number of an environment.
func coolifyPlaces(ctx context.Context, c *client) (map[text][2]string, error) {
	var projects []struct{ UUID, Name text }
	if err := c.get(ctx, "/projects", &projects); err != nil && !errors.Is(err, errMissing) {
		return nil, err
	}
	type environment struct{ ID, Name text }
	all := make([][]environment, len(projects))
	err := each(ctx, len(projects), func(ctx context.Context, n int) error {
		// Older versions have the list only inside the project, newer ones in both places.
		var p struct{ Environments []environment }
		err := c.get(ctx, "/projects/"+url.PathEscape(projects[n].UUID.s()), &p)
		if all[n] = p.Environments; errors.Is(err, errMissing) {
			return nil
		}
		return err
	})
	places := map[text][2]string{}
	for n, list := range all {
		for _, e := range list {
			places[e.ID] = [2]string{projects[n].Name.s(), e.Name.s()}
		}
	}
	return places, err
}

func (a coolifyApp) item() Item {
	i := Item{ID: a.UUID.s(), Host: a.UUID.s(), Name: a.Name.s(), Kind: KindApp, Source: core.SourceGit}
	pack := a.BuildPack.s()
	if pack != "dockercompose" {
		i.App.MemoryMB, i.App.CPUMilli = memory(a.Memory.s()), cores(a.CPUs.s())
		i.App.Port = firstPort(a.Ports.s())
		i.App.RunCmd, i.App.BeforeCmd = a.Start.s(), a.Before.s()
		i.addDomains(a.FQDN.s(), "")
		if p := a.HealthPath.s(); a.HealthOn.yes() && strings.HasPrefix(p, "/") {
			i.App.HealthPath = p
		}
	}
	if a.After != "" {
		i.note(core.Tf("After publishing, the old panel also ran: %s. Gocker runs a command before a new version starts; set it in the settings.",
			"Eski panel yayından sonra şunu da çalıştırıyordu: %s. Gocker komutu yeni sürüm başlamadan önce çalıştırır; ayarlardan yazabilirsiniz.", a.After.s()))
	}
	if a.Login.yes() {
		i.note(noteLogin)
	}
	if a.Mappings != "" {
		i.note(notePorts)
	}
	if a.Options != "" {
		i.note(core.Tf("The old panel started it with special options for Docker: %s. They do not come along.",
			"Eski panel onu Docker için özel seçeneklerle başlatıyordu: %s. Bunlar gelmez.", a.Options.s()))
	}
	if pack == "dockerimage" {
		i.Source, i.Image = core.SourceImage, a.ImageName.s()
		switch tag := a.ImageTag.s(); {
		case strings.HasPrefix(tag, "sha256"):
			i.Image += "@sha256:" + strings.TrimLeft(strings.TrimPrefix(tag, "sha256"), "-:")
		case tag != "":
			i.Image += ":" + tag
		}
		return i
	}
	if a.Dockerfile != "" {
		i.Blocked = blockedTyped
		return i
	}
	if i.Repo = repository(cmp.Or(a.GitFullURL, a.GitRepository).s()); i.Repo == "" {
		i.Blocked = blockedNoSource
		return i
	}
	i.App.Branch, i.App.RootDir = a.GitBranch.s(), inside(a.Base.s())
	switch pack {
	case "dockercompose":
		i.Kind, i.App.Driver, i.Compose.File = KindCompose, core.DriverCompose, inside(a.ComposeAt.s())
		if hasTheirs(string(a.ComposeRaw)) {
			i.note(noteTheirNetwork)
		}
		i.Compose.Text = string(a.ComposeRaw)
		names := map[string]struct{ Domain text }{}
		_ = json.Unmarshal([]byte(a.ComposeNames), &names) // a list without names is an empty list there
		for service, n := range names {
			i.addDomains(n.Domain.s(), service)
		}
	case "dockerfile":
		i.App.BuildMethod, i.App.Dockerfile = core.BuildDockerfile, inside(a.DockerfileAt.s())
	default:
		i.App.BuildCmd = a.Build.s()
		if pack == "static" || a.Publish != "" && a.Publish != "/" {
			i.note(noteStatic)
		}
		if a.Install != "" {
			i.note(noteInstall(a.Install.s()))
		}
	}
	return i
}

func noteInstall(cmd string) core.Text {
	return core.Tf("It installed its packages with its own command: %s. Gocker chooses the command itself.", "Paketlerini kendi komutuyla kuruyordu: %s. Gocker bu komutu kendisi seçer.", cmd)
}

// repository makes a full address of what may be only owner/name.
func repository(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.Contains(s, "://") || strings.Contains(s, "@") {
		return s
	}
	return "https://github.com/" + strings.Trim(s, "/")
}

// coolifyParts asks under which names the containers of a service are visited.
func (i *Item) coolifyParts(ctx context.Context, c *client, s coolifyService) error {
	parts := s.Applications
	if len(parts) == 0 {
		at := "/services/" + url.PathEscape(i.ID)
		err := c.get(ctx, at+"/applications", &parts)
		if errors.Is(err, errMissing) {
			var one coolifyService
			err = c.get(ctx, at, &one)
			parts = one.Applications
		}
		if err != nil && !errors.Is(err, errMissing) {
			return err
		}
	}
	for _, p := range parts {
		i.addDomains(p.FQDN.s(), p.Name.s())
	}
	return nil
}

// coolifyDetails asks for variables and storage. silent: values are missing because the key may not see them.
func (i *Item) coolifyDetails(ctx context.Context, c *client, at string) (silent bool, err error) {
	var vars []coolifyVariable
	if err := c.get(ctx, at+"/envs", &vars); err != nil && !errors.Is(err, errMissing) {
		return false, err
	}
	var env []core.EnvVar
	filled := false
	for _, v := range vars {
		if v.Preview.yes() {
			continue
		}
		value := string(v.Value)
		if strings.Contains(value, "{{") && v.Real != "" { // a value that several apps share
			value = strings.Trim(string(v.Real), "'")
		}
		filled = filled || value != "" || v.Real != ""
		e := core.EnvVar{Key: v.Key.s(), Value: value, Secret: private(v.Key.s(), value)}
		e.Build = e.Secret && v.Build.yes() && v.Runtime != nil && !v.Runtime.yes()
		env = append(env, e)
	}
	silent = len(env) > 0 && !filled
	i.setEnv(env)
	if i.Kind == KindCompose {
		return silent, nil // its file says what it stores
	}
	var stored struct {
		Persistent []struct {
			Name  text
			Host  text `json:"host_path"`
			Mount text `json:"mount_path"`
		} `json:"persistent_storages"`
		Files []struct {
			Path   text `json:"fs_path"`
			Mount  text `json:"mount_path"`
			Text   text `json:"content"`
			Folder text `json:"is_directory"`
		} `json:"file_storages"`
	}
	if err := c.get(ctx, at+"/storages", &stored); err != nil && !errors.Is(err, errMissing) {
		return silent, err
	}
	for _, v := range stored.Persistent {
		i.addVolume(v.Name.s(), v.Host.s(), v.Mount.s())
	}
	for _, f := range stored.Files {
		if f.Folder.yes() {
			i.addVolume("", f.Path.s(), f.Mount.s())
		} else {
			i.addFile(f.Mount.s(), string(f.Text))
		}
	}
	if len(i.Volumes) > 0 {
		i.note(noteFiles)
	}
	return silent, nil
}

func (i *Item) addFile(to, content string) {
	if !strings.HasPrefix(to, "/") {
		return
	}
	i.Files = append(i.Files, core.ConfigFile{Path: to, Content: content, Secret: true})
}
