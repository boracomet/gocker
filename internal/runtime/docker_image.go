package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const imagePrefix = "gocker/" // images built here are named gocker/<app>:<number>-<random>

// Images have labels of their own: a container inherits those of its image, and one that somebody starts by hand
// from an app's image must not look like an instance of the app.
const (
	labelImagePanel      = "dev.gocker.image.panel"
	labelImageApp        = "dev.gocker.image.app"
	labelImageDeployment = "dev.gocker.image.deployment"
)

// imagePattern allows [registry[:port]/]name[:tag][@sha256:…].
var imagePattern = lazyre.New(`^(?:[A-Za-z0-9](?:[A-Za-z0-9.-]{0,120}[A-Za-z0-9])?(?::\d{1,5})?/)?[a-z0-9]+(?:[._/-]+[a-z0-9]+)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@sha256:[a-f0-9]{64})?$`)

// splitImage returns the name and the tag or digest to download. No tag means "latest"; without that
// the engine would download every version there is.
func splitImage(image string) (name, tag string) {
	name, digest, ok := strings.Cut(image, "@")
	slash := strings.LastIndexByte(name, '/')
	if i := strings.LastIndexByte(name, ':'); i > slash {
		name, tag = name[:i], name[i+1:]
	}
	if ok {
		return name, digest
	}
	if tag == "" {
		tag = "latest"
	}
	return name, tag
}

// plainName returns the shortest name of an image on Docker Hub: nginx for docker.io/library/nginx.
func plainName(name string) string {
	for _, host := range []string{"docker.io/", "index.docker.io/"} {
		if len(name) > len(host) && strings.EqualFold(name[:len(host)], host) {
			name = name[len(host):]
		}
	}
	return strings.TrimPrefix(name, "library/")
}

// reservedName reports names that never come from a registry: those of our own images, which belong to one app
// each, and "sha256", which the engine would read as the ID of any image on this machine.
func reservedName(name string) bool {
	name = strings.TrimPrefix(plainName(name), "localhost/") // Podman's name for images built here
	return strings.HasPrefix(name, imagePrefix) || name == "sha256"
}

type image struct {
	ID          string `json:"Id"`
	RepoDigests []string
	RepoTags    []string
	Config      struct {
		Labels     labels
		Volumes    map[string]struct{}
		WorkingDir string
	}
}

func (e *engine) image(ctx context.Context, ref string) (image, error) {
	var i image
	err := e.call(ctx, http.MethodGet, "/images/"+ref+"/json", nil, nil, &i)
	return i, err
}

// Pull downloads an image and returns it pinned to its exact content, so a later start or rollback
// runs the same bytes even when the tag has moved.
func (d *Docker) Pull(ctx context.Context, ref string, log io.Writer) (string, error) {
	pinned, i, err := d.pull(ctx, strings.TrimSpace(ref), log)
	if err != nil {
		return "", err
	}
	i.tellAboutData(log)
	return pinned, nil
}

func (d *Docker) pull(ctx context.Context, ref string, log io.Writer) (pinned string, i image, err error) {
	if len(ref) > 300 || !imagePattern.MatchString(ref) {
		return "", i, errBadImage
	}
	name, tag := splitImage(ref)
	if reservedName(name) {
		return "", i, errImageReserved
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return "", i, err
	}
	full := name + ":" + tag
	if strings.Contains(ref, "@") {
		full = name + "@" + tag
	}
	// Which images were here before? Only new ones may be deleted by us later.
	var before []struct {
		Id       string
		RepoTags []string
	}
	if err := e.call(ctx, http.MethodGet, "/images/json", nil, nil, &before); err != nil {
		return "", i, d.engineError(err)
	}
	downloaded := true
	if err := d.pullImage(ctx, e, ref, log); err != nil {
		downloaded = false
		if _, local := e.image(ctx, full); local != nil || ctx.Err() != nil {
			return "", i, err
		}
		// Built on this machine, or the registry is unreachable: what is here still works.
		slog.Info("docker: using the local copy of an image", "err", err)
		fmt.Fprintln(log, "Download failed, using the copy that is already on this machine.")
	}
	i, err = e.image(ctx, full)
	if err != nil {
		return "", i, errPullFailed.With(err)
	}
	pinned = full
	for _, digest := range i.RepoDigests {
		repo, _, _ := strings.Cut(digest, "@")
		if imagePattern.MatchString(digest) && (plainName(repo) == plainName(name) || strings.HasSuffix(repo, "/"+name)) {
			pinned = digest
			break
		}
	}
	if downloaded && !strings.Contains(pinned, "@") {
		slog.Warn("docker: a downloaded image has no digest under its name, so a rollback may run newer content", "image", full)
	}
	isNew, theirTag := true, false
	for _, b := range before {
		isNew = isNew && b.Id != i.ID
		theirTag = theirTag || slices.ContainsFunc(b.RepoTags, func(t string) bool { return plainName(t) == plainName(full) })
	}
	d.remember(func(st *panelState) { st.addPulled(pinned, full, isNew, theirTag) })
	return pinned, i, nil
}

// addPulled remembers a download. An image or a tag that the person had before is not ours to delete.
func (st *panelState) addPulled(pinned, tag string, isNew, theirTag bool) {
	if isNew && !slices.Contains(st.Pulled, pinned) {
		st.Pulled = append(st.Pulled, pinned)
	}
	for _, tags := range st.Tags {
		theirTag = theirTag && !slices.Contains(tags, tag) // it was there because of us
	}
	if tag == pinned || theirTag || !slices.Contains(st.Pulled, pinned) || slices.Contains(st.Tags[pinned], tag) {
		return
	}
	if st.Tags == nil {
		st.Tags = map[string][]string{}
	}
	st.Tags[pinned] = append(st.Tags[pinned], tag)
}

func (st *panelState) dropPulled(ref string) {
	st.Pulled = slices.DeleteFunc(st.Pulled, func(s string) bool { return s == ref })
	delete(st.Tags, ref)
}

// pullImage downloads ref and turns the registry's answer into a sentence. log may be nil.
func (d *Docker) pullImage(ctx context.Context, e *engine, ref string, log io.Writer) error {
	if log == nil {
		log = io.Discard
	}
	name, tag := splitImage(ref)
	res, err := e.post(ctx, "/images/create", url.Values{"fromImage": {name}, "tag": {tag}}, d.withLogin(ctx, name))
	if err == nil {
		err = progress(res.Body, log)
		res.Body.Close()
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var a *apiError
	if !errors.As(err, &a) {
		if known := d.engineError(err); known != err {
			return known
		}
		return errPullFailed.With(err)
	}
	m := strings.ToLower(a.Message)
	switch {
	case tooMany(m):
		return errPullLimit.With(err)
	case strings.Contains(m, "no matching manifest") || strings.Contains(m, "no image found in manifest list"):
		return errImagePlatform.With(err)
	case strings.Contains(m, "not found") || strings.Contains(m, "manifest unknown") || strings.Contains(m, "denied") || strings.Contains(m, "unauthorized") || strings.Contains(m, "403 forbidden") || strings.Contains(m, "does not exist"):
		return errImageMissing.With(err)
	}
	return errPullFailed.With(err)
}

// tooMany reports whether a registry said that somebody downloads too much. Engines hand its answer on in several ways.
func tooMany(message string) bool {
	m := strings.ToLower(message)
	return strings.Contains(m, "toomanyrequests") || strings.Contains(m, "too many requests") || strings.Contains(m, "rate limit")
}

// limitWatch passes on what a build says and notices when it ended because of tooMany. A program inside the build may
// say the same about another place, so only the last word of the builder itself counts.
type limitWatch struct {
	io.Writer
	line []byte
	hit  bool
}

func (l *limitWatch) Write(p []byte) (int, error) {
	for rest := p; len(rest) > 0; {
		one, after, whole := bytes.Cut(rest, []byte("\n"))
		if len(l.line) < 8<<10 {
			l.line = append(l.line, one...)
		}
		if rest = after; whole {
			l.look()
		}
	}
	return l.Writer.Write(p)
}

func (l *limitWatch) look() {
	if bytes.Contains(l.line, []byte("failed to solve")) {
		l.hit = tooMany(string(l.line))
	}
	l.line = l.line[:0]
}

// limited reports whether the build ended with err because a registry allows no more downloads.
func (l *limitWatch) limited(err error) bool {
	l.look()
	var a *apiError // from the builder of the engine
	return l.hit || errors.As(err, &a) && tooMany(a.Message)
}

// RemoveArtifact deletes an image this panel built or downloaded. Images the person had before stay.
func (d *Docker) RemoveArtifact(ctx context.Context, ref string) error {
	if !imagePattern.MatchString(ref) {
		return core.ErrNotFound
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	pulled := false
	var tags []string
	d.look(func(st *panelState) {
		pulled, tags = slices.Contains(st.Pulled, ref), slices.Clone(st.Tags[ref])
	})
	i, err := e.image(ctx, ref)
	if err != nil && !hasStatus(err, http.StatusNotFound) {
		return d.engineError(err)
	}
	if err == nil {
		built := strings.HasPrefix(ref, imagePrefix) && i.Config.Labels[labelImagePanel] == panel
		if !built && !pulled {
			return nil
		}
		bg := context.WithoutCancel(ctx)
		for _, name := range append(tags, ref) {
			if name != ref {
				if t, err := e.image(bg, name); err != nil || t.ID != i.ID {
					continue // the name belongs to a newer version by now
				}
			}
			err := e.call(bg, http.MethodDelete, "/images/"+name, nil, nil, nil)
			if hasStatus(err, http.StatusConflict) {
				return errArtifactInUse.With(err)
			}
			if err != nil && !hasStatus(err, http.StatusNotFound) { // the last name takes the digest with it
				return d.engineError(err)
			}
		}
	}
	if pulled {
		d.remember(func(st *panelState) { st.dropPulled(ref) })
	}
	return nil
}

// Images implements core.Imager.
func (d *Docker) Images(ctx context.Context, id string) ([]core.Image, error) {
	e, c, err := d.owned(ctx, id)
	if err != nil {
		return nil, err
	}
	name := writtenName(c.Config.Image)
	if name != "" {
		if i, err := e.image(ctx, c.Config.Image); err == nil {
			name = withTag(name, i.RepoTags)
		}
	}
	return []core.Image{{Container: c.ID, Name: name}}, nil
}

// withTag puts the version back that we left out when we wrote down the exact content. The engine still knows it, as
// long as the tag has not moved on to a newer image.
func withTag(name string, tags []string) string {
	if short, _ := splitImage(name); short != name {
		return name
	}
	found := name
	for _, t := range tags {
		if strings.Contains(t, "@") { // newer engines list the content here too
			continue
		}
		if of, tag := splitImage(t); plainName(of) == plainName(name) && (found == name || strings.HasSuffix(found, ":latest")) {
			found = name + ":" + tag
		}
	}
	return found
}

// writtenName is the name of an image without the digest we added, and "" for our own ones and for those that have
// none any more, because their tag moved on.
func writtenName(ref string) string {
	name, _, _ := strings.Cut(ref, "@")
	if short, _ := splitImage(name); reservedName(short) || !imagePattern.MatchString(name) {
		return ""
	}
	return name
}

// Images implements core.Imager.
func (c *Compose) Images(ctx context.Context, id string) ([]core.Image, error) {
	_, _, all, err := c.find(ctx, id)
	return imagesOf(all), err
}

// imagesOf lists each image once. A container that runs says more than one that ended.
func imagesOf(all []composePart) []core.Image {
	var out []core.Image
	seen := map[string]bool{}
	for _, up := range []bool{true, false} {
		for _, x := range all {
			if x.State.Running != up || seen[x.Config.Image] {
				continue
			}
			seen[x.Config.Image] = true
			out = append(out, core.Image{Container: x.ID, Name: writtenName(x.Config.Image), Service: x.service()})
		}
	}
	return out
}

// ReadFile implements core.Imager and core.Filer.
func (c *Compose) ReadFile(ctx context.Context, id, name string) (core.File, io.ReadCloser, error) {
	return c.d.ReadFile(ctx, id, name)
}
