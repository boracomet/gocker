package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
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
	turn, err := raise(ctx, st, 2) // the panel that took over has one more than this one
	if err != nil {
		return true, err
	}
	var b standby
	if there, err := st.Setting(ctx, settingStandby, &b); err != nil {
		return true, err
	} else if there {
		// This machine was a server of the standby that took over. It leaves such a machine alone when it reads a
		// higher turn there, and what answers the visitors here for it has to go.
		if err := st.SetSetting(ctx, settingArrival, arrival{Woken: true, Front: true, Apps: []arrivedApp{}}); err != nil {
			return true, err
		}
		if err := ownTurn(b.User, turn); err != nil {
			slog.Warn("the other panel may go on looking after this machine: stop Gocker there", "err", err)
		}
		// It would only send this panel to sleep again.
		if _, err := st.DB.ExecContext(ctx, `DELETE FROM settings WHERE key=?`, settingStandby); err != nil {
			return true, err
		}
	}
	return true, os.Remove(name)
}

// ownTurn writes down on this machine what servers.link.claim writes on a server, in the home folder of the same account.
func ownTurn(account string, turn int) error {
	u, err := user.Lookup(account)
	if err != nil {
		return err
	}
	name := filepath.Join(u.HomeDir, ".gocker", "turn")
	if !exists(name) { // the other panel never got here
		return nil
	}
	return os.WriteFile(name, []byte(strconv.Itoa(turn)+"\n"), 0o600) // the file stays with its owner
}

// raise makes this panel the newer one in the eyes of the servers, see core.SettingTurn.
func raise(ctx context.Context, st *store.Store, by int) (now int, err error) {
	var n int
	if _, err := st.Setting(ctx, core.SettingTurn, &n); err != nil {
		return 0, err
	}
	return n + by, st.SetSetting(ctx, core.SettingTurn, n+by)
}
