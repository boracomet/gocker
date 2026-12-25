package deploy

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Somebody who wants to try something first makes a second app with the settings of the live one. It has no data and
// no domain, and it does not start by itself: its variables may still name the database of the live app.

var errAdopted = core.Conflict("cannot_copy", core.T(
	"This project was started outside Gocker and works in a folder of its own. A copy would work in the same folder.",
	"Bu proje Gocker dışında başlatılmış ve kendi klasöründe çalışıyor. Kopyası da aynı klasörde çalışırdı."))

type copyBody struct {
	Name        string `json:"name"`
	Environment string `json:"environmentId"`
	Branch      string `json:"branch"` // "" = the same one
}

// reaches names a variable that leads to another app.
type reaches struct {
	Key string `json:"key"`
	App string `json:"app"`
}

func (s *Service) duplicateApp(c *gin.Context) {
	app, p, ok := s.app(c, core.LevelManage)
	if !ok {
		return
	}
	var b copyBody
	if !httpx.Bind(c, &b) {
		return
	}
	ctx := c.Request.Context()
	made, err := s.duplicate(ctx, p, app, b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "app.copy", "app", made.ID, map[string]any{"name": made.Name, "from": app.Name})
	s.welcome(ctx, p, made)
	v, err := s.view(ctx, p, made)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"item": v})
}

func (s *Service) duplicate(ctx context.Context, p *core.Principal, from core.App, b copyBody) (made core.App, err error) {
	if from.Compose.Project != "" {
		return made, errAdopted
	}
	if from.Preview.Of != "" {
		return made, errIsPreview
	}
	if err := onHost(p, from); err != nil {
		return made, err
	}
	if from.Source == core.SourceGit {
		if _, err := s.usableRepo(ctx, p, from.RepoID); err != nil {
			return made, err
		}
	}
	d, err := s.likeness(ctx, from)
	if err != nil {
		return made, err
	}
	if d.env, err = s.st.Env(ctx, from.ID); err != nil {
		return made, err
	}
	if from.Source == core.SourceCompose {
		if d.app.Compose.Text, err = s.st.ComposeText(ctx, from.ID); err != nil {
			return made, err
		}
	}
	a := &d.app
	a.Name, a.CreatedBy = b.Name, p.UserID
	a.Desired = core.StateStopped // so new code does not start it either, until somebody publishes it
	if b.Branch != "" && b.Branch != from.Branch && a.Source == core.SourceGit {
		a.Branch, a.TagPattern = b.Branch, ""
	}
	a.EnvironmentID, a.ProjectID = "", ""
	if err := s.place(ctx, p, a, b.Environment); err != nil {
		return made, err
	}
	if err := checkApp(a); err != nil {
		return made, err
	}
	if made, err = s.insert(ctx, d); err != nil {
		return made, err
	}
	if err := s.copyRest(ctx, p, from, made); err != nil {
		return made, errors.Join(err, s.st.DeleteApp(context.WithoutCancel(ctx), made.ID))
	}
	return s.st.App(ctx, made.ID)
}

// copyRest brings what is stored beside an app: its files, its sent code, and who may open it.
func (s *Service) copyRest(ctx context.Context, p *core.Principal, from, made core.App) error {
	files, err := s.st.ConfigFiles(ctx, from.ID)
	if err == nil && len(files) > 0 {
		err = s.st.SetConfigFiles(ctx, made.ID, files)
	}
	if err != nil {
		return err
	}
	if err := s.copyGuard(ctx, from, made); err != nil {
		return err
	}
	if from.Source == core.SourceUpload {
		return s.o.Code.Copy(ctx, from.ID, made.ID, p.UserID)
	}
	return nil
}

// reaches looks for the names of other apps in the variables of app, such as the address of a database. Somebody who
// made a copy wants to know before it starts.
func (s *Service) reaches(ctx context.Context, p *core.Principal, app core.App) ([]reaches, error) {
	env, err := s.st.StartEnv(ctx, app)
	if err != nil {
		return nil, err
	}
	all, err := s.visible(ctx, p)
	if err != nil {
		return nil, err
	}
	out := []reaches{}
	for _, a := range all {
		if a.ID == app.ID {
			continue
		}
		for _, v := range env {
			if core.LeadsTo(v.Value, a.Slug) {
				out = append(out, reaches{v.Key, a.Name})
			}
		}
	}
	slices.SortFunc(out, func(a, b reaches) int { return strings.Compare(a.Key+" "+a.App, b.Key+" "+b.App) })
	return out, nil
}
