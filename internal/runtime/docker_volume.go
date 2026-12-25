package runtime

import (
	"archive/tar"
	"bufio"
	"bytes"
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
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	// helperImage runs the short-lived containers that reach into a volume. Pinned to exact bytes (busybox 1.37).
	helperImage  = "busybox@sha256:5b0da975d434fb4475a57a353c505122dffbe8b066b7414a3a4391e20bc41028"
	helperMount  = "volume" // the volume appears at /volume inside a helper
	restoreTime  = 30 * time.Minute
	maxSmallFile = 1 << 20
)

// volumeName uses the app's ID, which never changes and is never used twice.
func volumeName(appID, name string) string { return "gocker_" + appID + "_" + name }

func volumeLabels(panel, appID, name string) labels {
	return panelLabels(panel, labels{labelApp: appID, labelVolume: name})
}

// volumeExists reports whether a volume exists. One that is not this panel's is an error.
func (e *engine) volumeExists(ctx context.Context, panel, full string) (bool, error) {
	var v struct{ Labels labels }
	err := e.call(ctx, http.MethodGet, "/volumes/"+full, nil, nil, &v)
	switch {
	case hasStatus(err, http.StatusNotFound):
		return false, nil
	case err != nil:
		return false, err
	case !v.Labels.ours(panel):
		return false, errForeignVolume
	}
	return true, nil
}

// ensureVolume creates a volume when it is missing and reports whether it did.
func (e *engine) ensureVolume(ctx context.Context, panel, appID, name string) (created bool, err error) {
	full := volumeName(appID, name)
	exists, err := e.volumeExists(ctx, panel, full)
	if exists || err != nil {
		return false, err
	}
	err = e.call(ctx, http.MethodPost, "/volumes/create", nil, map[string]any{"Name": full, "Labels": volumeLabels(panel, appID, name)}, nil)
	return err == nil, err
}

// giveVolumes hands new, empty storage to the user the app runs as. The engine creates it for root,
// and an app that rightly does not run as root could not write to it.
func (e *engine) giveVolumes(ctx context.Context, id string, fresh []core.Volume) error {
	if len(fresh) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, e.slow)
	defer cancel()
	c, err := e.inspect(ctx, id)
	if err != nil {
		return err
	}
	uid, gid, err := e.userOf(ctx, id, c.Config.User)
	if err != nil {
		slog.Warn("docker: could not find out which user an app runs as", "user", c.Config.User, "err", err)
		return nil // most apps still work
	}
	if uid == 0 {
		return nil
	}
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, v := range fresh {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: strings.TrimPrefix(v.Path, "/") + "/", Mode: 0o755, Uid: uid, Gid: gid}); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return e.putArchive(ctx, id, "/", &b)
}

func (e *engine) putArchive(ctx context.Context, id, dir string, r io.Reader) error {
	res, err := e.do(ctx, http.MethodPut, "/containers/"+id+"/archive", url.Values{"path": {dir}}, r, "application/x-tar")
	if err != nil {
		return err
	}
	return res.Body.Close()
}

// userOf resolves "", "1000", "1000:1000", "node" or "node:node" with the container's own user list.
func (e *engine) userOf(ctx context.Context, id, user string) (uid, gid int, err error) {
	name, group, hasGroup := strings.Cut(user, ":")
	if name == "" || name == "root" || name == "0" {
		return 0, 0, nil
	}
	uid, uidErr := strconv.Atoi(name)
	gid, gidErr := strconv.Atoi(group)
	if uidErr == nil && gidErr == nil {
		return uid, gid, nil
	}
	passwd, err := e.readSmall(ctx, id, "/etc/passwd")
	if err != nil && uidErr != nil {
		return 0, 0, err
	}
	for line := range strings.Lines(passwd) {
		f := strings.Split(strings.TrimSpace(line), ":")
		if len(f) < 4 || (f[0] != name && f[2] != name) {
			continue
		}
		if uidErr != nil {
			if uid, uidErr = strconv.Atoi(f[2]); uidErr != nil {
				continue
			}
		}
		if gidErr != nil {
			gid, _ = strconv.Atoi(f[3])
		}
		break
	}
	if uidErr != nil {
		return 0, 0, fmt.Errorf("no user %q in the image", name)
	}
	if hasGroup && gidErr != nil {
		groups, err := e.readSmall(ctx, id, "/etc/group")
		if err != nil {
			return uid, gid, nil
		}
		for line := range strings.Lines(groups) {
			if f := strings.Split(strings.TrimSpace(line), ":"); len(f) >= 3 && f[0] == group {
				gid, _ = strconv.Atoi(f[2])
			}
		}
	}
	return uid, gid, nil
}

// readSmall returns the start of one file of a container.
func (e *engine) readSmall(ctx context.Context, id, name string) (string, error) {
	res, err := e.do(ctx, http.MethodGet, "/containers/"+id+"/archive", url.Values{"path": {name}}, nil, "")
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	tr := tar.NewReader(res.Body)
	if _, err := tr.Next(); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(tr, maxSmallFile))
	return string(raw), err
}

// helper creates (but does not start) a container that sees one volume and nothing else: no network, few rights.
func (d *Docker) helper(ctx context.Context, e *engine, panel, volume string, readOnly bool, cmd ...string) (string, error) {
	r := createRequest{
		Image: helperImage, Cmd: cmd,
		Labels: panelLabels(panel, labels{labelHelper: "volume"}),
		HostConfig: hostConfig{
			NetworkMode: "none", PidsLimit: 64, SecurityOpt: []string{"no-new-privileges"},
			CapDrop: []string{"ALL"}, CapAdd: []string{"CHOWN", "DAC_OVERRIDE", "FOWNER"}, // files may belong to anybody
			Mounts: []mount{{Type: "volume", Source: volume, Target: "/" + helperMount, ReadOnly: readOnly}},
		},
	}
	name := "gocker-helper-" + core.NewSecret(8)
	id, err := e.create(ctx, name, r)
	if hasStatus(err, http.StatusNotFound) {
		if err := d.pullImage(ctx, e, helperImage, nil); err != nil {
			return "", err
		}
		id, err = e.create(ctx, name, r)
	}
	if err == nil {
		d.mu.Lock()
		d.helpers[id] = true
		d.mu.Unlock()
	}
	return id, err
}

func (d *Docker) dropHelper(ctx context.Context, e *engine, id string) {
	d.mu.Lock()
	delete(d.helpers, id)
	d.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTimeout)
	defer cancel()
	if err := e.remove(ctx, id); err != nil {
		slog.Warn("docker: could not remove a helper container", "err", err)
	}
}

func (d *Docker) volume(ctx context.Context, appID, name string) (e *engine, panel, full string, err error) {
	if !idPattern.MatchString(appID) || !volumePattern.MatchString(name) {
		return nil, "", "", core.ErrNotFound
	}
	e, panel, err = d.connect(ctx)
	return e, panel, volumeName(appID, name), err
}

// ReadVolume streams a volume as a tar archive whose names start at the volume itself.
func (d *Docker) ReadVolume(ctx context.Context, appID, name string) (io.ReadCloser, error) {
	e, panel, full, err := d.volume(ctx, appID, name)
	if err != nil {
		return nil, err
	}
	exists, err := e.volumeExists(ctx, panel, full)
	if err != nil {
		return nil, d.engineError(err)
	}
	if !exists {
		return nil, core.ErrNotFound
	}
	return d.readFrom(ctx, e, panel, full)
}

func (d *Docker) readFrom(ctx context.Context, e *engine, panel, full string) (io.ReadCloser, error) {
	id, err := d.helper(ctx, e, panel, full, true, "true")
	if err != nil {
		return nil, d.engineError(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	res, err := e.do(ctx, http.MethodGet, "/containers/"+id+"/archive", url.Values{"path": {"/" + helperMount}}, nil, "")
	if err != nil {
		cancel()
		d.dropHelper(ctx, e, id)
		return nil, d.engineError(err)
	}
	return newTarPipe(cancel, func(w *tar.Writer) error {
		defer d.dropHelper(ctx, e, id)
		defer res.Body.Close()
		return copyTar(w, res.Body, inVolume)
	}), nil
}

// inVolume turns the name of an entry in the archive of a helper into the one inside the volume. Docker writes
// "volume/file"; Podman, as long as the container does not run, "/file".
func inVolume(n string) (string, error) { return inMount(helperMount, n) }

func inMount(mount, n string) (string, error) {
	if rest, ok := strings.CutPrefix(n, "/"); ok {
		return entryName(rest)
	}
	n, err := entryName(n)
	if err != nil || n == mount {
		return ".", err
	}
	return strings.TrimPrefix(n, mount+"/"), nil
}

// tarPipe is an archive that is produced while it is read. Close ends the producer and waits for it.
type tarPipe struct {
	*io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
}

func newTarPipe(cancel context.CancelFunc, produce func(*tar.Writer) error) *tarPipe {
	pr, pw := io.Pipe()
	p := &tarPipe{pr, cancel, make(chan struct{})}
	go func() {
		defer close(p.done)
		tw := tar.NewWriter(pw)
		err := produce(tw)
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	return p
}

func (p *tarPipe) Close() error {
	p.cancel()
	err := p.PipeReader.Close()
	<-p.done
	return err
}

var errLeaveOut = errors.New("this entry is left out")

// copyTar copies an archive and renames its entries on the way. rename can answer errLeaveOut.
func copyTar(w *tar.Writer, from io.Reader, rename func(string) (string, error)) error {
	in := &wholeTar{r: from}
	r := tar.NewReader(in)
	for {
		h, err := r.Next()
		if err == io.EOF {
			return in.check()
		}
		if err != nil {
			return err
		}
		if isSparse(h) {
			return fmt.Errorf("sparse file %q is not supported", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink:
		default:
			continue // devices and pipes hold no data
		}
		if h.Name, err = rename(h.Name); err == errLeaveOut {
			continue
		} else if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeLink {
			if h.Linkname, err = rename(h.Linkname); err != nil {
				return err
			}
		}
		if h.Typeflag == tar.TypeDir {
			h.Name += "/"
		}
		h.Format = tar.FormatPAX // holds long names and extended attributes
		if err := w.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(w, r); err != nil {
			return err
		}
	}
}

// restoreScript swaps the content of a volume. The new files wait in a folder beside the old ones; only when the
// marker shows that all of them arrived are the old ones deleted. So a broken backup never costs the data.
const restoreScript = `set -e
cd /` + helperMount + `
new=$1
if [ ! -e "$new.ok" ]; then rm -rf "$new"; sleep 1; rm -rf "$new"; exit 3; fi
rm -f "$new.ok"
find . -mindepth 1 -maxdepth 1 ! -name "$new" -exec rm -rf {} +
chown "$(stat -c %u:%g "$new")" .
chmod "$(stat -c %a "$new")" .
find "$new" -mindepth 1 -maxdepth 1 -exec mv {} . \;
rmdir "$new"
`

// WriteVolume replaces the content of a volume with a tar archive. The app should be stopped.
func (d *Docker) WriteVolume(ctx context.Context, appID, name string, r io.Reader) error {
	e, panel, full, err := d.volume(ctx, appID, name)
	if err != nil {
		return err
	}
	source := bufio.NewReader(r)
	if _, err := source.Peek(1); err != nil { // an empty file is not an empty archive
		return errBadArchive.With(err)
	}
	if _, err := e.ensureVolume(ctx, panel, appID, name); err != nil {
		return d.engineError(err)
	}
	return d.writeTo(ctx, e, panel, full, source)
}

func (d *Docker) writeTo(ctx context.Context, e *engine, panel, full string, source io.Reader) error {
	stage := ".gocker-restore-" + core.NewSecret(8)
	id, err := d.helper(ctx, e, panel, full, false, "sh", "-c", restoreScript, "sh", stage)
	if err != nil {
		return d.engineError(err)
	}
	defer d.dropHelper(ctx, e, id)

	var readErr error
	in := newTarPipe(func() {}, func(w *tar.Writer) error {
		readErr = stageTar(w, source, stage)
		if readErr != nil && ctx.Err() == nil {
			// The archive just ends here, without the marker. Breaking the connection instead would let the engine
			// go on writing for a moment, after the script below has cleaned up.
			return io.EOF
		}
		return readErr
	})
	// The plain reader keeps the HTTP client from closing the pipe itself, which could wait for a slow source.
	sendErr := e.putArchive(ctx, id, "/"+helperMount, struct{ io.Reader }{in})
	in.Close()
	if errors.Is(readErr, io.ErrClosedPipe) { // the engine stopped listening; its own error says why
		readErr = nil
	}

	// Also after a failure: then the script only removes what arrived.
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), restoreTime)
	defer cancel()
	code, runErr := e.runHelper(bg, id)
	switch {
	case readErr != nil && ctx.Err() == nil:
		return errBadArchive.With(readErr)
	case sendErr != nil:
		if known := d.engineError(sendErr); known != sendErr {
			return known
		}
		return errVolumeFailed.With(sendErr)
	case runErr != nil:
		return errVolumeFailed.With(runErr)
	case code != 0:
		return errVolumeFailed.With(fmt.Errorf("the restore script ended with %d", code))
	}
	return nil
}

// stageTar puts every entry under stage and ends with the marker file.
func stageTar(w *tar.Writer, r io.Reader, stage string) error {
	if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: stage + "/", Mode: 0o755}); err != nil {
		return err
	}
	err := copyTar(w, r, func(n string) (string, error) {
		n, err := entryName(n)
		return path.Join(stage, n), err
	})
	if err != nil {
		return err
	}
	return w.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: stage + ".ok", Mode: 0o600})
}

func (e *engine) runHelper(ctx context.Context, id string) (int, error) {
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		return 0, err
	}
	var out struct{ StatusCode int }
	err := e.callWithin(ctx, restoreTime, http.MethodPost, "/containers/"+id+"/wait", nil, nil, &out)
	return out.StatusCode, err
}

// RemoveVolume deletes a volume and everything in it.
func (d *Docker) RemoveVolume(ctx context.Context, appID, name string) error {
	e, panel, full, err := d.volume(ctx, appID, name)
	if err != nil {
		return err
	}
	exists, err := e.volumeExists(ctx, panel, full)
	if err != nil {
		return d.engineError(err)
	}
	if !exists {
		return nil
	}
	err = e.call(context.WithoutCancel(ctx), http.MethodDelete, "/volumes/"+full, nil, nil, nil)
	if hasStatus(err, http.StatusConflict) {
		return errVolumeInUse.With(err)
	}
	if hasStatus(err, http.StatusNotFound) {
		return nil
	}
	return d.engineError(err)
}

func (d *Docker) helping(id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.helpers[id]
}
