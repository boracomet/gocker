package runtime

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	maxFiles    = 2000
	maxFileList = 1 << 20
)

// listScript prints a folder. No name can contain what ends an entry: two slashes and a new line.
const listScript = `[ -d "$1" ] || exit 3
exec find "$1/" -mindepth 1 -maxdepth 1 -exec stat -c '%f %s %Y %n//' {} +`

var (
	errNoFolder = core.Bad("path", "not_a_folder", core.T("This folder does not exist in the container.", "Konteynerde böyle bir klasör yok."))
	errNoFile   = core.Bad("path", "no_file", core.T("This file does not exist in the container.", "Konteynerde böyle bir dosya yok."))
	errNoList   = core.Conflict("no_shell", core.T(
		"The files cannot be listed: this image leaves out the programs for it, as very small images do. A file whose path you know can still be downloaded.",
		"Dosyalar listelenemiyor: çok küçük imajlarda olduğu gibi bu imajda da gereken programlar yok. Yolunu bildiğiniz bir dosyayı yine de indirebilirsiniz."))
	errOddFile = core.Bad("path", "not_a_file", core.T("This is neither a file nor a folder.", "Bu ne bir dosya ne de bir klasör."))
)

// Files implements core.Filer.
func (d *Docker) Files(ctx context.Context, id, dir string) ([]core.File, bool, error) {
	out := &firstBytes{limit: maxFileList}
	limited, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out.full = cancel
	// As root, like the download: otherwise folders would look empty that are not.
	code, err := d.Exec(limited, id, core.ExecSpec{Cmd: []string{"/bin/sh", "-c", listScript, "sh", dir}, User: "0", Stdout: out})
	more := out.over
	switch {
	case ctx.Err() != nil:
		return nil, false, context.Cause(ctx)
	case more: // we ended it ourselves
	case err != nil:
		var known *core.Error
		if !errors.As(err, &known) && limited.Err() == nil {
			err = errNoList.With(err) // the engine could not start the shell
		}
		return nil, false, err
	case code == 3:
		return nil, false, errNoFolder
	case code != 0 && out.buf.Len() == 0:
		return nil, false, errNoList
	}
	list := readFiles(out.buf.String())
	slices.SortFunc(list, func(a, b core.File) int {
		if x, y := a.Kind == core.FileFolder, b.Kind == core.FileFolder; x != y {
			if x {
				return -1
			}
			return 1
		}
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(list) > maxFiles {
		list, more = list[:maxFiles], true
	}
	return list, more, nil
}

// readFiles takes apart what listScript printed. An entry that was cut off is left out.
func readFiles(s string) []core.File {
	list := []core.File{}
	for {
		entry, rest, ok := strings.Cut(s, "//\n")
		if !ok {
			return list
		}
		s = rest
		f := strings.SplitN(entry, " ", 4)
		if len(f) != 4 {
			continue
		}
		mode, err1 := strconv.ParseUint(f[0], 16, 32)
		size, err2 := strconv.ParseInt(f[1], 10, 64)
		at, err3 := strconv.ParseInt(f[2], 10, 64)
		if err := errors.Join(err1, err2, err3); err != nil {
			continue
		}
		list = append(list, core.File{Name: path.Base(f[3]), Kind: unixKind(mode), Size: size, ChangedAt: at * 1000})
	}
}

func unixKind(mode uint64) string {
	switch mode & 0o170000 {
	case 0o040000:
		return core.FileFolder
	case 0o100000:
		return core.FileFile
	case 0o120000:
		return core.FileLink
	}
	return core.FileOther
}

// firstBytes keeps the beginning of an output and calls full when there is more.
type firstBytes struct {
	buf   bytes.Buffer
	limit int
	over  bool
	full  func()
}

func (f *firstBytes) Write(p []byte) (int, error) {
	if room := f.limit - f.buf.Len(); len(p) > room {
		f.buf.Write(p[:room])
		if !f.over {
			f.over = true
			f.full()
		}
	} else {
		f.buf.Write(p)
	}
	return len(p), nil
}

type pathStat struct {
	Name       string      `json:"name"`
	Size       int64       `json:"size"`
	Mode       os.FileMode `json:"mode"`
	Mtime      time.Time   `json:"mtime"`
	LinkTarget string      `json:"linkTarget"`
}

func (e *engine) stat(ctx context.Context, id, name string) (s pathStat, err error) {
	ctx, cancel := context.WithTimeout(ctx, e.quick)
	defer cancel()
	res, err := e.do(ctx, http.MethodHead, "/containers/"+id+"/archive", url.Values{"path": {name}}, nil, "")
	if err != nil {
		return s, err
	}
	defer res.Body.Close()
	raw, err := base64.StdEncoding.DecodeString(res.Header.Get("X-Docker-Container-Path-Stat"))
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	return s, err
}

// ReadFile implements core.Filer.
func (d *Docker) ReadFile(ctx context.Context, id, name string) (f core.File, _ io.ReadCloser, err error) {
	e, c, err := d.owned(ctx, id)
	if err != nil {
		return f, nil, err
	}
	fail := func(err error) (core.File, io.ReadCloser, error) {
		if hasStatus(err, http.StatusNotFound) {
			return f, nil, errNoFile.With(err)
		}
		return f, nil, d.engineError(err)
	}
	st, err := e.stat(ctx, c.ID, name)
	if err == nil && st.Mode&os.ModeSymlink != 0 && path.IsAbs(st.LinkTarget) { // the engine has followed it, inside the container
		name = st.LinkTarget
		st, err = e.stat(ctx, c.ID, name)
	}
	if err != nil {
		return fail(err)
	}
	f = core.File{Name: path.Base(name), Size: st.Size, ChangedAt: st.Mtime.UnixMilli()}
	switch {
	case st.Mode.IsDir():
		f.Kind, f.Size = core.FileFolder, 0
	case st.Mode.IsRegular():
		f.Kind = core.FileFile
	default:
		return f, nil, errOddFile
	}
	res, err := e.do(ctx, http.MethodGet, "/containers/"+c.ID+"/archive", url.Values{"path": {name}}, nil, "")
	if err != nil {
		return fail(err)
	}
	if f.Kind == core.FileFolder {
		return f, res.Body, nil
	}
	t := tar.NewReader(res.Body)
	h, err := t.Next()
	if err == nil && h.Typeflag != tar.TypeReg {
		err = fmt.Errorf("the engine sent an entry of the kind %q", h.Typeflag)
	}
	if err != nil {
		res.Body.Close()
		return f, nil, err
	}
	f.Size = h.Size // it may have grown
	return f, struct {
		io.Reader
		io.Closer
	}{t, res.Body}, nil
}
