package backup

import (
	"encoding/hex"
	"math"
	"runtime/debug"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	kindPanel = "panel"
	kindApp   = "app"
	kindMove  = "move" // everything a panel takes along to another computer

	formatVersion = 1
	dumpVersion   = 2 // an app backup with dumps: older programs must not take their files for volumes
	codeVersion   = 2 // a panel backup with code that people sent: older programs would call it damaged
	manifestName  = "manifest.json"
	dbName        = "gocker.db"
	keyName       = "secret.key"
	engineName    = "docker.json"  // how the Docker driver recognises its containers and volumes
	panelName     = "panel.tar.gz" // the panel's own backup inside a package for another computer

	keyFromFile = "file"
	keyFromEnv  = "environment"

	maxManifest  = 1 << 20
	maxSmallFile = 1 << 20 // secret.key and docker.json
)

// manifest is the first file of every backup.
type manifest struct {
	Version int    `json:"version"` // of this format
	Kind    string `json:"kind"`
	Time    string `json:"time"`             // RFC 3339, UTC
	Gocker  string `json:"gocker,omitempty"` // the program that wrote it, when known

	// Panel backups only.
	Key      string    `json:"key,omitempty"`      // where the encryption key was: "file" or "environment"
	KeyCheck string    `json:"keyCheck,omitempty"` // a sealed word that only opens with the right key
	Note     core.Text `json:"note,omitzero"`
	Left     []string  `json:"left,omitempty"` // apps whose sent code is not among the files

	App   *manifestApp   `json:"app,omitempty"`  // app backups only
	Move  *manifestMove  `json:"move,omitempty"` // packages for another computer only
	Files []manifestFile `json:"files"`          // in the order in which they follow
}

type manifestApp struct {
	ID     string `json:"id"`
	Slug   string `json:"slug"`
	Name   string `json:"name"`
	Driver string `json:"driver"`

	Unused []string `json:"unused,omitempty"` // volumes that held nothing yet and are not among the files
	Engine string   `json:"engine,omitempty"` // the database that wrote the files; "" when they are volumes
}

type manifestMove struct {
	From string     `json:"from"` // the name of the computer
	Apps []movedApp `json:"apps"` // that ran on it, in the order in which they come up again

	Standby bool `json:"standby,omitempty"` // made for a standby: the apps stay where they are
}

type movedApp struct {
	ID     string `json:"id"`
	Run    bool   `json:"run"`              // it was running
	Commit string `json:"commit,omitempty"` // the version that ran
	Backup string `json:"backup,omitempty"` // holds its data
}

type manifestFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	Volume string `json:"volume,omitempty"`
	Path   string `json:"path,omitempty"` // where the app sees the volume
	Dump   string `json:"dump,omitempty"` // the database in this file, or dumpAll
}

func newManifest(kind string, at time.Time) manifest {
	m := manifest{Version: formatVersion, Kind: kind, Time: at.UTC().Format(time.RFC3339)}
	if b, ok := debug.ReadBuildInfo(); ok {
		m.Gocker = b.Main.Version
	}
	return m
}

var volumePattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func volumeFile(volume string) string { return "volumes/" + volume + ".tar" }

// check decides whether a manifest describes a backup of this kind. The names of all files come from
// here on: nothing an archive says is ever used as a path.
func (m *manifest) check(kind string) error {
	if newest := map[string]int{kindApp: dumpVersion, kindPanel: codeVersion}[m.Kind]; m.Version > max(newest, formatVersion) {
		return errNewerFormat
	}
	dumps := m.Version == dumpVersion && m.Kind == kindApp && m.App != nil && engines[m.App.Engine].dump != nil
	code := m.Version == codeVersion && m.Kind == kindPanel
	if m.Version != formatVersion && !dumps && !code || m.Kind == "" || len(m.Files) == 0 {
		return errDamaged
	}
	if m.Kind != kind {
		return errOtherKind
	}
	seen := map[string]bool{}
	var total int64
	for _, f := range m.Files {
		sum, err := hex.DecodeString(f.SHA256)
		if err != nil || len(sum) != 32 || seen[f.Name] || f.Size < 0 || f.Size > math.MaxInt64-total || !m.expects(f) {
			return errDamaged
		}
		total += f.Size
		seen[f.Name] = true
	}
	if kind == kindPanel && (!seen[dbName] || m.Key != keyFromFile && m.Key != keyFromEnv || seen[keyName] != (m.Key == keyFromFile)) {
		return errDamaged
	}
	if kind == kindMove && (!seen[panelName] || m.Move == nil) {
		return errDamaged
	}
	return nil
}

// codeFile is code that somebody sent instead of connecting a repository, as it lies in the data folder.
var codeFile = lazyre.New(`^uploads/[A-Za-z0-9][A-Za-z0-9_-]{0,63}\.tar\.gz$`)

// versionFile is a stored version of a compose project, as the driver keeps it in the data folder.
var versionFile = lazyre.New(`^compose/[A-Za-z0-9][A-Za-z0-9_-]{0,63}/[A-Za-z0-9][A-Za-z0-9_-]{0,63}(\.json|\.tar\.gz)$`)

func (m *manifest) expects(f manifestFile) bool {
	if m.Kind == kindApp && m.Version == dumpVersion {
		return f.Dump != "" && f.Volume == "" && len(f.Dump) <= 256 && dumpFile.MatchString(f.Name)
	}
	if m.Kind == kindApp {
		return volumePattern.MatchString(f.Volume) && f.Name == volumeFile(f.Volume)
	}
	if m.Kind == kindMove {
		slug, _, _ := nameParts(f.Name)
		return f.Name == panelName || slug != "" || versionFile.MatchString(f.Name) || codeFile.MatchString(f.Name)
	}
	if m.Version == codeVersion && codeFile.MatchString(f.Name) {
		return true
	}
	return f.Name == dbName || (f.Name == keyName || f.Name == engineName) && f.Size <= maxSmallFile
}

// size is what all files take once they are unpacked.
func (m *manifest) size() uint64 {
	var n uint64
	for _, f := range m.Files {
		n += uint64(f.Size)
	}
	return n
}
