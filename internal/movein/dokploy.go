package movein

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

type dokployProject struct {
	Name, Env    text
	Environments []struct {
		Name, Env text
		dokployContents
	}
	dokployContents // before version 0.26 there were no environments
}

type dokployContents struct {
	Applications, Compose, Postgres, MySQL, MariaDB, Mongo, Redis, LibSQL []map[string]json.RawMessage
}

// dokployThing is an app, a project of several containers or a database. Each kind fills its own part.
type dokployThing struct {
	Name, AppName, Env, Command          text
	BuildSecrets                         text
	SourceType, BuildType                text
	Repository, Owner, Branch, BuildPath text
	GitlabRepository, GitlabOwner        text
	GitlabPathNamespace                  text
	GitlabBranch, GitlabBuildPath        text
	GiteaRepository, GiteaOwner          text
	GiteaBranch, GiteaBuildPath          text
	BitbucketRepository, BitbucketOwner  text
	BitbucketRepositorySlug              text
	BitbucketBranch, BitbucketBuildPath  text
	CustomGitURL                         text `json:"customGitUrl"`
	CustomGitBranch, CustomGitBuildPath  text
	CustomGitSSHKeyID                    text       `json:"customGitSSHKeyId"`
	CustomGitSSHKey                      dokployKey `json:"customGitSSHKey"` // older versions send it along
	ServerID                             text       `json:"serverId"`
	Server                               struct{ Name text }
	Gitlab                               *struct {
		GitlabURL text `json:"gitlabUrl"`
	}
	Gitea *struct {
		GiteaURL text `json:"giteaUrl"`
	}
	DockerImage, Username, RegistryID     text
	Dockerfile, PublishDirectory          text
	MemoryLimit, CPULimit, Replicas       text
	ComposeFile, ComposePath, ComposeType text

	DatabaseName, DatabaseUser, DatabasePassword, DatabaseRootPassword text

	Domains []dokployDomain
	Mounts  []dokployMount
	Ports   []json.RawMessage
	// Visitors of the app have to sign in with one of these.
	Security []json.RawMessage
}

type dokployKey struct{ PrivateKey text }

type dokployDomain struct {
	Host, HTTPS, Path, Port, ServiceName, DomainType text
}

type dokployMount struct {
	Type, HostPath, VolumeName, FilePath, Content, MountPath text
}

func readDokploy(ctx context.Context, c *client, want func(string) bool) (Result, error) {
	var out Result
	var projects []dokployProject
	if err := c.get(ctx, "/project.all", &projects); errors.Is(err, errMissing) {
		return out, errOther.With(err)
	} else if err != nil {
		return out, err
	}
	type place struct {
		ask    string // the question for its details
		engine string
		shared map[string]map[string]string
	}
	var places []place
	add := func(p dokployProject, name, env string, all dokployContents) {
		shared := map[string]map[string]string{"project": values(string(p.Env)), "environment": values(env)}
		for _, k := range []struct {
			kind, id, engine string
			list             []map[string]json.RawMessage
		}{
			{"application", "applicationId", "", all.Applications}, {"compose", "composeId", "", all.Compose},
			{"postgres", "postgresId", "postgresql", all.Postgres}, {"mysql", "mysqlId", "mysql", all.MySQL}, {"mariadb", "mariadbId", "mariadb", all.MariaDB},
			{"mongo", "mongoId", "mongodb", all.Mongo}, {"redis", "redisId", "redis", all.Redis}, {"libsql", "libsqlId", "libSQL", all.LibSQL},
		} {
			for _, x := range k.list {
				word := func(key string) string {
					var v text
					_ = json.Unmarshal(x[key], &v) // text takes everything that is JSON; what is missing stays empty
					return v.s()
				}
				id := word(k.id)
				i := Item{ID: id, Name: word("name"), Host: word("appName"), Project: p.Name.s(), Environment: name}
				switch {
				case k.engine != "":
					i.Kind = KindDatabase
				case k.kind == "compose":
					i.Kind = KindCompose
				default:
					i.Kind = KindApp
				}
				out.Items = append(out.Items, i)
				places = append(places, place{"/" + k.kind + ".one?" + url.Values{k.id: {id}}.Encode(), k.engine, shared})
			}
		}
	}
	for _, p := range projects {
		add(p, "production", "", p.dokployContents)
		for _, e := range p.Environments {
			add(p, e.Name.s(), string(e.Env), e.dokployContents)
		}
	}
	if len(out.Items) > maxItems {
		return out, errTooMany
	}
	return out, each(ctx, len(out.Items), func(ctx context.Context, n int) error {
		i := &out.Items[n]
		if !want(i.ID) && i.Host != "" {
			return nil
		}
		if p := places[n]; ours[p.engine] == "" && p.engine != "" {
			i.Blocked = blockedEngine(p.engine)
			return nil
		}
		var x dokployThing
		if err := c.get(ctx, places[n].ask, &x); errors.Is(err, errMissing) { // deleted in this very moment
			i.Blocked = blockedNoSource
			return nil
		} else if err != nil {
			return err
		}
		if i.Host = cmp.Or(x.AppName.s(), i.Host); !want(i.ID) { // only the name others call it by was missing
			return nil
		}
		x.fill(i, places[n].engine, places[n].shared)
		if x.ServerID != "" {
			i.Server = cmp.Or(x.Server.Name, x.ServerID).s()
		}
		if i.Kind != KindDatabase && i.Blocked.IsZero() {
			if err := i.dokployTasks(ctx, c); err != nil {
				return err
			}
		}
		if x.SourceType != "git" || i.Repo == "" || x.CustomGitSSHKeyID == "" {
			return nil
		}
		if x.CustomGitSSHKey.PrivateKey == "" {
			if err := c.extra(ctx, "/sshKey.one?"+url.Values{"sshKeyId": {x.CustomGitSSHKeyID.s()}}.Encode(), &x.CustomGitSSHKey); err != nil {
				return err
			}
		}
		i.RepoKey = string(x.CustomGitSSHKey.PrivateKey)
		return nil
	})
}

func values(env string) map[string]string {
	out := map[string]string{}
	for _, v := range parseEnv(env) {
		out[v.Key] = v.Value
	}
	return out
}

func (x dokployThing) fill(i *Item, engine string, shared map[string]map[string]string) {
	env := parseEnv(string(x.Env))
	for _, v := range parseEnv(string(x.BuildSecrets)) {
		v.Secret, v.Build = true, true
		env = append(env, v)
	}
	i.resolve(env, shared)
	i.App.MemoryMB, i.App.CPUMilli = memory(x.MemoryLimit.s()), cores(x.CPULimit.s())
	if engine != "" {
		i.setDatabase(database{engine: engine, image: x.DockerImage.s(), name: x.DatabaseName.s(), user: x.DatabaseUser.s(),
			pass: string(x.DatabasePassword), master: string(x.DatabaseRootPassword), env: env})
		return
	}
	i.setEnv(env)
	if i.Kind == KindCompose {
		x.compose(i)
	} else {
		x.app(i)
	}
	for _, d := range x.Domains {
		if d.DomainType != "preview" {
			i.addDomain(d.Host.s(), d.Path.s(), d.ServiceName.s(), d.Port.n(), d.HTTPS.yes())
		}
	}
	for _, m := range x.Mounts {
		switch to := m.MountPath.s(); {
		case i.Kind == KindCompose:
			i.note(noteMade)
		case m.Type == "file":
			i.addFile(to, string(m.Content))
		default:
			i.addVolume(m.VolumeName.s(), m.HostPath.s(), to)
		}
	}
	if len(i.Volumes) > 0 {
		i.note(noteFiles)
	}
	if len(x.Ports) > 0 {
		i.note(notePorts)
	}
	if len(x.Security) > 0 {
		i.note(noteLogin)
	}
}

func (x dokployThing) app(i *Item) {
	i.App.RunCmd = x.Command.s()
	if n := x.Replicas.n(); n > 1 {
		i.note(core.Tf("It ran %d times at once. Set that again in the settings once it is published.", "Aynı anda %d kopyası çalışıyordu. Yayınladıktan sonra ayarlardan yeniden seçin.", n))
	}
	if x.SourceType == "docker" {
		i.Source, i.Image = core.SourceImage, x.DockerImage.s()
		if x.Username != "" || x.RegistryID != "" {
			i.note(noteRegistry)
		}
		return
	}
	i.Source = core.SourceGit
	var folder string
	if i.Repo, i.App.Branch, folder = x.code(); i.Repo == "" {
		i.Blocked = blockedNoSource
		if x.SourceType == "drop" {
			i.Blocked = blockedSent
		}
		return
	}
	i.App.RootDir = inside(folder)
	if x.BuildType == "dockerfile" {
		i.App.BuildMethod, i.App.Dockerfile = core.BuildDockerfile, inside(x.Dockerfile.s())
	} else if x.BuildType == "static" || x.PublishDirectory != "" {
		i.note(noteStatic)
	}
}

func (x dokployThing) compose(i *Item) {
	if x.ComposeType == "stack" {
		i.note(core.T("It was a stack for several machines. Here it runs on one.", "Birden çok makine için bir yığındı (stack). Burada tek makinede çalışır."))
	}
	if x.SourceType == "raw" {
		if x.ComposeFile.s() == "" {
			i.Blocked = blockedNoSource
			return
		}
		i.setCompose(string(x.ComposeFile))
		return
	}
	i.Source, i.App.Driver, i.Compose.File, i.Compose.Text = core.SourceGit, core.DriverCompose, inside(x.ComposePath.s()), string(x.ComposeFile)
	if i.Repo, i.App.Branch, _ = x.code(); i.Repo == "" {
		i.Blocked = blockedNoSource
	}
	if hasTheirs(i.Compose.Text) {
		i.note(noteTheirNetwork)
	}
}

// code says where the code is, in which branch and folder.
func (x dokployThing) code() (repo, branch, folder string) {
	at := func(server, owner, name string) string {
		if owner == "" || name == "" {
			return ""
		}
		return strings.TrimRight(server, "/") + "/" + owner + "/" + name
	}
	switch x.SourceType {
	case "git":
		return x.CustomGitURL.s(), x.CustomGitBranch.s(), x.CustomGitBuildPath.s()
	case "github":
		return at("https://github.com", x.Owner.s(), x.Repository.s()), x.Branch.s(), x.BuildPath.s()
	case "gitlab":
		server := "https://gitlab.com"
		if x.Gitlab != nil && x.Gitlab.GitlabURL != "" {
			server = x.Gitlab.GitlabURL.s()
		}
		if full := x.GitlabPathNamespace.s(); strings.Contains(full, "/") {
			return strings.TrimRight(server, "/") + "/" + full, x.GitlabBranch.s(), x.GitlabBuildPath.s()
		}
		return at(server, x.GitlabOwner.s(), x.GitlabRepository.s()), x.GitlabBranch.s(), x.GitlabBuildPath.s()
	case "bitbucket":
		return at("https://bitbucket.org", x.BitbucketOwner.s(), cmp.Or(x.BitbucketRepositorySlug, x.BitbucketRepository).s()), x.BitbucketBranch.s(), x.BitbucketBuildPath.s()
	case "gitea":
		if x.Gitea != nil {
			return at(x.Gitea.GiteaURL.s(), x.GiteaOwner.s(), x.GiteaRepository.s()), x.GiteaBranch.s(), x.GiteaBuildPath.s()
		}
	}
	return "", "", ""
}

var sharedValue = lazyre.New(`\$\{\{\s*(?:(project|environment)\.)?([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)

// resolve puts in the values that belong to the whole project or environment, or to another variable of the app.
func (i *Item) resolve(env []core.EnvVar, shared map[string]map[string]string) {
	own := map[string]string{}
	for _, v := range env {
		own[v.Key] = v.Value
	}
	var open []string
	for n := range env {
		v := &env[n]
		v.Value = sharedValue.ReplaceAllStringFunc(v.Value, func(all string) string {
			m := sharedValue.FindStringSubmatch(all)
			from := own
			if m[1] != "" {
				from = shared[m[1]]
			}
			if s, ok := from[m[2]]; ok && !strings.Contains(s, "${{") {
				return s
			}
			if !slices.Contains(open, v.Key) {
				open = append(open, v.Key)
			}
			return all
		})
		v.Secret = v.Secret || private(v.Key, v.Value)
	}
	if len(open) > 0 {
		i.note(noteOpen(open))
	}
}
