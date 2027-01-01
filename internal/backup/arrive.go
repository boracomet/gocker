package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

// The other end of a move: a panel that nobody has set up yet takes the file, checks all of it, and starts again as
// the panel that was moved. Only then its apps get their data and are published here.

const (
	arrivalFolder  = ".arrival" // in the data folder
	arrivalPackage = "package"  // as it was sent, still encrypted
	arrivalNew     = "new"      // what was in it
	arrivalReady   = "ready"    // its manifest: everything was checked, the next start puts it in place
	arrivalProblem = "problem"  // why that did not work

	settingArrival = "panel.arrival"
)

func (s *Service) arrivalPath(name string) string {
	return filepath.Join(s.o.DataDir, arrivalFolder, name)
}

// getArrival tells the first page whether a file is here already.
func (s *Service) getArrival(c *gin.Context) {
	out := gin.H{"possible": s.o.Again != nil && s.o.Newcomer != nil, "waiting": int64(0)}
	if st, err := os.Stat(s.arrivalPath(arrivalPackage)); err == nil {
		out["waiting"] = st.Size()
	}
	var t core.Text
	if raw, err := os.ReadFile(s.arrivalPath(arrivalProblem)); err == nil && json.Unmarshal(raw, &t) == nil {
		out["problem"] = t
	}
	httpx.OK(c, out)
}

func (s *Service) newcomer(c *gin.Context, token string) bool {
	if s.o.Again == nil || s.o.Newcomer == nil {
		httpx.Fail(c, core.ErrNotFound)
		return false
	}
	return s.o.Newcomer(c, token)
}

// takeArrival stores the file, which is the body of the request.
func (s *Service) takeArrival(c *gin.Context) {
	body := &patient{c.Request.Body, http.NewResponseController(c.Writer), s.tm.silence}
	refuse := func() {
		_ = body.rc.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, _ = io.CopyN(io.Discard, c.Request.Body, 64<<20)
	}
	if !s.newcomer(c, c.GetHeader("X-Setup-Token")) {
		return
	}
	if !s.tryTake() {
		refuse()
		httpx.Fail(c, errBusy)
		return
	}
	defer s.give()
	if err := s.keepArrival(c.Request.Context(), c.Request.ContentLength, body); err != nil {
		refuse()
		httpx.Fail(c, err)
		return
	}
	_ = body.rc.SetReadDeadline(time.Time{})
	httpx.OK(c, nil)
}

func (s *Service) keepArrival(ctx context.Context, size int64, body io.Reader) error {
	dir := filepath.Join(s.o.DataDir, arrivalFolder)
	if err := errors.Join(os.RemoveAll(dir), os.Mkdir(dir, 0o700)); err != nil {
		return err
	}
	// Unpacked it lies here a second time.
	if err := s.need(dir, 2*uint64(max(size, 0))); err != nil {
		return err
	}
	part := s.arrivalPath(arrivalPackage + ".part")
	err := createFile(part, func(w io.Writer) error {
		_, err := io.Copy(&roomWriter{s: s, w: w}, ctxReader{ctx, body})
		return err
	})
	if err == nil {
		var f *os.File
		if f, err = os.Open(part); err == nil {
			if !isSealed(f) {
				err = errNotAMove
			}
			_ = f.Close()
		}
	}
	if err == nil {
		return os.Rename(part, s.arrivalPath(arrivalPackage))
	}
	logIf("file not removed", os.RemoveAll(dir))
	return err
}

var errNotAMove = core.Bad("file", "not_a_move", core.T(
	"This is not a file for a move. On the old computer it is made in Settings, under Panel; its name begins with gocker-move.",
	"Bu bir taşıma dosyası değil. Eski bilgisayarda Ayarlar, Panel bölümünde hazırlanır; adı gocker-move ile başlar."))

// openArrival decrypts and checks the file. When all is well the panel starts again and takes everything over.
func (s *Service) openArrival(c *gin.Context) {
	var in struct {
		Token      string `json:"token"`
		Passphrase string `json:"passphrase"`
	}
	if !httpx.Bind(c, &in) || !s.newcomer(c, in.Token) {
		return
	}
	if !s.tryTake() {
		httpx.Fail(c, errBusy)
		return
	}
	defer s.give()
	m, err := s.unpackArrival(context.WithoutCancel(c.Request.Context()), s.arrivalPath(arrivalPackage), in.Passphrase)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"from": m.Move.From, "apps": len(m.Move.Apps)})
	time.AfterFunc(s.tm.leave, s.o.Again)
}

// unpackArrival leaves everything ready for Land. file is encrypted.
func (s *Service) unpackArrival(ctx context.Context, file, passphrase string) (*manifest, error) {
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errNoMove.With(err)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	plain, err := unseal(f, func(salt []byte) []byte { return master(passphrase, salt) })
	if err != nil {
		return nil, err
	}
	to := s.arrivalPath(arrivalNew)
	if err := errors.Join(os.RemoveAll(to), os.MkdirAll(to, 0o700)); err != nil {
		return nil, err
	}
	m, err := unpack(ctx, plain, kindMove,
		func(m *manifest) error { return s.need(to, m.size()) },
		// Every name follows one of the patterns that check allows.
		func(v manifestFile, in io.Reader) error {
			name := filepath.Join(to, filepath.FromSlash(v.Name))
			if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
				return err
			}
			return createFile(name, func(w io.Writer) error { _, err := io.Copy(&roomWriter{s: s, w: w}, in); return err })
		})
	if errors.Is(err, errWrongPassphrase) {
		err = errWrongMovePassword
	}
	if err == nil {
		err = s.tryPanel(ctx, filepath.Join(to, panelName))
	}
	if err == nil {
		m.Move.Lost = nil // nobody sends that
		err = s.setReady(m)
	}
	if err != nil {
		logIf("files not removed", os.RemoveAll(to))
		return nil, err
	}
	return m, nil
}

// setReady makes the next start put in place what was unpacked and checked.
func (s *Service) setReady(m *manifest) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_ = os.Remove(s.arrivalPath(arrivalProblem))
	return createFile(s.arrivalPath(arrivalReady), func(w io.Writer) error { _, err := w.Write(raw); return err })
}

// tryPanel finds out whether the panel's own backup will work here, before anything ends because of it.
func (s *Service) tryPanel(ctx context.Context, name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := os.MkdirTemp(s.o.DataDir, restorePrefix)
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	_, err = s.openPanel(ctx, f, tmp)
	return err
}

// Unpack is for the command line: it does with the file of a move what the first page does. It returns false when the
// file is something else.
func Unpack(ctx context.Context, file, passphrase, dataDir string) (yes bool, err error) {
	s := New(Options{DataDir: dataDir})
	f, err := os.Open(file)
	if err != nil {
		return false, err
	}
	defer f.Close()
	if !isSealed(f) || passphrase == "" {
		return false, nil
	}
	plain, err := unseal(f, func(salt []byte) []byte { return master(passphrase, salt) })
	if err != nil {
		return false, err
	}
	if _, err := peek(plain, kindMove); errors.Is(err, errOtherKind) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	_, err = s.unpackArrival(ctx, file, passphrase)
	return true, err
}

// arrivedApp is where one app of a move stands.
type arrivedApp struct {
	movedApp
	State string    `json:"state"` // "waiting", "data", "start", "done", "failed"
	Data  bool      `json:"data"`  // it is back
	Error core.Text `json:"error,omitzero"`
}

type arrival struct {
	From  string       `json:"from"`
	At    int64        `json:"at"`
	Front bool         `json:"front"` // this machine was a server until now, and what answered its visitors still runs
	Apps  []arrivedApp `json:"apps"`
	Done  bool         `json:"done"`
	Wall  bool         `json:"wall"` // the other machine had rules for its ports, which are off here

	Woken   bool   `json:"woken"`   // it never left: a standby had taken over, and now this panel goes on
	Standby bool   `json:"standby"` // nobody moved the panel: its machine failed, and this one stood by
	Old     string `json:"old"`     // the server that the machine which failed is now
	Told    bool   `json:"told"`    // people know, and names lead here

	Lost   bool   `json:"lost"`            // the old machine is gone, and the apps come from a storage
	Listed bool   `json:"listed"`          // what lies there is known
	Place  string `json:"place,omitempty"` // the storage that the panel came from, see remote.ID
}

// Land puts a panel in place that was unpacked and checked. The caller holds the lock of the folder, and nothing uses the
// database. Done again after it was interrupted it goes on. Without anything to do it does nothing.
func Land(ctx context.Context, dataDir, source string) error {
	return landWith(ctx, dataDir, source, ownKeys())
}

func landWith(ctx context.Context, dataDir, source string, keys []string) error {
	s := New(Options{DataDir: dataDir})
	raw, err := os.ReadFile(s.arrivalPath(arrivalReady))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = s.land(ctx, raw, source, keys); err == nil {
		slog.Info("the panel has arrived on this computer")
		return errors.Join(os.RemoveAll(filepath.Join(dataDir, arrivalFolder)), os.RemoveAll(watchPath(dataDir)))
	}
	why, _ := json.Marshal(messageOf(err))
	return errors.Join(err, os.Remove(s.arrivalPath(arrivalReady)), os.WriteFile(s.arrivalPath(arrivalProblem), why, 0o600))
}

func (s *Service) land(ctx context.Context, raw []byte, source string, keys []string) error {
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if err := m.check(kindMove); err != nil {
		return err
	}
	from := s.arrivalPath(arrivalNew)
	if _, err := PutPanelBackLocked(filepath.Join(from, panelName), s.o.DataDir, source); err != nil {
		return err
	}
	if err := s.onlyName(); err != nil {
		return err
	}
	for _, f := range m.Files {
		to := filepath.Join(s.o.DataDir, filepath.FromSlash(f.Name))
		if f.Name == panelName {
			continue
		}
		if slug, _, _ := nameParts(f.Name); slug != "" {
			to = filepath.Join(s.folder, f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(from, filepath.FromSlash(f.Name)), to); err != nil && !(errors.Is(err, fs.ErrNotExist) && exists(to)) {
			return err
		}
	}
	st, err := store.Open(source, nil) // no secret is read here
	if err != nil {
		return err
	}
	return errors.Join(settleIn(ctx, st, &m, keys), st.Close())
}

// onlyName keeps of docker.json what this panel calls itself. The images it lists lie on the other computer; here one of
// the same name may belong to somebody.
func (s *Service) onlyName() error {
	name := filepath.Join(s.o.DataDir, engineName)
	raw, err := readSmall(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var st struct {
		Panel  string   `json:"panel"`
		Pulled []string `json:"pulled"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	if err != nil {
		return err
	}
	st.Pulled = []string{}
	raw, _ = json.Marshal(st)
	if err := os.WriteFile(name+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(name+".tmp", name)
}

// ownKeys lists the public SSH keys of this machine, as "type key".
func ownKeys() []string {
	files, _ := filepath.Glob("/etc/ssh/ssh_host_*_key.pub")
	var out []string
	for _, f := range files {
		if raw, err := readSmall(f); err == nil {
			out = append(out, bareKey(string(raw)))
		}
	}
	return out
}

func bareKey(line string) string {
	f := strings.Fields(line)
	return strings.Join(f[:min(2, len(f))], " ")
}

// settleIn makes the database fit this machine. keys are what it shows as a server: when it was one of this panel's
// servers until now, the apps there are now the ones beside the panel.
func settleIn(ctx context.Context, st *store.Store, m *manifest, keys []string) error {
	var was arrival
	if there, err := st.Setting(ctx, settingArrival, &was); err != nil {
		return err
	} else if there && was.At == timeOf(m) {
		return nil // it was interrupted after this
	}
	a := arrival{From: m.Move.From, At: timeOf(m), Apps: []arrivedApp{}, Standby: m.Move.Standby, Lost: m.Move.Lost != nil}
	backups, versions := map[string]bool{}, map[string]bool{}
	for _, v := range m.Move.Apps {
		a.Apps = append(a.Apps, arrivedApp{movedApp: v, State: "waiting"})
		backups[v.Backup] = true
	}
	for _, f := range m.Files {
		if v, ok := strings.CutSuffix(f.Name, ".json"); ok {
			versions[v] = true
		}
	}
	return st.Tx(ctx, func(tx *sql.Tx) error {
		do := func(query string, args ...any) error { _, err := tx.ExecContext(ctx, query, args...); return err }
		each := func(query string, f func(id, text string) error) error {
			rows, err := tx.QueryContext(ctx, query)
			if err != nil {
				return err
			}
			var all [][2]string
			for rows.Next() {
				var v [2]string
				if err := rows.Scan(&v[0], &v[1]); err != nil {
					_ = rows.Close()
					return err
				}
				all = append(all, v)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				return err
			}
			for _, v := range all {
				if err := f(v[0], v[1]); err != nil {
					return err
				}
			}
			return nil
		}
		// The files of the other backups stayed on the old computer.
		if err := each(`SELECT id, status FROM backups`, func(id, _ string) error {
			if backups[id] && !a.Lost {
				return nil
			}
			return do(`DELETE FROM backups WHERE id=?`, id)
		}); err != nil {
			return err
		}
		if a.Lost { // arrive looks into the storage and lists what is really there
			to := m.Move.Lost.Storage
			a.Place = to.ID
			key, what := settingRemote, any(to)
			if to.ID != "" {
				var all []remote
				if err := each(`SELECT key, value FROM settings WHERE key='`+settingPlaces+`'`, func(_, v string) error { return json.Unmarshal([]byte(v), &all) }); err != nil {
					return err
				}
				key, what = settingPlaces, withPlace(all, to)
			}
			raw, err := json.Marshal(what)
			if err != nil {
				return err
			}
			if err := errors.Join(do(`DELETE FROM remote_copies`),
				do(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, string(raw))); err != nil {
				return err
			}
		}
		// So did the projects that existed there before Gocker.
		if err := each(`SELECT id, compose FROM apps WHERE server_id=''`, func(id, text string) error {
			var c core.Compose
			if err := json.Unmarshal([]byte(text), &c); err != nil || !stays(core.App{Compose: c}) {
				return err
			}
			return do(`DELETE FROM apps WHERE id=?`, id)
		}); err != nil {
			return err
		}
		if m.Move.Standby {
			if err := takeOver(do, each, m, &a, &keys); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`UPDATE domains SET status='pending', last_error='' WHERE app_id IN (SELECT id FROM apps WHERE server_id='')`,
			`UPDATE deployments SET status='replaced' WHERE server_id='' AND status='live'`,
			`UPDATE deployments SET status='canceled' WHERE status='trial'`, // a trial needs the live version beside it
			`DELETE FROM app_trials`,
			`UPDATE deployments SET artifact='', instance_id='', instance_addr='' WHERE server_id=''`,
			`UPDATE apps SET current_id='', desired='stopped' WHERE server_id=''`,
			`DELETE FROM left_behind WHERE server_id=''`,
		} {
			if err := do(q); err != nil {
				return err
			}
		}
		// Of projects on other servers only the version that runs came along.
		older := ``
		if a.Lost { // what runs there goes on
			older = ` AND id NOT IN (SELECT current_id FROM apps)`
		}
		if err := each(`SELECT id, artifact FROM deployments WHERE artifact LIKE 'compose/%'`+older, func(id, artifact string) error {
			if versions[artifact] {
				return nil
			}
			return do(`UPDATE deployments SET artifact='' WHERE id=?`, id)
		}); err != nil {
			return err
		}
		if err := each(`SELECT id, host_key FROM servers`, func(id, key string) error {
			if !slices.Contains(keys, bareKey(key)) {
				return nil
			}
			a.Front = true
			if err := each(`SELECT id, also_on FROM apps WHERE also_on<>''`, func(app, on string) error {
				list := core.Tags(on).List()
				for i := range list {
					if list[i] == id {
						list[i] = core.OnPanel
					}
				}
				return do(`UPDATE apps SET also_on=? WHERE id=?`, strings.Join(list, ","), app)
			}); err != nil {
				return err
			}
			for _, table := range []string{"apps", "deployments", "left_behind", "tunnel_doors"} {
				if err := do(`UPDATE `+table+` SET server_id='' WHERE server_id=?`, id); err != nil {
					return err
				}
			}
			// Its doors keep their address, also when this machine has another one already.
			if err := do(`UPDATE tunnel_places SET server_id='' WHERE server_id=? AND NOT EXISTS (SELECT 1 FROM tunnel_places p WHERE p.server_id='')`, id); err != nil {
				return err
			}
			for _, table := range []string{"tunnel_places", "tunnel_own"} { // here is the tunnel of the panel now
				if err := do(`DELETE FROM `+table+` WHERE server_id=?`, id); err != nil {
					return err
				}
			}
			if err := each(`SELECT key, value FROM settings WHERE key='`+core.SettingBuilds+`'`, func(key, v string) error {
				var b core.BuildsOn
				if err := json.Unmarshal([]byte(v), &b); err != nil || b.On != id {
					return err
				}
				raw, _ := json.Marshal(core.BuildsOn{On: core.BuildsOnPanel}) // it still makes the versions for the others
				return do(`UPDATE settings SET value=? WHERE key=?`, string(raw), key)
			}); err != nil {
				return err
			}
			return do(`DELETE FROM servers WHERE id=?`, id)
		}); err != nil {
			return err
		}
		// Those rules fit the other machine. Here nobody has tried them, and they could shut out what runs beside Gocker.
		if err := each(`SELECT key, value FROM settings WHERE key='`+core.SettingWall+`'`, func(key, v string) error {
			var rules map[string]any
			if json.Unmarshal([]byte(v), &rules) != nil || rules["on"] != true {
				return nil
			}
			rules["on"], a.Wall = false, true
			raw, _ := json.Marshal(rules)
			return do(`UPDATE settings SET value=? WHERE key=?`, string(raw), key)
		}); err != nil {
			return err
		}
		var turn int
		if err := each(`SELECT key, value FROM settings WHERE key='`+core.SettingTurn+`'`, func(_, v string) error { return json.Unmarshal([]byte(v), &turn) }); err != nil {
			return err
		}
		for key, v := range map[string]any{core.SettingTurn: turn + 1, settingArrival: a} {
			raw, err := json.Marshal(v)
			if err != nil {
				return err
			}
			if err := do(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value=excluded.value`, key, string(raw)); err != nil {
				return err
			}
		}
		return nil
	})
}

func timeOf(m *manifest) int64 {
	t, _ := time.Parse(time.RFC3339, m.Time)
	return t.UnixMilli()
}
