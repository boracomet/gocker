package runtime

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/lazyre"
)

// Hidden first arguments that turn this program into a helper of the process driver.
const (
	staticCommand = "serve-static"  // a small web server for one folder
	breakCommand  = "console-break" // asks a Windows program to stop
)

// RunHelper must be the first thing main does. When this program was started by the process driver as a helper,
// for example to serve a folder of web pages, it does that and returns true once it is finished; otherwise it
// returns false at once.
func RunHelper() bool {
	if len(os.Args) != 3 {
		return false
	}
	var err error
	switch os.Args[1] {
	case staticCommand:
		err = serveStatic(context.Background(), os.Args[2], "127.0.0.1:"+os.Getenv("PORT"))
	case breakCommand:
		err = sendBreak(os.Args[2])
	default:
		return false
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, os.Args[1]+":", err)
		os.Exit(1)
	}
	return true
}

func serveStatic(ctx context.Context, dir, addr string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	s := &http.Server{Addr: addr, Handler: newPages(root.FS(), dir), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10}
	stop := context.AfterFunc(ctx, func() { s.Close() })
	defer stop()
	if err := s.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// pages serves files, index.html for folders and page.html for /page. Files whose name starts with a dot stay
// hidden, and there are no folder listings.
type pages struct {
	fsys    fs.FS
	version string // of the release, part of every ETag
}

func newPages(fsys fs.FS, dir string) pages {
	h := fnv.New64a()
	_, _ = io.WriteString(h, dir)
	return pages{fsys, strconv.FormatUint(h.Sum64(), 36)}
}

func (p pages) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "405", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if !hiddenPath(name) {
		index := path.Join(name, "index.html")
		if name != "" && !strings.HasSuffix(r.URL.Path, "/") && p.has(index) {
			// Links on the page are relative to the folder, so the address needs its slash.
			http.Redirect(w, r, (&url.URL{Path: "/" + name + "/"}).String(), http.StatusFound)
			return
		}
		if p.send(w, r, name, 0) || p.send(w, r, index, 0) || (name != "" && p.send(w, r, name+".html", 0)) {
			return
		}
	}
	// Apps that live in one page handle every address themselves; sites with a 404.html want that instead.
	if p.send(w, r, "404.html", http.StatusNotFound) {
		return
	}
	if !hiddenPath(name) && path.Ext(name) == "" && p.send(w, r, "index.html", 0) {
		return
	}
	http.Error(w, "404", http.StatusNotFound)
}

func hiddenPath(name string) bool { return hiddenOn(name, goruntime.GOOS == "windows") }

func hiddenOn(name string, windows bool) bool {
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") && part != ".well-known" {
			return true
		}
		if windows && otherName.MatchString(part) {
			return true
		}
	}
	return false
}

// otherName finds the further names Windows has for one file: ".env" is also "ENV~1", ".env::$DATA" or "x\..\.env".
var otherName = lazyre.New(`~[0-9]|[:\\]|[. ]$`)

func (p pages) has(name string) bool {
	st, err := fs.Stat(p.fsys, name)
	return err == nil && st.Mode().IsRegular()
}

func (p pages) send(w http.ResponseWriter, r *http.Request, name string, status int) bool {
	if !fs.ValidPath(name) {
		return false
	}
	f, err := p.fsys.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	seeker, ok := f.(io.ReadSeeker)
	if err != nil || !ok || !st.Mode().IsRegular() {
		return false
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if status != 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.Copy(w, seeker)
		return true
	}
	w.Header().Set("Cache-Control", "no-cache") // browsers ask again, and get a short "unchanged"
	// No date: after a way back to an earlier version its files are older than what the browser has, and it would
	// be told that nothing has changed.
	w.Header().Set("ETag", fmt.Sprintf(`"%s-%x-%x"`, p.version, st.Size(), st.ModTime().UnixNano()))
	http.ServeContent(w, r, name, time.Time{}, seeker)
	return true
}
