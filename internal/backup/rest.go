package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store"
)

// Two panels must not look after the same servers: each would remove what the other one starts. So the panel that was
// left behind rests, until somebody wakes it on its own machine.

const restName = "moved.json" // in the data folder

type rest struct {
	At int64 `json:"at"`
}

func lieDown(dataDir string) error {
	raw, _ := json.Marshal(rest{core.Now()})
	name := filepath.Join(dataDir, restName)
	_ = os.Remove(name)
	return errors.Join(os.WriteFile(name, raw, 0o600), syncDir(dataDir))
}

// Resting tells since when the panel of a data folder rests, because it lives somewhere else now.
func Resting(dataDir string) (since time.Time, yes bool) {
	raw, err := os.ReadFile(filepath.Join(dataDir, restName))
	if err != nil {
		return time.Time{}, false
	}
	var r rest
	_ = json.Unmarshal(raw, &r)
	return time.UnixMilli(r.At), true
}

// Wake lets a resting panel go on. The servers belong to it again; the other panel leaves them alone from then on.
func Wake(ctx context.Context, dataDir string, st *store.Store) (was bool, err error) {
	name := filepath.Join(dataDir, restName)
	if _, err := os.Lstat(name); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err := raise(ctx, st, 2); err != nil { // the panel that took over has one more than this one
		return true, err
	}
	return true, os.Remove(name)
}

// raise makes this panel the newer one in the eyes of the servers, see core.SettingTurn.
func raise(ctx context.Context, st *store.Store, by int) error {
	var n int
	if _, err := st.Setting(ctx, core.SettingTurn, &n); err != nil {
		return err
	}
	return st.SetSetting(ctx, core.SettingTurn, n+by)
}
