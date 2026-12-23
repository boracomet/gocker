package runtime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// FoundProject is a compose project that runs without this panel.
type FoundProject struct {
	Project string         `json:"project"`
	Folder  string         `json:"folder"`
	Running int            `json:"running"` // containers
	Parts   []compose.Part `json:"services"`
	Service string         `json:"service"` // our guess at the one that answers the visitors
	Port    int            `json:"port"`

	files []string
}

// Found lists the compose projects on this engine that no app of the panel stands for.
func (c *Compose) Found(ctx context.Context) ([]FoundProject, error) {
	e, panel, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	var all []struct {
		Image, State string
		Labels       labels
		Ports        []struct {
			PrivatePort int
			Type        string
		}
	}
	q := url.Values{"all": {"1"}, "filters": {`{"label":["` + labelProject + `"]}`}}
	if err := e.call(ctx, http.MethodGet, "/containers/json", q, nil, &all); err != nil {
		return nil, c.d.engineError(err)
	}
	out := []FoundProject{}
	taken := map[string]bool{} // projects that belong to an app, or to another panel
	for _, x := range all {
		name := x.Labels[labelProject]
		if x.Labels[labelManaged] != "" {
			if x.Labels[labelPanel] != panel {
				taken[name] = true
			} else if _, err := c.o.Store.App(ctx, x.Labels[labelApp]); err == nil {
				taken[name] = true
			} else if !errors.Is(err, core.ErrNotFound) {
				return nil, err
			}
		}
		if strings.EqualFold(x.Labels[labelOneOff], "true") || !projectPattern(name) {
			continue
		}
		i := slices.IndexFunc(out, func(p FoundProject) bool { return p.Project == name })
		if i < 0 {
			i = len(out)
			out = append(out, FoundProject{Project: name, Folder: x.Labels[labelFolder], Parts: []compose.Part{}, files: strings.Split(x.Labels[labelConfigs], ",")})
		}
		p := &out[i]
		if x.State == "running" {
			p.Running++
		}
		part := compose.Part{Name: x.Labels[labelTheirApp], Image: x.Image, Ports: []int{}}
		for _, port := range x.Ports {
			if port.Type == "tcp" && !slices.Contains(part.Ports, port.PrivatePort) {
				part.Ports = append(part.Ports, port.PrivatePort)
			}
		}
		slices.Sort(part.Ports)
		if !slices.ContainsFunc(p.Parts, func(o compose.Part) bool { return o.Name == part.Name }) {
			p.Parts = append(p.Parts, part)
		}
	}
	out = slices.DeleteFunc(out, func(p FoundProject) bool { return taken[p.Project] })
	for i := range out {
		slices.SortFunc(out[i].Parts, func(a, b compose.Part) int { return strings.Compare(a.Name, b.Name) })
		out[i].Service, out[i].Port = compose.Guess(out[i].Parts)
	}
	slices.SortFunc(out, func(a, b FoundProject) int { return strings.Compare(a.Project, b.Project) })
	return out, nil
}

// projectPattern follows the rule of compose for names of projects.
func projectPattern(s string) bool {
	return s != "" && len(s) <= 100 && s[0] != '-' && s[0] != '_' && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_'
	})
}

var errProjectFiles = core.Conflict("project_files", core.T(
	"The compose file of this project was not found on the machine. Perhaps it was moved, or another program made the project. Create a new app from its compose file instead.",
	"Bu projenin compose dosyası makinede bulunamadı. Taşınmış olabilir ya da projeyi başka bir program oluşturmuştur. Bunun yerine compose dosyasından yeni bir uygulama oluşturun."))

// Adopt reads the compose file of a project that runs already. Nothing is changed by it.
func (c *Compose) Adopt(ctx context.Context, project string) (folder, text string, err error) {
	all, err := c.Found(ctx)
	if err != nil {
		return "", "", err
	}
	i := slices.IndexFunc(all, func(p FoundProject) bool { return p.Project == project })
	if i < 0 {
		return "", "", core.Bad("project", "no_project", core.T("This project does not run any more, or it already belongs to an app.", "Bu proje artık çalışmıyor ya da zaten bir uygulamaya ait."))
	}
	p := all[i]
	folder = path.Clean(p.Folder)
	if !path.IsAbs(folder) || folder == "/" {
		return "", "", errProjectFiles
	}
	mounts := []mount{{Type: "bind", Source: folder, Target: folder, ReadOnly: true}}
	args := []string{cliBinary, "compose", "-p", project, "--project-directory", folder}
	for _, f := range p.files {
		if !path.IsAbs(f) {
			return "", "", errProjectFiles
		}
		if dir := path.Dir(f); !slices.ContainsFunc(mounts, func(m mount) bool { _, in := compose.Within(m.Source, dir); return in }) {
			mounts = append(mounts, mount{Type: "bind", Source: dir, Target: dir, ReadOnly: true})
		}
		args = append(args, "-f", f)
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return "", "", err
	}
	w, err := c.d.openWorkshop(ctx, e, panel, io.Discard, mounts...)
	var a *apiError
	if errors.As(err, &a) && a.Status == http.StatusBadRequest { // the engine does not find a folder
		return "", "", errProjectFiles.With(err)
	}
	if err != nil {
		return "", "", err
	}
	defer w.close(ctx)
	cmd := []string{"cat", p.files[0]}
	if len(p.files) > 1 { // put together as compose does it, with the variables still in it
		cmd = append(args, "config", "--no-interpolate")
	}
	var out, said limited
	if err := w.run(ctx, "reading the project", nil, &out, &said, cmd...); err != nil {
		if code := (*exitError)(nil); errors.As(err, &code) {
			err = errProjectFiles.With(errors.New(tail(said.String(), 500)))
		}
		return "", "", err
	}
	return folder, out.String(), nil
}

// StoredVolumes lists the storage of an app by the names the panel uses.
func (c *Compose) StoredVolumes(ctx context.Context, appID string) ([]string, error) {
	app, err := c.o.Store.App(ctx, appID)
	if err != nil {
		return nil, err
	}
	if app.Compose.Project == "" {
		return c.d.StoredVolumes(ctx, appID)
	}
	e, _, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	found, err := projectVolumes(ctx, e, app.Compose.Project)
	if err != nil {
		return nil, c.d.engineError(err)
	}
	out := make([]string, 0, len(found))
	for name := range found {
		out = append(out, name)
	}
	slices.Sort(out)
	return out, nil
}

// projectVolumes lists the storage of a project that existed before, by the names the panel uses.
func projectVolumes(ctx context.Context, e *engine, project string) (map[string]string, error) {
	var found struct {
		Volumes []struct {
			Name   string
			Labels labels
		}
	}
	if err := e.call(ctx, http.MethodGet, "/volumes", withLabels(labels{labelProject: project}), nil, &found); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, v := range found.Volumes {
		if v.Labels[labelProject] == project && v.Labels[labelKey] != "" {
			out[compose.StoreName(v.Labels[labelKey])] = v.Name
		}
	}
	return out, nil
}
