package deploy

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
	"github.com/boracomet/gocker/internal/store"
)

// A name leads to one app, but parts of it can lead to others: shop.example.com to the pages and shop.example.com/api to
// what they ask. Such a path hangs on the name: the DNS record, the certificate and the tunnel are those of the name.

const maxPaths = 50

var goodPath = lazyre.New(`^(/[A-Za-z0-9._~-]+)+$`)

// cutPath takes the path off an address a person typed, "" when there is none.
func cutPath(in string) (host, path string) {
	in = strings.TrimSpace(in)
	scheme, rest, ok := strings.Cut(in, "://")
	if !ok {
		scheme, rest = "", in
	}
	host, path, _ = strings.Cut(rest, "/")
	if path = strings.Trim(path, "/"); path == "" {
		return in, ""
	}
	if ok {
		host = scheme + "://" + host
	}
	return host, "/" + path
}

func cleanPath(in string) (string, error) {
	p := "/" + strings.Trim(strings.TrimSpace(in), "/")
	if len(p) > 200 || !goodPath.MatchString(p) || strings.Contains(p+"/", "/./") || strings.Contains(p+"/", "/../") {
		return "", core.Bad("path", "bad_path", core.T("Write the path like /api or /shop/admin, with letters, numbers and the signs . _ ~ - only.",
			"Yolu /api ya da /shop/admin gibi yazın; yalnızca İngilizce harfler, rakamlar ve . _ ~ - işaretleri olabilir."))
	}
	return p, nil
}

// addPath leads a part of a name to an app. The pages of both can then read each other's cookies, so it takes the right
// to change the app that has the name, too.
func (s *Service) addPath(ctx context.Context, p *core.Principal, app core.App, want core.Domain) (core.Domain, error) {
	var none core.Domain
	path, err := cleanPath(want.Path)
	if err != nil {
		return none, err
	}
	if err := checkPart(app, &want); err != nil {
		return none, err
	}
	if want.Service == "" && (!app.Web || app.Port == 0) {
		return none, errNotWeb
	}
	host, err := cleanName(want.Host)
	if err != nil {
		return none, err
	}
	names, err := s.st.Domains(ctx, "")
	if err != nil {
		return none, err
	}
	i := slices.IndexFunc(names, func(d core.Domain) bool { return d.Host == host })
	if i < 0 {
		leads, err := s.isRedirect(ctx, host)
		if err != nil {
			return none, err
		}
		if leads || s.panelName(host) {
			return none, errTaken()
		}
		e := core.Conflict("path_without_name", core.Tf("No app has the name %s yet. First add it, without a path, to the app that visitors shall see there. Then this path can lead to another one.",
			"%s adı henüz hiçbir uygulamanın değil. Önce adı, yol yazmadan, ziyaretçilerin orada göreceği uygulamaya ekleyin. Sonra bu yol başka bir uygulamaya götürebilir.", host))
		e.Field = "host"
		return none, e
	}
	name := names[i]
	root, err := s.st.App(ctx, name.AppID)
	if err != nil {
		return none, err
	}
	if p.LevelOn(root) < core.LevelManage {
		return none, &core.Error{Status: http.StatusForbidden, Code: "name_of_another", Field: "host", Message: core.Tf(
			"%s belongs to an app that you may not change. Ask somebody who may change both apps to add this path.",
			"%s, değiştirme yetkinizin olmadığı bir uygulamanın. Bu yolu eklemesini iki uygulamayı da değiştirebilen birinden isteyin.", host)}
	}
	d := name
	d.ID, d.AppID, d.Of, d.Path, d.Strip, d.Service, d.Port, d.CreatedAt = core.NewID("dom"), app.ID, name.AppID, path, want.Strip, want.Service, want.Port, core.Now()
	if _, why := s.arrives(root, app, d); !why.IsZero() {
		return none, core.Conflict("path_elsewhere", why)
	}
	have, err := s.st.Paths(ctx, root.ID)
	if err != nil {
		return none, err
	}
	if len(have) >= maxPaths {
		return none, core.Conflict("too_many_paths", core.Tf("The names of an app can have at most %d paths.", "Bir uygulamanın adlarında en fazla %d yol olabilir.", maxPaths))
	}
	if err := s.st.AddPath(ctx, name.ID, d); store.IsUnique(err) {
		e := core.Conflict("path_taken", core.Tf("%s already leads to an app.", "%s zaten bir uygulamaya götürüyor.", host+path))
		e.Field = "path"
		return none, e
	} else if store.IsForeignKey(err) {
		return none, core.ErrNotFound.With(err)
	} else if err != nil {
		return none, err
	}
	s.o.Audit.Record(ctx, p, "domain.add", "app", app.ID, map[string]any{"name": app.Name, "host": host + path, "of": root.Name})
	s.applyRoutes(ctx)
	if d.Service != "" {
		s.spawn(func() { s.openPart(s.base, app.ID, d) })
	}
	return d, nil
}

// arrives tells where the visitors of a path arrive: at a server, or here with "". why is set when they cannot get to
// the app from there.
func (s *Service) arrives(root, app core.App, d core.Domain) (server string, why core.Text) {
	switch {
	case !s.straight(root, d):
		return "", why
	case s.direct(app) && app.ServerID == root.ServerID:
		return root.ServerID, why
	}
	return "", core.Tf("The visitors of %s go straight to the server %s, and this app does not run there. Move it there, or let the visitors of that server come through the panel's machine.",
		"%s ziyaretçileri doğrudan %s sunucusuna gidiyor ve bu uygulama orada çalışmıyor. Uygulamayı oraya taşıyın ya da o sunucunun ziyaretçilerini panelin makinesinden geçirin.", d.Host, s.serverName(root.ServerID))
}

// pathsOf adds what the panel shows about the paths of one app: those that lead to it, as further addresses, and those of
// its names that lead to others.
func (s *Service) pathsOf(ctx context.Context, p *core.Principal, app core.App) (own []core.Domain, others []pathView, err error) {
	all, err := s.st.Paths(ctx, app.ID)
	if err != nil {
		return nil, nil, err
	}
	others = []pathView{}
	for _, d := range all {
		if d.AppID == app.ID {
			root, err := s.st.App(ctx, d.Of)
			if errors.Is(err, core.ErrNotFound) {
				continue // deleted just now, and the path with it
			} else if err != nil {
				return nil, nil, err
			}
			own = append(own, s.pathFor(p, root, app, d))
			continue
		}
		v := pathView{ID: d.ID, Host: d.Host, Path: d.Path}
		if to, err := s.st.App(ctx, d.AppID); err == nil && p.LevelOn(to) >= core.LevelView {
			v.AppID, v.AppName = to.ID, to.Name
		}
		others = append(others, v)
	}
	return own, others, nil
}

// pathView is a path that leads away from the app that has the name. AppID is "" for somebody who may not see that app.
type pathView struct {
	ID      string `json:"id"`
	Host    string `json:"host"`
	Path    string `json:"path"`
	AppID   string `json:"appId"`
	AppName string `json:"appName"`
}

// pathFor is domainFor for a path. Besides the troubles of its name it has one of its own.
func (s *Service) pathFor(p *core.Principal, root, app core.App, d core.Domain) core.Domain {
	d = domainFor(p, d)
	if _, why := s.arrives(root, app, d); !why.IsZero() {
		d.Status, d.LastError = domainError, why.In(localeFor(p))
	}
	return d
}

// removeDomain takes away a name or a path of one.
func (s *Service) removeDomain(ctx context.Context, app core.App, id string) (core.Domain, error) {
	d, err := s.domain(ctx, app, id)
	if err == nil {
		s.noteLeaving([]core.Domain{d})
		return d, s.st.DeleteDomain(ctx, app.ID, d.ID)
	}
	all, perr := s.st.Paths(ctx, app.ID)
	if i := slices.IndexFunc(all, func(d core.Domain) bool { return d.ID == id }); perr == nil && i >= 0 {
		return all[i], s.st.DeletePath(ctx, app.ID, id)
	}
	return d, cmp.Or(perr, err)
}
