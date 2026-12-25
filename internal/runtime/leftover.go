package runtime

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// leftover is a note written while a program runs. The next run of the panel ends what it names.
type leftover struct {
	PID   int    `json:"pid"`
	Start string `json:"start"` // tells it from a later program with the same number
	Dir   string `json:"dir"`   // where it works
}

func writeNote(file string, p program, dir string) {
	if p.start == "" {
		return // it ended already
	}
	if err := writeJSON(file, leftover{PID: p.pid, Start: p.start, Dir: dir}); err != nil {
		slog.Warn("process: could not note a running program", "err", err)
	}
}

func removeNote(file string) {
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("process: could not remove a note", "err", err)
	}
}

// earlierLog matches the output of instances. It stays until EarlierLogs is asked for it.
const earlierLog = "prc_*.*.*.log*"

func (p *Process) endLeftovers() error {
	dir := filepath.Join(p.dir, "instances")
	files, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	for _, f := range files {
		name := filepath.Join(dir, f.Name())
		if ours, _ := filepath.Match(earlierLog, f.Name()); ours {
			if name = strings.TrimSuffix(name, ".1"); !slices.Contains(p.earlier, name) {
				p.earlier = append(p.earlier, name)
			}
			continue
		}
		wg.Go(func() {
			if raw, err := os.ReadFile(name); err == nil && filepath.Ext(name) == ".json" {
				var l leftover
				if json.Unmarshal(raw, &l) == nil && l.PID > 1 && l.Start != "" {
					if err := endLeftover(l, p.leftoverGrace); err != nil {
						slog.Warn("process: could not end a program from an earlier run", "pid", l.PID, "err", err)
					}
				}
			}
			if err := os.Remove(name); err != nil {
				slog.Warn("process: could not remove an old file", "file", f.Name(), "err", err)
			}
		})
	}
	wg.Wait()
	return nil
}

// sweepReleases deletes what a killed panel left half done. A finished release is a folder with a note beside it.
func (p *Process) sweepReleases() error {
	top := filepath.Join(p.dir, "releases")
	apps, err := os.ReadDir(top)
	if err != nil {
		return err
	}
	for _, app := range apps {
		files, err := os.ReadDir(filepath.Join(top, app.Name()))
		if err != nil {
			continue // not a folder of ours
		}
		have := map[string]bool{}
		for _, f := range files {
			have[f.Name()] = true
		}
		for name := range have {
			number, isNote := strings.CutSuffix(name, ".json")
			dir, note, err := p.release(app.Name() + "/" + number)
			if err != nil || have[number] && have[number+".json"] {
				continue
			}
			if isNote {
				err = os.Remove(note)
			} else {
				err = removeTree(dir)
			}
			if err != nil {
				slog.Warn("process: could not remove an unfinished build", "app", app.Name(), "err", err)
			}
		}
		_ = os.Remove(filepath.Join(top, app.Name())) // succeeds only when nothing is left in it
	}
	return nil
}
