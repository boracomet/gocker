package movein

import (
	"bytes"
	"context"
	"errors"
	"path"
	"slices"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

const maxFile = 256 << 10 // of a file that the panel keeps as a setting

// Settle looks into the containers for what neither the old panel nor the engine tells: which mounts are single files,
// and what the compose file of a repository says. Call it right after OnServer.
func Settle(ctx context.Context, e Engine, all []Holding) error {
	for n := range all {
		h := &all[n]
		switch {
		case !h.Blocked.IsZero():
		case h.Kind != KindCompose:
			if err := h.lookAtFiles(ctx, e); err != nil {
				return err
			}
		case h.Compose.Text == "" && h.Source == core.SourceGit:
			h.lookForText(ctx, e)
		}
		if err := ctx.Err(); err != nil {
			return context.Cause(ctx)
		}
	}
	return nil
}

// lookAtFiles turns storage that is a single file into a file of the app. It gives up when that cannot be told: taken
// for a folder, a settings file would become empty storage.
func (h *Holding) lookAtFiles(ctx context.Context, e Engine) error {
	var unclear error
	h.Copies = slices.DeleteFunc(slices.Clone(h.Copies), func(c Copy) bool {
		if c.From.Kind != core.MountBind || c.Into != "" {
			return false
		}
		raw, err := e.ReadNeighborFile(ctx, h.Main, c.From.Path)
		var known *core.Error
		large := errors.As(err, &known) && known.Code == "file_too_large"
		switch {
		case err == nil || large:
		case known != nil && known.Status < 500:
			return false // a folder
		case known != nil:
			unclear = err
			return false
		default:
			unclear = core.Unavailable("file_unclear", core.Tf("Docker could not read %s of the app “%s”. Try again in a moment.",
				"Docker, “%[2]s” uygulamasının %[1]s dosyasını okuyamadı. Biraz sonra yeniden deneyin.", c.From.Path, h.Name)).With(err)
			return false
		}
		h.Volumes = slices.DeleteFunc(h.Volumes, func(v core.Volume) bool { return v.Path == c.From.Path })
		note := noteFolder(c.From.Path, c.From.Source)
		h.forget(note)
		if large || len(raw) > maxFile || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
			h.note(core.Tf("The file %s is too large or no text, so it stays behind.", "%s dosyası çok büyük ya da metin değil, bu yüzden geride kalır.", c.From.Path))
			return true
		}
		h.Files = append(h.Files, core.ConfigFile{Path: c.From.Path, Content: string(raw), Secret: true})
		return true
	})
	if unclear != nil {
		return unclear
	}
	// The panel here does not keep files inside of storage: they go into the storage itself.
	h.Files = slices.DeleteFunc(h.Files, func(f core.ConfigFile) bool {
		v, into, ok := h.inside(path.Clean(f.Path))
		if !ok {
			return false
		}
		for _, o := range h.Old {
			at := slices.IndexFunc(o.Mounts, func(m core.NeighborMount) bool { return path.Clean(m.Path) == path.Clean(f.Path) })
			if o.ID == h.Main && at >= 0 {
				if !slices.ContainsFunc(h.Copies, func(c Copy) bool { return c.Volume == v && c.Into == into }) {
					h.Copies = append(h.Copies, Copy{o.Mounts[at], v, into})
				}
				return true
			}
		}
		return false
	})
	return nil
}

// lookForText reads a compose file where the old panel has it on this machine.
func (h *Holding) lookForText(ctx context.Context, e Engine) {
	if h.told.root == "" {
		return
	}
	names := compose.Names
	if h.told.Compose.File != "" {
		names = []string{path.Base(h.told.Compose.File)}
	}
	for _, name := range names {
		file := path.Join(h.told.root, name)
		for _, n := range h.near {
			for _, m := range n.Mounts {
				rel, ok := compose.Within(m.Source, file)
				if m.Kind != core.MountBind || !ok {
					continue
				}
				raw, err := e.ReadNeighborFile(ctx, n.ID, path.Join(m.Path, rel))
				if err != nil || len(raw) == 0 || len(raw) > compose.MaxText || !utf8.Valid(raw) {
					continue
				}
				told := h.told
				told.Compose.Text = string(raw)
				*h = hold(told, h.near, h.apps)
				return
			}
		}
	}
}
