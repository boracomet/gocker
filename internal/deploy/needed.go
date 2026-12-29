package deploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/core"
)

// A repository can hold several apps, and most pushes change only one of them. So a version that comes by itself is
// made only when something changed in the part of the code its app is built from. A person who asks always gets one.

var errNotNeeded = errors.New("this new code changes nothing for the app")

// skipWords in a commit ask everything that works by itself to leave it alone. GitHub and others know them too.
var skipWords = []string{"[skip ci]", "[ci skip]", "[no ci]"}

// excused ends a version whose commit asks for that. The commit before it must have been served: when several arrive at
// once, only the last one is seen, and the others may matter.
func (r *rollout) excused(ctx context.Context, c core.Commit) error {
	message := strings.ToLower(c.Message)
	if !automatic(r.d.Trigger) || c.Parent == "" || !slices.ContainsFunc(skipWords, func(w string) bool { return strings.Contains(message, w) }) {
		return nil
	}
	served, err := r.s.st.Served(ctx, r.app.ID, c.Parent)
	if err != nil || !served {
		return err
	}
	r.say(core.T("The commit says that it needs no new version ([skip ci]). What is live stays. To publish it anyway, press “Publish newest code”.",
		"Commit, yeni bir sürüm gerekmediğini söylüyor ([skip ci]). Yayındaki sürüm kalıyor. Yine de yayınlamak için “En yeni kodu yayınla” düğmesine basın."))
	return errNotNeeded
}

// needed ends a version that would be built from the same code as the one before it.
func (r *rollout) needed(ctx context.Context, dir string) error {
	mark, err := r.codeMark(ctx, dir)
	if err != nil || mark == "" {
		return err
	}
	if automatic(r.d.Trigger) {
		before, err := r.s.st.StandingCodeMark(ctx, r.app.ID)
		if err != nil {
			return err
		}
		if before == mark {
			r.say(core.T("Nothing changed in the part of the code this app is built from, so no new version is needed. What is live stays.",
				"Bu uygulamanın hazırlandığı kod bölümünde hiçbir şey değişmedi, bu yüzden yeni bir sürüm gerekmiyor. Yayındaki sürüm kalıyor."))
			return errNotNeeded
		}
	}
	return r.s.st.SetCodeMark(ctx, r.d.ID, mark)
}

// codeMark sums up what the app is built from, "" when that is the whole repository: then every push is about it.
func (r *rollout) codeMark(ctx context.Context, dir string) (string, error) {
	base, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	sees := base // the folder that is handed to the build
	if r.app.Driver != core.DriverCompose {
		if sees, _, err = build.Find(ctx, dir, r.app); err != nil {
			return "", ctx.Err() // the build says it better
		}
	}
	parts := []string{sees}
	if also := r.app.Watch.List(); len(also) > 0 {
		// The files at its top belong to all: the lock file, the settings of the workspace.
		if parts, err = filesIn(sees); err != nil {
			return "", err
		}
		if r.app.RootDir != "" {
			also = append(also, r.app.RootDir)
		}
		for _, file := range []string{r.app.Dockerfile, r.app.Compose.File} {
			if file != "" {
				also = append(also, path.Join(r.app.RootDir, file))
			}
		}
		for _, name := range also {
			full, err := filepath.EvalSymlinks(filepath.Join(base, filepath.FromSlash(name)))
			back, rerr := filepath.Rel(base, full)
			switch {
			case err == nil && rerr == nil && filepath.IsLocal(back):
				parts = append(parts, full)
			case slices.Contains(r.app.Watch.List(), name):
				r.say(core.Tf("The code has no %s. Its name stands in the settings of this app, among what it is built from.", "Kodda %s yok. Adı bu uygulamanın ayarlarında, hazırlandığı yerler arasında yazıyor.", name))
			}
		}
	} else if sees == base {
		if r.app.RootDir != "" {
			r.say(core.T("This app can use everything in the repository, so every push publishes it again. To change that, name in its settings the folders it needs besides its own.",
				"Bu uygulama depodaki her şeyi kullanabiliyor, bu yüzden her yeni kodda yeniden yayınlanıyor. Bunu değiştirmek için ayarlarında, kendi klasörü dışında gereken klasörleri yazın."))
		}
		return "", nil
	}
	sum := sha256.New()
	a := r.app
	fmt.Fprintf(sum, "%q %d", []string{a.RootDir, a.BuildMethod, a.Dockerfile, a.BuildCmd, a.RunCmd, a.BeforeCmd, a.Compose.File, a.Compose.Service}, a.Port)
	slices.Sort(parts)
	for _, p := range slices.Compact(parts) {
		if err := addTree(ctx, sum, base, p); err != nil {
			return "", err
		}
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// filesIn lists the files that lie directly in a folder.
func filesIn(dir string) (out []string, err error) {
	all, err := os.ReadDir(dir)
	for _, e := range all {
		if !e.IsDir() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, err
}

// addTree adds names, kinds and contents of everything at and below from. Links count with where they lead.
func addTree(ctx context.Context, sum io.Writer, base, from string) error {
	return filepath.WalkDir(from, func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		info, err := e.Info()
		if err != nil || e.IsDir() {
			return err
		}
		rel, err := filepath.Rel(base, name)
		if err != nil {
			return err
		}
		fmt.Fprintf(sum, "\n%q %v %v %d\n", filepath.ToSlash(rel), info.Mode().Type(), info.Mode()&0o100 != 0, info.Size())
		if info.Mode()&fs.ModeSymlink != 0 {
			to, err := os.Readlink(name)
			fmt.Fprintf(sum, "%q", to)
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(sum, f)
		return err
	})
}
