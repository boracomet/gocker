package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Login is a sign-in for a registry with private images.
type Login struct{ Host, Username, Password string }

const hubServer = "https://index.docker.io/v1/" // the name Docker itself uses for its Hub

func (l Login) server() string {
	if l.Host == "docker.io" {
		return hubServer
	}
	return l.Host
}

func (l Login) auth() map[string]string {
	return map[string]string{"username": l.Username, "password": l.Password, "serveraddress": l.server()}
}

// registryOf is the host an image comes from: its first part, when that looks like one.
func registryOf(name string) string {
	first, _, more := strings.Cut(name, "/")
	if !more || !strings.ContainsAny(first, ".:") && first != "localhost" || strings.HasSuffix(first, "docker.io") {
		return "docker.io"
	}
	return strings.ToLower(first)
}

func (d *Docker) logins(ctx context.Context) []Login {
	if d.opts.Logins == nil {
		return nil
	}
	return d.opts.Logins(ctx)
}

// withLogin adds the sign-in for the registry of an image to a request, and only that one.
func (d *Docker) withLogin(ctx context.Context, name string) http.Header {
	host := registryOf(name)
	for _, l := range d.logins(ctx) {
		if l.Host == host {
			raw, _ := json.Marshal(l.auth())
			return http.Header{"X-Registry-Auth": {base64.URLEncoding.EncodeToString(raw)}}
		}
	}
	return nil
}

// buildLogins is the same for a build, which may use images from several registries.
func buildLogins(all []Login) http.Header {
	if len(all) == 0 {
		return nil
	}
	out := map[string]any{}
	for _, l := range all {
		out[l.server()] = l.auth()
	}
	raw, _ := json.Marshal(out)
	return http.Header{"X-Registry-Config": {base64.URLEncoding.EncodeToString(raw)}}
}

// cliConfig writes the sign-ins into a settings folder of its own for the docker command, so that nobody finds them
// in its arguments or variables. "" means that the usual one is right.
func cliConfig(all []Login) (dir string, remove func(), err error) {
	if len(all) == 0 {
		return "", func() {}, nil
	}
	dir, err = os.MkdirTemp("", "gocker-login-") // only for us: MkdirTemp makes it 0700
	if err != nil {
		return "", func() {}, err
	}
	remove = func() { _ = os.RemoveAll(dir) }
	auths := map[string]any{}
	for _, l := range all {
		auths[l.server()] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(l.Username + ":" + l.Password))}
	}
	conf := map[string]any{"auths": auths}
	usual := os.Getenv("DOCKER_CONFIG")
	if home, err := os.UserHomeDir(); err == nil && usual == "" {
		usual = filepath.Join(home, ".docker")
	}
	if usual != "" { // buildx often lies there
		conf["cliPluginsExtraDirs"] = []string{filepath.Join(usual, "cli-plugins")}
	}
	raw, err := json.Marshal(conf)
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, "config.json"), raw, 0o600)
	}
	if err != nil {
		remove()
		return "", func() {}, err
	}
	return dir, remove, nil
}

var (
	errLoginRefused = core.Bad("password", "login_refused", core.T(
		"The registry did not accept this user name and password. Many registries want an access token instead of the password.",
		"Depo bu kullanıcı adını ve parolayı kabul etmedi. Birçok depo parola yerine erişim anahtarı ister."))
	errRegistryAway = core.Bad("host", "registry_unreachable", core.T(
		"The registry did not answer. Check its address.", "Depo yanıt vermedi. Adresini kontrol edin."))
)

// TryLogin asks the registry, through the engine, whether a sign-in is right.
func (d *Docker) TryLogin(ctx context.Context, l Login) error {
	e, _, err := d.connect(ctx)
	if err != nil {
		return err
	}
	err = e.call(ctx, http.MethodPost, "/auth", nil, l.auth(), nil)
	if a := (*apiError)(nil); errors.As(err, &a) {
		m := strings.ToLower(a.Message)
		if a.Status == http.StatusUnauthorized || a.Status == http.StatusForbidden || strings.Contains(m, "unauthorized") || strings.Contains(m, "denied") || strings.Contains(m, "incorrect") {
			return errLoginRefused.With(err)
		}
		return errRegistryAway.With(err)
	}
	return d.engineError(err)
}

// post is do with extra headers and without a body.
func (e *engine) post(ctx context.Context, path string, q url.Values, h http.Header) (*http.Response, error) {
	return e.send(ctx, http.MethodPost, path, q, nil, "", h)
}
