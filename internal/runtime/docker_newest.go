package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/lazyre"
)

// What a registry has behind a tag is asked with HEAD requests of its own API (OCI distribution specification). The
// engine could be asked too, but it reads the whole description, which Docker Hub counts like a download.

const manifestKinds = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, " +
	"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"

var (
	digestPattern = lazyre.New(`^sha(?:256:[a-f0-9]{64}|512:[a-f0-9]{128})$`)
	challengePart = lazyre.New(`([a-z_]+)="([^"]*)"`)
)

var registryWeb = sync.OnceValue(func() *http.Client {
	// Anybody who makes apps can name a registry, and a registry names further addresses.
	t := httpx.Careful()
	t.MaxIdleConns, t.IdleConnTimeout = 4, 10*time.Second // asked once a day
	return &http.Client{Transport: t, Timeout: 20 * time.Second, CheckRedirect: func(to *http.Request, via []*http.Request) error {
		if len(via) >= 5 || via[0].URL.Scheme == "https" && to.URL.Scheme != "https" {
			return errors.New("the registry sends us to a place we do not go to")
		}
		return nil
	}}
})

// Newest returns the digest of what the registry hands out for an image today.
func (d *Docker) Newest(ctx context.Context, image string) (string, error) {
	image = strings.TrimSpace(image)
	name, tag := splitImage(image)
	if !imagePattern.MatchString(image) || strings.Contains(image, "@") || reservedName(name) {
		return "", errBadImage
	}
	a := asker{web: registryWeb(), tag: tag}
	host := registryOf(name)
	for _, l := range d.logins(ctx) {
		if l.Host == host {
			a.login = &l
		}
	}
	if host == "docker.io" {
		a.base, a.path = "https://registry-1.docker.io", plainName(name)
		if !strings.Contains(a.path, "/") {
			a.path = "library/" + a.path
		}
	} else {
		a.base, a.plain = "https://"+host, OnlyHere(name)
		if a.plain {
			a.base = "http://" + host
		}
		_, a.path, _ = strings.Cut(name, "/")
	}
	return a.ask(ctx)
}

// OnlyHere tells whether an image comes from a registry on the very machine that downloads it. Engines speak to those
// without encryption.
func OnlyHere(image string) bool {
	host := registryOf(image)
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

type asker struct {
	web        *http.Client
	base       string
	path, tag  string
	login      *Login
	plain      bool // the registry is on this machine
	permission string
}

func (a *asker) ask(ctx context.Context) (string, error) {
	res, err := a.head(ctx)
	if err == nil && res.StatusCode == http.StatusUnauthorized {
		if err = a.identify(ctx, res.Header.Get("WWW-Authenticate")); err == nil {
			res, err = a.head(ctx)
		}
	}
	if err != nil {
		return "", err
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the registry answered %d", res.StatusCode)
	}
	digest := res.Header.Get("Docker-Content-Digest")
	if !digestPattern.MatchString(digest) {
		return "", errors.New("the registry named no digest")
	}
	return digest, nil
}

func (a *asker) head(ctx context.Context) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, a.base+"/v2/"+a.path+"/manifests/"+a.tag, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", manifestKinds)
	if a.permission != "" {
		req.Header.Set("Authorization", a.permission)
	}
	res, err := a.web.Do(req)
	if err == nil {
		res.Body.Close()
	}
	return res, err
}

// identify does what the registry wants before it answers: the name and password themselves, or a pass from the
// address it names. Public images have such a pass too, for everybody.
func (a *asker) identify(ctx context.Context, wants string) error {
	kind, rest, _ := strings.Cut(wants, " ")
	switch strings.ToLower(kind) {
	case "basic":
		if a.login == nil {
			return errors.New("the registry wants a sign-in")
		}
		req := http.Request{Header: http.Header{}}
		req.SetBasicAuth(a.login.Username, a.login.Password)
		a.permission = req.Header.Get("Authorization")
		return nil
	case "bearer":
	default:
		return errors.New("the registry wants a sign-in of an unknown kind")
	}
	part := map[string]string{}
	for _, m := range challengePart.FindAllStringSubmatch(rest, -1) {
		part[m[1]] = m[2]
	}
	at, err := url.Parse(part["realm"])
	if err != nil || at.Host == "" || at.Scheme != "https" && !(a.plain && at.Scheme == "http" && OnlyHere(at.Host+"/")) { // the password goes there
		return errors.New("the registry names no safe address for its sign-in")
	}
	q := at.Query()
	q.Set("scope", "repository:"+a.path+":pull")
	if part["service"] != "" {
		q.Set("service", part["service"])
	}
	at.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, at.String(), nil)
	if err != nil {
		return err
	}
	if a.login != nil {
		req.SetBasicAuth(a.login.Username, a.login.Password)
	}
	res, err := a.web.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var pass struct {
		Token  string `json:"token"`
		Access string `json:"access_token"`
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the sign-in of the registry answered %d", res.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&pass); err != nil {
		return errors.New("the sign-in of the registry gave an answer that cannot be read")
	}
	if pass.Token == "" {
		pass.Token = pass.Access
	}
	if pass.Token == "" {
		return errors.New("the registry gave no pass")
	}
	a.permission = "Bearer " + pass.Token
	return nil
}

// Digests lists under which digests this machine got an image. There are none for one that never came from a registry.
func (d *Docker) Digests(ctx context.Context, artifact string) ([]string, error) {
	if !imagePattern.MatchString(artifact) {
		return nil, errBadImage
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	i, err := e.image(ctx, artifact)
	if err != nil {
		return nil, d.engineError(err)
	}
	var out []string
	for _, r := range i.RepoDigests {
		if _, digest, ok := strings.Cut(r, "@"); ok {
			out = append(out, digest)
		}
	}
	return out, nil
}
