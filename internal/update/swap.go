// Package update replaces Gocker by a newer version of itself. The new program is downloaded from the releases on
// GitHub, checked and tried before anything changes; then it takes the place of the running one, which goes on as the
// new version under the same process number. Should the new version not come up, the old one returns with its data.
package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/boracomet/gocker/internal/backup"
	"github.com/boracomet/gocker/internal/store"
)

const (
	pending = "pending" // the new program is in its place, but has not answered yet
	undoing = "undoing" // it did not come up: the old one has to return, or has returned but not yet its data
	undone  = "undone"
	done    = "done"
)

// state is what an old and a new version tell each other, in a file of the data folder. Both must understand it, so
// fields are only ever added.
type state struct {
	Phase   string `json:"phase"`
	From    string `json:"from"`
	To      string `json:"to"`
	Exe     string `json:"exe"`
	Starts  int    `json:"starts"`  // how often the new program has begun
	Schema  int    `json:"schema"`  // what the old program can read
	Restore bool   `json:"restore"` // the new one has changed the database, so the copy must come back
	Error   string `json:"error"`
	Told    bool   `json:"told"` // people know about the result
}

// Guard watches over an update from the first moment of a program to the last.
type Guard struct {
	data, source, version string
	exe                   string // "" when it is unknown
	st                    *state
	restart               func(exe string) error
	useless               string // a version that a standby tried and that does not work here
}

// Next is a new program that is ready to take over.
type Next struct {
	file, version string
}

const copyName = "before-update.tar.gz"

func (g *Guard) path(name string) string { return filepath.Join(g.data, "update", name) }

func beside(exe, kind string) string {
	return filepath.Join(filepath.Dir(exe), "."+filepath.Base(exe)+"."+kind)
}

// Begin is called before a panel opens anything, with the lock of its data folder; unlock gives that away right before
// another program takes over. Begin does not return when an earlier version has to do that.
func Begin(dataDir, source, version string, unlock func()) (*Guard, error) {
	g := &Guard{data: dataDir, source: source, version: version, restart: func(exe string) error {
		unlock()
		return restart(exe)
	}}
	if exe, err := os.Executable(); err == nil {
		if exe, err = filepath.EvalSymlinks(exe); err == nil {
			g.exe = exe
		}
	}
	return g, g.begin()
}

func (g *Guard) begin() error {
	if g.exe != "" { // half a download of an earlier run, and programs that Windows could not delete while they ran
		for _, kind := range []string{"new-*", "old-*", "bad*"} {
			rest, _ := filepath.Glob(beside(g.exe, kind))
			for _, f := range rest {
				_ = os.Remove(f)
			}
		}
	}
	raw, err := os.ReadFile(g.path("state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	st := &state{}
	if err == nil {
		err = json.Unmarshal(raw, st)
	}
	if err != nil {
		slog.Error("the notes about the last update cannot be read", "err", err)
		return nil
	}
	g.st = st
	switch {
	case st.Phase == pending && st.To == g.version:
		if st.Starts > 1 { // once can be a power cut
			return g.undo(errors.New("the new version ended before it answered"))
		}
		st.Starts++
		return g.write()
	case st.Phase == undoing && st.To == g.version:
		return g.undo(errors.New(st.Error))
	case st.Phase == undoing && st.From == g.version:
		if st.Restore {
			if _, err := backup.PutPanelBackLocked(g.path(copyName), g.data, g.source); err != nil {
				return fmt.Errorf("the update to %s failed, and the copy of the data from before it cannot be put back (it is in %s): %w", st.To, g.path(copyName), err)
			}
		}
		st.Phase = undone
		return g.write()
	case st.Phase == pending || st.Phase == undoing: // somebody installed yet another version by hand
		g.st = nil
		return os.Remove(g.path("state.json"))
	}
	if g.exe != "" { // Windows could not delete it when the update was confirmed
		_ = os.Remove(beside(g.exe, "old"))
	}
	return nil
}

// write is careful, because the next program depends on what it finds.
func (g *Guard) write() error {
	raw, err := json.Marshal(g.st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(g.path(""), 0o700); err != nil {
		return err
	}
	tmp := g.path("state.new")
	if err := writeSynced(tmp, raw); err != nil {
		return err
	}
	return os.Rename(tmp, g.path("state.json"))
}

func writeSynced(name string, raw []byte) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	return errors.Join(err, f.Sync(), f.Close())
}

// Fresh reports whether this program is a new version that nobody has seen answering yet.
func (g *Guard) Fresh() bool { return g.st != nil && g.st.Phase == pending }

// Seen makes the update final before the panel hands over to another program that goes on with this version.
func (g *Guard) Seen() error {
	if !g.Fresh() {
		return nil
	}
	return g.confirm()
}

// confirm makes the update final.
func (g *Guard) confirm() error {
	g.st.Phase = done
	if err := g.write(); err != nil {
		return err
	}
	_ = os.Remove(beside(g.st.Exe, "old")) // on Windows the next start does it when it is still in use
	return nil
}

// End is called when the panel has closed everything. next is the version that shall take over, err why the panel
// ended by itself. It returns only when neither another program takes over nor should.
func (g *Guard) End(next *Next, err error) error {
	switch {
	case err != nil && g.Fresh():
		if uerr := g.undo(err); uerr != nil && uerr != err {
			slog.Error("the earlier version could not be brought back", "err", uerr)
		}
	case err == nil && next != nil:
		return g.apply(next)
	}
	return err
}

// apply puts the new program in the place of this one and goes on as that. When it cannot, this version starts again.
func (g *Guard) apply(n *Next) error {
	g.st = &state{Phase: pending, From: g.version, To: n.version, Exe: g.exe, Schema: store.Steps()}
	err := g.write()
	if err == nil {
		err = replace(n.file, g.exe)
	}
	if err != nil {
		slog.Error("the new version could not be put in place", "err", err)
		_ = os.Remove(n.file)
		g.st.Phase, g.st.Error = undone, err.Error()
		_ = g.write()
		return g.restart(g.exe)
	}
	if err := g.restart(g.exe); err != nil {
		return g.undo(err)
	}
	return nil
}

// undo brings the earlier version back. It returns cause when there is none.
func (g *Guard) undo(cause error) error {
	st := g.st
	old := beside(st.Exe, "old")
	if _, err := os.Stat(old); err != nil {
		g.st = nil
		_ = os.Remove(g.path("state.json"))
		return cause
	}
	slog.Error("the new version did not come up, so the one from before takes over again", "version", st.To, "before", st.From, "err", cause)
	st.Phase, st.Error, st.Restore = undoing, cause.Error(), store.Steps() > st.Schema
	if err := g.write(); err != nil {
		return err
	}
	if st.Restore && store.IsPostgres(g.source) {
		if err := g.empty(); err != nil {
			return fmt.Errorf("the update failed, and its changes to the database cannot be undone: %w", err)
		}
	}
	if err := putBack(old, st.Exe); err != nil {
		return err
	}
	return g.restart(st.Exe)
}

// empty prepares a PostgreSQL database for a version that cannot read it any more. The copy is looked at first.
func (g *Guard) empty() error {
	f, err := os.Open(g.path(copyName))
	if err != nil {
		return err
	}
	defer f.Close()
	if err := backup.Readable(f); err != nil {
		return err
	}
	st, err := store.Open(g.source, nil)
	if err != nil {
		return err
	}
	defer st.Close()
	return st.Drop(context.Background())
}

// save makes the copy of the panel's data that an update can go back to.
func (g *Guard) save(ctx context.Context, write func(context.Context, io.Writer) error) error {
	if err := os.MkdirAll(g.path(""), 0o700); err != nil {
		return err
	}
	name := g.path(copyName)
	f, err := os.OpenFile(name+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(write(ctx, f), f.Sync(), f.Close()); err != nil {
		_ = os.Remove(name + ".new")
		return err
	}
	return os.Rename(name+".new", name)
}
