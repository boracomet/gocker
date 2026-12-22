package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// An image can declare folders in which it keeps data (VOLUME in its Dockerfile), as every database does. The
// engine would give each container a new, empty, nameless volume there, and the data would be gone with the next
// deployment. So a folder for which the app has no storage gets a volume with a name that every version shares.

// autoPrefix starts the names of these volumes. Names that people choose have no capital letters.
const autoPrefix = "Image_"

func autoVolume(folder string) string {
	sum := sha256.Sum256([]byte(folder))
	return autoPrefix + hex.EncodeToString(sum[:6])
}

// dataFolders lists the declared folders that none of the app's volumes covers.
func (i image) dataFolders(volumes []core.Volume) []string {
	var out []string
	for p := range i.Config.Volumes {
		p = path.Clean(p)
		if validMount(p) && !slices.Contains(out, p) && !slices.ContainsFunc(volumes, func(v core.Volume) bool { return v.Path == p }) {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

func (i image) tellAboutData(log io.Writer) {
	for _, p := range i.dataFolders(nil) {
		fmt.Fprintf(log, "This image keeps data in %s. Gocker keeps that folder for the next version. To have it in backups, give the app storage at exactly this path.\n", p)
	}
}

// KeepsData reports whether an artifact keeps data outside the app's volumes. Two versions of such an app must
// not run at the same time.
func (d *Docker) KeepsData(ctx context.Context, artifact string, volumes []core.Volume) (bool, error) {
	if !imagePattern.MatchString(artifact) {
		return false, errArtifactMissing
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return false, err
	}
	i, err := e.image(ctx, artifact)
	if hasStatus(err, http.StatusNotFound) {
		return false, errArtifactMissing.With(err)
	}
	return len(i.dataFolders(volumes)) > 0, d.engineError(err)
}

// RemoveData deletes what an app kept outside its volumes. Call it when the app is deleted together with its data.
func (d *Docker) RemoveData(ctx context.Context, appID string) error {
	if !idPattern.MatchString(appID) {
		return core.ErrNotFound
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	var found struct{ Volumes []struct{ Labels labels } }
	if err := e.call(ctx, http.MethodGet, "/volumes", withLabels(panelLabels(panel, labels{labelApp: appID})), nil, &found); err != nil {
		return d.engineError(err)
	}
	var failed []error
	for _, v := range found.Volumes {
		if name := v.Labels[labelVolume]; v.Labels.ours(panel) && v.Labels[labelApp] == appID && strings.HasPrefix(name, autoPrefix) {
			failed = append(failed, d.RemoveVolume(ctx, appID, name))
		}
	}
	return errors.Join(failed...)
}

func withLabels(l labels) url.Values {
	list := make([]string, 0, len(l))
	for k, v := range l {
		list = append(list, k+"="+v)
	}
	slices.Sort(list)
	raw, _ := json.Marshal(map[string][]string{"label": list}) // strings always work
	return url.Values{"filters": {string(raw)}}
}

// takeOver fills storage that was just added to an app with what the app kept at the same path until now.
func (d *Docker) takeOver(ctx context.Context, e *engine, panel, appID string, v core.Volume) (filled bool, err error) {
	old := autoVolume(v.Path)
	if exists, err := e.volumeExists(ctx, panel, volumeName(appID, old)); err != nil || !exists {
		return false, err
	}
	r, err := d.ReadVolume(ctx, appID, old)
	if err != nil {
		return false, err
	}
	defer r.Close()
	return true, d.WriteVolume(ctx, appID, v.Name, r)
}

// stopWriters stops the app's other containers that use the same automatic volumes: two databases on the same
// files destroy them. It returns those it stopped.
func (d *Docker) stopWriters(ctx context.Context, e *engine, panel, appID, self string, folders []string) (stopped []string, err error) {
	if len(folders) == 0 {
		return nil, nil
	}
	mine := map[string]bool{}
	for _, f := range folders {
		mine[volumeName(appID, autoVolume(f))] = true
	}
	var found []struct {
		Id     string
		Labels labels
		Mounts []struct{ Name string }
	}
	if err := e.call(ctx, http.MethodGet, "/containers/json", withLabels(panelLabels(panel, labels{labelApp: appID})), nil, &found); err != nil {
		return nil, err
	}
	for _, c := range found { // only running ones are listed
		uses := slices.ContainsFunc(c.Mounts, func(m struct{ Name string }) bool { return mine[m.Name] })
		if !uses || c.Id == self || !c.Labels.ours(panel) || c.Labels[labelApp] != appID || !containerID.MatchString(c.Id) {
			continue
		}
		slog.Info("docker: stopping the running version first, because both would write to the same data", "app", appID)
		q := url.Values{"t": {strconv.Itoa(int(stopTimeout.Seconds()))}}
		if err := e.callWithin(ctx, 2*stopTimeout, http.MethodPost, "/containers/"+c.Id+"/stop", q, nil, nil); err != nil {
			return stopped, err
		}
		stopped = append(stopped, c.Id)
	}
	return stopped, nil
}
