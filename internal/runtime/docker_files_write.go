package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// enterScript goes into the folder $1 and stays there, so that nothing can lead the rest of a script elsewhere.
// The folder has to be the one that was named and not a link to another.
const enterScript = `[ -d "$1" ] || exit 3
cd -P "$1" 2>/dev/null || exit 3
[ "$(pwd -P)" = "$1" ] || { pwd -P; exit 4; }
f="./$2"
there() { [ -e "$f" ] || [ -L "$f" ]; }
own() { o=$1; [ -n "$o" ] || o=$(stat -c %u:%g . 2>/dev/null); [ -z "$o" ] || chown "$o" "$2" 2>/dev/null; :; }
`

// Until the file has arrived as a whole it has another name.
const putScript = enterScript + `t="./$3" size=$4 how=$5 owner=$6 mode=644
if there; then
  [ -L "$f" ] && exit 6
  [ -f "$f" ] || exit 6
  [ "$how" = replace ] || exit 5
  mode=$(stat -c %a "$f" 2>/dev/null) || mode=644
  owner=$(stat -c %u:%g "$f" 2>/dev/null)
fi
df -Pk . 2>/dev/null | {
  read -r _; read -r _ all _ free _
  case "$all$free" in ''|*[!0-9]*) exit 0;; esac
  spare=$((all / 20)); [ "$spare" -gt 262144 ] && spare=262144
  [ $((size / 1024 + spare)) -lt "$free" ]
} || exit 10
trap 'rm -f "$t"' EXIT
trap 'exit 7' HUP INT TERM
umask 077
if [ "$size" = 0 ]; then : > "$t"; else head -c "$size" > "$t"; fi || exit 8
[ "$(($(wc -c < "$t")))" = "$size" ] || exit 7
own "$owner" "$t"
chmod "$mode" "$t" || exit 8
if [ "$how" != replace ]; then
  ln "$t" "$f" 2>/dev/null && exit 0
  there && exit 5
fi
[ -d "$f" ] && exit 6
mv -f "$t" "$f" || exit 8
exit 0`

const mkdirScript = enterScript + `there && exit 5
umask 022
mkdir "$f" || exit 8
own "$3" "$f"
exit 0`

const removeScript = enterScript + `there || exit 9
rm -rf "$f" || exit 8
exit 0`

var (
	errFileThere = core.Conflict("exists", core.T("Something with this name is here already.", "Burada bu adda bir şey zaten var."))
	errFileCut   = core.Bad("file", "upload_broken", core.T("The file did not arrive as a whole, so nothing was changed. Please try again.", "Dosya tam ulaşmadı, bu yüzden hiçbir şey değiştirilmedi. Lütfen yeniden deneyin."))
	errFileFull  = core.Conflict("no_space", core.T("There is not enough free space for this file.", "Bu dosya için yeterli boş alan yok."))
	errFileKind  = core.Conflict("not_a_file", core.T("There is a folder or a link with this name, and an upload never replaces those.", "Bu adda bir klasör ya da bağlantı var; yükleme bunların yerine geçmez."))
	errFileRight = core.Conflict("read_only", core.T("Nothing can be changed here: the app may only read this place.", "Burada hiçbir şey değiştirilemez: uygulama burayı yalnızca okuyabilir."))
	errFileWrite = core.Conflict("not_written", core.T("The container could not do this. Nothing was replaced.", "Konteyner bunu yapamadı. Hiçbir şeyin yerine geçilmedi."))
	errFileKept  = core.Conflict("storage_folder", core.T(
		"This folder is storage of the app or holds some, so it cannot be deleted here. You can delete what is in it.",
		"Bu klasör uygulamanın depolama alanı ya da onu içeriyor, bu yüzden buradan silinemez. İçindekileri silebilirsiniz."))
	errFileSystem = core.Conflict("system_folder", core.T(
		"This belongs to the system in the container, and the app needs it to run. It cannot be deleted here.",
		"Bu, konteynerdeki sisteme ait ve uygulamanın çalışması için gerekli. Buradan silinemez."))
	errNoWriteShell = core.Conflict("no_shell", core.T(
		"Files cannot be changed here: this image leaves out the programs for it, as very small images do. Without them Gocker could not make sure that a broken upload spoils nothing.",
		"Burada dosyalar değiştirilemez: çok küçük imajlarda olduğu gibi bu imajda da gereken programlar yok. Onlar olmadan Gocker, yarım kalan bir yüklemenin hiçbir şeyi bozmayacağından emin olamaz."))
)

func errFileLinked(real string) error {
	return core.Conflict("linked_folder", core.Tf("This folder is a link. Open the folder it leads to and try again there: %s", "Bu klasör bir bağlantı. Gittiği klasörü açıp orada yeniden deneyin: %s", real))
}

var _ core.FileWriter = (*Docker)(nil)

// PutFile implements core.FileWriter.
func (d *Docker) PutFile(ctx context.Context, id, dir, name string, size int64, replace bool, from io.Reader) (kept bool, err error) {
	e, c, err := d.owned(ctx, id)
	if err != nil {
		return false, err
	}
	how, temp := "new", ".gocker-part-"+core.NewSecret(6)
	if replace {
		how = "replace"
	}
	err = d.change(ctx, c.ID, putScript, io.LimitReader(from, size), dir, name, temp, strconv.FormatInt(size, 10), how, ownerIn(ctx, e, c))
	if err != nil {
		// The script takes its part away itself, unless it was ended before it could.
		bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if rerr := d.change(bg, c.ID, enterScript+`rm -f "$f"; exit 0`, nil, dir, temp); rerr != nil {
			slog.Debug("docker: the part of a broken upload was not looked for", "err", rerr)
		}
	}
	return outlives(c, path.Join(dir, name)), err
}

// MakeFolder implements core.FileWriter.
func (d *Docker) MakeFolder(ctx context.Context, id, dir, name string) (kept bool, err error) {
	e, c, err := d.owned(ctx, id)
	if err != nil {
		return false, err
	}
	return outlives(c, path.Join(dir, name)), d.change(ctx, c.ID, mkdirScript, nil, dir, name, ownerIn(ctx, e, c))
}

// DeleteFile implements core.FileWriter.
func (d *Docker) DeleteFile(ctx context.Context, id, name string) error {
	_, c, err := d.owned(ctx, id)
	if err != nil {
		return err
	}
	name = path.Clean(name)
	for _, m := range c.Mounts {
		if core.InFolder(path.Clean(m.Destination), name) {
			return errFileKept
		}
	}
	if !outlives(c, name) && (path.Dir(name) == "/" || core.MachineFolder(name)) {
		return errFileSystem
	}
	return d.change(ctx, c.ID, removeScript, nil, path.Dir(name), path.Base(name))
}

// outlives tells whether a place is in storage, so that the next version has it too.
func outlives(c container, p string) bool {
	at, kept := "", false
	for _, m := range c.Mounts {
		if dir := path.Clean(m.Destination); core.InFolder(p, dir) && len(dir) > len(at) {
			at, kept = dir, m.Type == "bind" || m.Type == "volume" && !namelessVolume.MatchString(m.Name)
		}
	}
	return kept
}

// ownerIn is the user the app runs as, "" when it starts as root: then it often steps down to another one later, and
// the owner of the folder is the better guess.
func ownerIn(ctx context.Context, e *engine, c container) string {
	uid, gid, err := e.userOf(ctx, c.ID, c.Config.User)
	if err != nil || uid == 0 {
		return ""
	}
	return fmt.Sprintf("%d:%d", uid, gid)
}

// change runs one of the scripts above as root, whose rights end at the container.
func (d *Docker) change(ctx context.Context, id, script string, in io.Reader, args ...string) error {
	said, bad := &firstBytes{limit: 4 << 10, full: func() {}}, &firstBytes{limit: 4 << 10, full: func() {}}
	code, err := d.Exec(ctx, id, core.ExecSpec{Cmd: append([]string{"/bin/sh", "-c", script, "sh"}, args...), Env: []string{"LC_ALL=C"}, User: "0", Stdin: in, Stdout: said, Stderr: bad})
	if err != nil {
		var known *core.Error
		var api *apiError
		if !errors.As(err, &known) && errors.As(err, &api) {
			return errNoWriteShell.With(err) // the engine could not start the shell
		}
		return err
	}
	reason := errors.New(strings.TrimSpace(bad.buf.String()))
	switch code {
	case 0:
		return nil
	case 3:
		return errNoFolder
	case 4:
		return errFileLinked(strings.TrimSpace(said.buf.String()))
	case 5:
		return errFileThere
	case 6:
		return errFileKind
	case 7:
		return errFileCut
	case 9:
		return errNoFile
	case 10:
		return errFileFull
	case 126, 127:
		return errNoWriteShell.With(reason)
	}
	switch low := strings.ToLower(bad.buf.String()); {
	case strings.Contains(low, "read-only file system"):
		return errFileRight.With(reason)
	case strings.Contains(low, "no space left"), strings.Contains(low, "quota"):
		return errFileFull.With(reason)
	case strings.Contains(low, "not found"):
		return errNoWriteShell.With(reason)
	}
	return errFileWrite.With(reason)
}
