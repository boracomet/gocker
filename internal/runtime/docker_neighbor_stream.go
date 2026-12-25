package runtime

import (
	"archive/tar"
	"context"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// What a neighbour has stored can also go to another machine. Then it leaves as a stream, and nothing is written over there.

// ExecNeighbor runs a command inside a running neighbour. Hand secrets over on stdin or leave them where they are:
// other users of the machine can read the arguments of a command.
func (d *Docker) ExecNeighbor(ctx context.Context, id string, s core.ExecSpec) (int, error) {
	e, n, err := d.neighbor(ctx, id)
	if err != nil {
		return 0, err
	}
	if !n.State.Running || n.State.Restarting {
		return 0, core.Conflict("not_running", core.Tf("“%s” is not running. Start it and try again.", "“%s” çalışmıyor. Başlatıp yeniden deneyin.", n.name()))
	}
	return d.exec(ctx, e, n.ID, s)
}

// ReadNeighborData streams storage of neighbours as one archive for one storage of ours. A part that goes into a folder of
// another one takes the place of what the other has there, as it did for the app.
func (d *Docker) ReadNeighborData(ctx context.Context, parts []core.NeighborPart) (io.ReadCloser, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	names, missing := make([]func(string) (string, error), len(parts)), map[string]bool{}
	for n, p := range parts {
		into, err := entryName(p.Into)
		if err != nil {
			return nil, errNeighborData(p.From).With(err)
		}
		for dir := into; dir != "."; { // the folders above it, which no part may bring
			dir = path.Dir(dir)
			missing[dir] = true
		}
		names[n] = partNames(into, parts)
	}
	ctx, cancel := context.WithCancel(ctx)
	return newTarPipe(cancel, func(w *tar.Writer) error {
		for n, p := range parts {
			if err := d.readPart(ctx, e, panel, p.From, w, func(name string) (string, error) {
				name, err := names[n](name)
				if err == nil {
					delete(missing, name)
				}
				return name, err
			}); err != nil {
				return err
			}
		}
		for _, dir := range slices.Sorted(maps.Keys(missing)) {
			if err := w.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o755}); err != nil {
				return err
			}
		}
		return nil
	}), nil
}

// partNames puts the entries of a helper into the folder of their part.
func partNames(into string, parts []core.NeighborPart) func(string) (string, error) {
	var inner []string
	for _, p := range parts {
		if other := path.Clean(p.Into); p.Into != "" && other != into && (into == "." || strings.HasPrefix(other, into+"/")) {
			inner = append(inner, other)
		}
	}
	return func(n string) (string, error) {
		n, err := inMount(strings.TrimPrefix(oldSide, "/"), n)
		if err != nil {
			return "", err
		}
		n = path.Join(into, n)
		if slices.ContainsFunc(inner, func(o string) bool { return n == o || strings.HasPrefix(n, o+"/") }) {
			return "", errLeaveOut
		}
		return n, nil
	}
}

func (d *Docker) readPart(ctx context.Context, e *engine, panel string, m core.NeighborMount, w *tar.Writer, rename func(string) (string, error)) error {
	id, err := d.neighborHelper(ctx, e, panel, "gocker-helper-"+core.NewSecret(8), m, nil, "true")
	if err != nil {
		return d.engineError(err)
	}
	defer d.dropHelper(ctx, e, id)
	res, err := e.do(ctx, http.MethodGet, "/containers/"+id+"/archive", url.Values{"path": {oldSide}}, nil, "")
	if err != nil {
		return d.engineError(err)
	}
	defer res.Body.Close()
	return copyTar(w, res.Body, rename)
}
