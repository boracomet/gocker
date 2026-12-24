package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// Code that somebody sent instead of connecting a repository lies on this machine only, so a backup of the panel holds
// it too: without it the apps would come back and could never be built again.
const (
	noCode    = 0             // for a copy that never leaves this machine
	dailyCode = 200 << 20     // for one that is made every day and kept many times
	allCode   = math.MaxInt64 // for one that somebody asked for on the command line
)

// codeHeld is code that is going into a backup. The files are open, because newer code may take their place meanwhile.
type codeHeld struct {
	names []string // as the manifest names them
	files []*os.File
	left  []string // apps whose code does not fit or is gone
	size  uint64
}

func (c *codeHeld) Close() {
	for _, f := range c.files {
		_ = f.Close()
	}
}

// holdCode opens the code that the snapshot speaks of, the small ones first, up to room bytes.
func (s *Service) holdCode(ctx context.Context, snapshot string, room int64) (c *codeHeld, gone bool, err error) {
	c = &codeHeld{}
	if room == noCode {
		return c, false, nil
	}
	db, err := openDB(snapshot, "ro")
	if err != nil {
		return c, false, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT u.id, a.name FROM uploads u JOIN apps a ON a.id=u.app_id ORDER BY u.size, u.id`)
	if err != nil {
		return c, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, app string
		if err := rows.Scan(&id, &app); err != nil {
			return c, false, err
		}
		name := "uploads/" + id + ".tar.gz"
		if !codeFile.MatchString(name) {
			continue
		}
		f, err := os.Open(filepath.Join(s.o.DataDir, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			c.left, gone = append(c.left, app), true
			continue
		}
		if err != nil {
			return c, false, err
		}
		st, err := f.Stat()
		if err != nil || st.Size() > room {
			_ = f.Close()
			if err != nil {
				return c, false, err
			}
			c.left = append(c.left, app)
			continue
		}
		room -= st.Size()
		c.size += uint64(st.Size())
		c.names, c.files = append(c.names, name), append(c.files, f)
	}
	return c, gone, rows.Err()
}

// panelNote is what people have to know about a backup of the panel that worked, usually nothing.
func panelNote(m *manifest) core.Text {
	var key, code core.Text
	if m.Key == keyFromEnv {
		key = textKeyMissing
	}
	if len(m.Left) > 0 {
		code = core.Tf("The code that was sent for these apps is not in this copy, because it is too large or missing: %s. Keep those folders yourself.",
			"Şu uygulamalar için gönderilen kod çok büyük ya da eksik olduğundan bu kopyada yok: %s. O klasörleri kendiniz saklayın.", strings.Join(m.Left, ", "))
	}
	return core.Join(" ", key, code)
}

// codeStays reports whether the data folder already holds this very code. Its name is never given twice, but a file may
// have been damaged since.
func codeStays(ctx context.Context, dataDir string, f manifestFile) bool {
	in, err := os.Open(filepath.Join(dataDir, filepath.FromSlash(f.Name)))
	if err != nil {
		return false
	}
	defer in.Close()
	_, err = io.Copy(io.Discard, checked(ctxReader{ctx, in}, f))
	return err == nil
}
