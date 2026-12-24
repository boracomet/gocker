package runtime

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"unicode"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// labelImageAdopted marks an image that was made from a neighbour. It starts the way the neighbour did, by itself.
const labelImageAdopted = "dev.gocker.image.adopted"

var (
	errAdopt = core.Conflict("adopt_failed", core.T(
		"The version that runs now could not be taken over. Check that this machine has enough free disk space and try again.",
		"Şu anda çalışan sürüm devralınamadı. Bu makinede yeterli boş disk alanı olduğunu kontrol edip yeniden deneyin."))
	errNeighborSize = core.Conflict("size_unknown", core.T(
		"It could not be found out how much space the stored data takes.", "Kayıtlı verilerin ne kadar yer kapladığı öğrenilemedi."))
)

func errNeighborData(m core.NeighborMount) *core.Error {
	return core.Conflict("data_missing", core.Tf("The data at %s was not found on this machine.", "%s konumundaki veriler bu makinede bulunamadı.", cmp.Or(m.Source, m.Name)))
}

// Adopt returns an image with which our versions of an app run what a neighbour runs now. One from a registry keeps its
// name there, pinned to its exact content. One that was built here, which app.HasCode tells, gets a name of ours, and so
// does one that was started in another way than its image says and whose app has no command that tells how.
func (d *Docker) Adopt(ctx context.Context, app core.App, neighborID, deploymentID string) (artifact string, err error) {
	return d.adopt(ctx, app, neighborID, deploymentID, app.Slug, func(n neighbor, i theirImage) bool {
		return !app.HasCode() && (app.RunCmd != "" || n.startsLike(i))
	})
}

// adopt does it for an app or for one service of it. ready tells that the downloaded image is all it takes. The digest alone does
// not say so: with its newer image store the engine gives one to every image, also when no registry has it.
func (d *Docker) adopt(ctx context.Context, app core.App, neighborID, deploymentID, name string, ready func(neighbor, theirImage) bool) (string, error) {
	if !idPattern.MatchString(app.ID) || !idPattern.MatchString(deploymentID) || !slugPattern.MatchString(app.Slug) {
		return "", errAdopt.With(errInvalidSpec)
	}
	e, n, err := d.neighbor(ctx, neighborID)
	if err != nil {
		return "", err
	}
	_, panel, err := d.connect(ctx)
	if err != nil {
		return "", err
	}
	var img theirImage
	if err := e.call(ctx, http.MethodGet, "/images/"+n.Image+"/json", nil, nil, &img); err != nil {
		return "", d.orElse(err, errAdopt)
	}
	if ready(n, img) {
		if pinned := pinnedName(img.RepoDigests, n.Config.Image); pinned != "" {
			return pinned, nil
		}
	}
	marks := labels{labelImagePanel: panel, labelImageApp: app.ID, labelImageDeployment: deploymentID, labelImageAdopted: "true"}
	artifact := imagePrefix + name + ":adopted-" + core.NewSecret(10)
	if err := d.commit(ctx, e, panel, n, img, marks, artifact); err != nil {
		return "", d.orElse(err, errAdopt)
	}
	return artifact, nil
}

// pinnedName picks the name under which a registry has an image, preferably the one that was asked for.
func pinnedName(digests []string, asked string) string {
	want, _ := splitImage(asked)
	best := ""
	for _, digest := range digests {
		name, _, _ := strings.Cut(digest, "@")
		if !imagePattern.MatchString(digest) || reservedName(name) {
			continue
		}
		if plainName(name) == plainName(want) {
			return digest
		}
		best = cmp.Or(best, digest)
	}
	return best
}

// adoptName starts the names of the containers that commit makes. They cannot have our labels: the image would
// inherit them, and every app that runs it would look like a helper that was left behind.
func adoptName(panel string) string { return "gocker-adopt-" + panel + "-" }

// commit makes an image that starts exactly like n. It uses a fresh container of the same image, so nothing that n has
// written since gets into it, and neither do its variables, which can be secrets.
func (d *Docker) commit(ctx context.Context, e *engine, panel string, n neighbor, img theirImage, marks labels, artifact string) error {
	r := createRequest{Image: n.Image, Entrypoint: n.Config.Entrypoint, Cmd: n.Config.Cmd, User: n.Config.User, WorkingDir: n.Config.WorkingDir,
		HostConfig: hostConfig{NetworkMode: "none"}}
	if len(r.Entrypoint) == 0 && len(img.Config.Entrypoint) > 0 {
		r.Entrypoint = []string{""} // takes away the one of the image
	}
	id, err := e.create(ctx, adoptName(panel)+core.NewSecret(8), r)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.helpers[id] = true
	d.mu.Unlock()
	bg := context.WithoutCancel(ctx)
	defer func() {
		d.mu.Lock()
		delete(d.helpers, id)
		d.mu.Unlock()
		bg, cancel := context.WithTimeout(bg, stopTimeout)
		defer cancel()
		if err := e.removeWhole(bg, id); err != nil { // with the empty storage that the image asked for
			slog.Warn("docker: could not remove a container that an image was made from", "err", err)
		}
	}()
	for k := range img.Config.Labels {
		if strings.HasPrefix(k, "com.docker.compose.") {
			marks[k] = "" // or "docker compose down" in the old project would take our containers with it
		}
	}
	setup := struct {
		User, WorkingDir string   `json:",omitempty"`
		Entrypoint, Cmd  []string `json:",omitempty"`
		Labels           labels
	}{n.Config.User, n.Config.WorkingDir, n.Config.Entrypoint, n.Config.Cmd, marks}
	repo, tag := splitImage(artifact)
	err = e.call(ctx, http.MethodPost, "/commit", url.Values{"container": {id}, "repo": {repo}, "tag": {tag}, "pause": {"0"}}, setup, nil)
	var made image
	if err == nil {
		made, err = e.image(ctx, artifact)
	}
	if err == nil && made.Config.Labels[labelImageApp] != marks[labelImageApp] { // it would not start later on
		err = errors.New("the engine left out the labels of the image")
	}
	if err != nil {
		_ = e.call(bg, http.MethodDelete, "/images/"+artifact, nil, nil, nil)
	}
	return err
}

// adopted reports whether an image comes from a neighbour and brings its command along.
func (i image) adopted(panel string) bool {
	return i.Config.Labels[labelImageAdopted] != "" && i.Config.Labels[labelImagePanel] == panel
}

const oldSide = "/from" // where the storage of a neighbour appears in a helper, always read only

// neighborHelper creates, but does not start, a container that sees the storage of a neighbour and has no network.
func (d *Docker) neighborHelper(ctx context.Context, e *engine, panel, name string, m core.NeighborMount, more []mount, cmd ...string) (string, error) {
	old := mount{Type: m.Kind, Source: m.Source, Target: oldSide, ReadOnly: true}
	switch {
	case m.Kind == core.MountVolume && neighborRef.MatchString(m.Name):
		old.Source = m.Name
		// The engine would make a volume that is not there, and nobody would notice that the data is missing.
		if err := e.call(ctx, http.MethodGet, "/volumes/"+m.Name, nil, nil, nil); hasStatus(err, http.StatusNotFound) {
			return "", errNeighborData(m).With(err)
		} else if err != nil {
			return "", err
		}
	case m.Kind == core.MountBind && path.IsAbs(m.Source):
	default:
		return "", errNeighborData(m)
	}
	r := createRequest{
		Image: helperImage, Cmd: cmd, Labels: panelLabels(panel, labels{labelHelper: "neighbor"}),
		HostConfig: hostConfig{
			NetworkMode: "none", PidsLimit: 64, SecurityOpt: []string{"no-new-privileges", "label=disable"}, // SELinux hides what belongs to others
			CapDrop: []string{"ALL"}, CapAdd: []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID"}, // the last one keeps setgid folders as they are
			LogConfig: &logConfig{Type: "json-file", Config: map[string]string{"max-size": "10m"}}, // we read it
			Mounts:    append([]mount{old}, more...),
		},
	}
	id, err := e.create(ctx, name, r)
	if hasStatus(err, http.StatusNotFound) {
		if err := d.pullImage(ctx, e, helperImage, nil); err != nil {
			return "", err
		}
		id, err = e.create(ctx, name, r)
	}
	if hasStatus(err, http.StatusBadRequest) && strings.Contains(err.Error(), "source path does not exist") {
		return "", errNeighborData(m).With(err)
	}
	if err == nil {
		d.mu.Lock()
		d.helpers[id] = true
		d.mu.Unlock()
	}
	return id, err
}

// runNeighborHelper returns the end of what a helper printed and how it ended.
func (d *Docker) runNeighborHelper(ctx context.Context, e *engine, id string) (said string, code int, err error) {
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		return "", 0, err
	}
	var end lastBytes
	out, err := d.openLogs(ctx, e, container{ID: id}, false, false, url.Values{"follow": {"1"}, "tail": {"all"}})
	if err == nil {
		_, err = io.Copy(&end, out) // until it ends
		out.Close()
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("docker: the output of a helper container was not read to its end", "err", err)
	}
	var res struct{ StatusCode int }
	err = e.callWithin(ctx, longest, http.MethodPost, "/containers/"+id+"/wait", nil, nil, &res)
	return string(end.buf), res.StatusCode, err
}

// SizeOfNeighbor tells how many bytes a neighbour's storage takes on the disk.
func (d *Docker) SizeOfNeighbor(ctx context.Context, m core.NeighborMount) (int64, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return 0, err
	}
	id, err := d.neighborHelper(ctx, e, panel, "gocker-helper-"+core.NewSecret(8), m, nil, "du", "-sk", oldSide)
	if err != nil {
		return 0, d.orKnown(err, errNeighborSize)
	}
	defer d.dropHelper(ctx, e, id)
	said, code, err := d.runNeighborHelper(ctx, e, id)
	if err != nil {
		return 0, d.orKnown(err, errNeighborSize)
	}
	// It also ends with an error when a running app deletes a file while it counts. The sum is there all the same.
	for line := range strings.Lines(said) {
		if count, ok := strings.CutSuffix(strings.TrimSpace(line), "\t"+oldSide); ok {
			if kb, err := strconv.ParseInt(count, 10, 64); err == nil {
				return kb << 10, nil
			}
		}
	}
	return 0, errNeighborSize.With(fmt.Errorf("du ended with %d: %s", code, tail(said, 500)))
}

// orKnown keeps an error that already is a sentence for people.
func (d *Docker) orKnown(err error, what *core.Error) error {
	var known *core.Error
	if errors.As(err, &known) {
		return err
	}
	return d.orElse(err, what)
}

// copyScript replaces a folder in our volume, or the volume itself, with what lies at oldSide. $1 is the folder, or the
// name of the file when the old side is a single file. A link inside of our volume must not lead us out of it.
const copyScript = `set -e
cd /` + helperMount + `
inside() { case "$(pwd -P)/" in /` + helperMount + `/*) ;; *) echo "a link leads out of the storage"; exit 5;; esac; }
if [ -d ` + oldSide + ` ]; then
  if [ -n "$1" ]; then
    if [ -L "./$1" ] || [ ! -d "./$1" ]; then rm -rf "./$1"; fi
    mkdir -p "./$1"; cd "./$1"; inside
  fi
  find . -mindepth 1 -maxdepth 1 -exec rm -rf {} +
  cp -a ` + oldSide + `/. .
  chown "$(stat -c %u:%g ` + oldSide + `)" .
  chmod "$(stat -c %a ` + oldSide + `)" .
  touch -r ` + oldSide + ` .
else
  [ -n "$1" ] || { echo "a file needs a name"; exit 4; }
  mkdir -p "$(dirname "./$1")"; cd "$(dirname "./$1")"; inside
  name="./$(basename "./$1")"
  rm -rf "$name"
  cp -a ` + oldSide + ` "$name"
fi
`

// CopyFromNeighbor replaces what our storage holds with a copy of a neighbour's, which has to be stopped. into is a
// folder in our storage, "" for all of it; storage that goes into a folder of other storage has to come after it. One
// copy at a time goes to the same storage.
func (d *Docker) CopyFromNeighbor(ctx context.Context, m core.NeighborMount, appID, volume, into string) error {
	into, err := entryName(into)
	if err != nil || strings.ContainsFunc(into, unicode.IsControl) {
		return errVolumeFailed.With(fmt.Errorf("%q is no folder in a volume", into))
	}
	if into == "." {
		into = ""
	}
	e, panel, full, err := d.volume(ctx, appID, volume)
	if err != nil {
		return err
	}
	if _, err := e.ensureVolume(ctx, panel, appID, volume); err != nil {
		return d.engineError(err)
	}
	var ours struct{ Mountpoint string }
	if err := e.call(ctx, http.MethodGet, "/volumes/"+full, nil, nil, &ours); err != nil {
		return d.engineError(err)
	}
	if touches(m.Source, ours.Mountpoint) || m.Kind == core.MountVolume && m.Name == full {
		return core.Conflict("data_overlaps", core.Tf(
			"The data at %s cannot be copied, because the new place for it lies in the same folder.",
			"%s konumundaki veriler kopyalanamaz, çünkü yeni yeri de aynı klasörün içinde.", cmp.Or(m.Source, m.Name)))
	}
	// The name is always the same: a copy that was left running when the panel ended must not go on writing next to
	// this one, or into an app that has started.
	name := "gocker-helper-copy-" + full
	if err := e.remove(ctx, name); err != nil {
		return d.engineError(err)
	}
	mine := mount{Type: "volume", Source: full, Target: "/" + helperMount}
	id, err := d.neighborHelper(ctx, e, panel, name, m, []mount{mine}, "sh", "-c", copyScript, "sh", into)
	if err != nil {
		return d.orKnown(err, errVolumeFailed)
	}
	defer d.dropHelper(ctx, e, id)
	said, code, err := d.runNeighborHelper(ctx, e, id)
	if err == nil && code != 0 {
		err = fmt.Errorf("copying ended with %d: %s", code, tail(said, 500))
	}
	if err != nil && ctx.Err() == nil {
		return d.orKnown(err, errVolumeFailed)
	}
	return err
}

// touches tells whether one of two folders lies in the other.
func touches(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	_, in := compose.Within(a, b)
	_, around := compose.Within(b, a)
	return in || around
}
