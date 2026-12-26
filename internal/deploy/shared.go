package deploy

import (
	"context"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// Shared variables are kept once and used by several apps, such as the address of a mail server. An app takes one by
// its name; the next version that starts gets the value of that moment.

const maxShared = 200

var errShareRight = &core.Error{Status: 403, Code: "share_right", Field: "env", Message: core.T(
	"Only somebody who manages the panel's settings can give a shared variable to an app.",
	"Bir ortak değişkeni uygulamaya yalnızca panel ayarlarını yönetebilen biri ekleyebilir.")}

func (s *Service) sharedByKey(ctx context.Context) (map[string]store.SharedVar, error) {
	list, err := s.st.SharedEnv(ctx)
	out := make(map[string]store.SharedVar, len(list))
	for _, v := range list {
		out[v.Key] = v
	}
	return out, err
}

// take gives v the value of its shared variable. Whoever starts an app with a value can read it, so choosing one
// takes the right to manage them all.
func take(v *core.EnvVar, shared map[string]store.SharedVar, allowed bool) error {
	if !allowed {
		return errShareRight
	}
	g, ok := shared[v.Shared]
	if !ok {
		return core.Bad("env", "unknown_shared", core.Tf("There is no shared variable called %s.", "%s adında bir ortak değişken yok.", cut(v.Shared, 40)))
	}
	v.Value, v.Secret = g.Value, g.Secret
	return nil
}

// fillShared does that for the variables of a new app.
func (s *Service) fillShared(ctx context.Context, p *core.Principal, env []core.EnvVar) error {
	var shared map[string]store.SharedVar
	for i := range env {
		if env[i].Shared == "" {
			continue
		}
		if shared == nil {
			var err error
			if shared, err = s.sharedByKey(ctx); err != nil {
				return err
			}
		}
		if err := take(&env[i], shared, p.Can(core.CapSettings)); err != nil {
			return err
		}
	}
	return nil
}

type sharedView struct {
	Key       string    `json:"key"`
	Value     string    `json:"value"` // "" for a secret
	Secret    bool      `json:"secret"`
	UpdatedAt int64     `json:"updatedAt"`
	Source    string    `json:"source"`  // the place in the vault, "" = it was written here
	ReadAt    int64     `json:"readAt"`  // when it was last read from there
	Problem   core.Text `json:"problem"` // why that did not work since
	Used      int       `json:"used"`    // by how many apps
	Apps      []useRef  `json:"apps"`    // those the person may see
}

type useRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (s *Service) sharedView(ctx context.Context, p *core.Principal, v store.SharedVar) (sharedView, []core.App, error) {
	out := sharedView{Key: v.Key, Value: v.Value, Secret: v.Secret, UpdatedAt: v.UpdatedAt, Source: v.Source, ReadAt: v.ReadAt, Problem: vaultText(v.Problem), Used: len(v.Apps), Apps: []useRef{}}
	if v.Secret {
		out.Value = ""
	}
	var apps []core.App
	for _, id := range v.Apps {
		a, err := s.st.App(ctx, id)
		if errors.Is(err, core.ErrNotFound) { // deleted since the list was read
			out.Used--
			continue
		} else if err != nil {
			return out, nil, err
		}
		apps = append(apps, a)
		if p.LevelOn(a) >= core.LevelView {
			out.Apps = append(out.Apps, useRef{a.ID, a.Name})
		}
	}
	return out, apps, nil
}

func (s *Service) listShared(c *gin.Context) {
	ctx := c.Request.Context()
	list, err := s.st.SharedEnv(ctx)
	items := make([]sharedView, 0, len(list))
	for _, v := range list {
		var one sharedView
		if one, _, err = s.sharedView(ctx, httpx.User(c), v); err != nil {
			break
		}
		items = append(items, one)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"items": items})
}

func (s *Service) putShared(c *gin.Context) {
	var in struct {
		Value  *string `json:"value"` // null keeps the old one
		Secret bool    `json:"secret"`
		Source *string `json:"source"` // the value is read from this place in the vault; null and no value: as before
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx, p := c.Request.Context(), httpx.User(c)
	v := core.EnvVar{Key: c.Param("key"), Secret: in.Secret}
	source := ""
	if in.Source != nil {
		source = strings.TrimSpace(*in.Source)
	} else if in.Value == nil {
		all, err := s.sharedByKey(ctx)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		source = all[v.Key].Source
	}
	if source != "" {
		vault, err := s.vault(ctx)
		if err == nil && vault == nil {
			err = errNoVault
		}
		var value string
		if err == nil {
			value, err = s.fromVault(ctx, vault, source)
		}
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		v.Secret, in.Value = true, &value
	}
	view, err := s.saveShared(ctx, p, v, in.Value, source)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, p, "variable.shared", "settings", v.Key, map[string]any{"name": v.Key})
	httpx.OK(c, gin.H{"item": view})
}

func (s *Service) saveShared(ctx context.Context, p *core.Principal, v core.EnvVar, value *string, source string) (sharedView, error) {
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.sharedByKey(ctx)
	if err != nil {
		return sharedView{}, err
	}
	old, known := all[v.Key]
	switch {
	case value != nil:
		v.Value = *value
	case known && (v.Secret || !old.Secret):
		v.Value = old.Value
	default: // new, or a secret that would become readable
		return sharedView{}, core.Bad("value", "missing_value", core.T("Please type the value.", "Lütfen değeri yazın."))
	}
	if err := checkEnv([]core.EnvVar{v}); err != nil {
		return sharedView{}, err
	}
	if !known && len(all) >= maxShared {
		return sharedView{}, core.Conflict("too_many_variables", core.Tf("At most %d shared variables fit.", "En fazla %d ortak değişken olabilir.", maxShared))
	}
	old.EnvVar, old.UpdatedAt, old.Source, old.ReadAt, old.Problem = v, core.Now(), source, 0, ""
	if source != "" {
		old.ReadAt = old.UpdatedAt
	}
	view, apps, err := s.sharedView(ctx, p, old)
	if err != nil {
		return view, err
	}
	for _, a := range apps { // the value may decide which program an app without a container starts
		if err := onHost(p, a); err != nil {
			return view, err
		}
	}
	return view, s.st.SetSharedVar(ctx, v, source)
}

func (s *Service) deleteShared(c *gin.Context) {
	ctx, key := c.Request.Context(), c.Param("key")
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.sharedByKey(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v, ok := all[key]
	if !ok {
		httpx.Fail(c, core.ErrNotFound)
		return
	}
	if len(v.Apps) > 0 {
		httpx.Fail(c, core.Conflict("in_use", core.Tf("%s is still used by %d apps. Take it out of their variables first.", "%s hâlâ %d uygulama tarafından kullanılıyor. Önce onların değişkenlerinden çıkarın.", key, len(v.Apps))))
		return
	}
	if err := s.st.DeleteSharedVar(ctx, key); err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "variable.shared_delete", "settings", key, map[string]any{"name": key})
	httpx.OK(c, nil)
}
