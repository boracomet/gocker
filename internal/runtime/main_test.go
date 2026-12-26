package runtime

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// The test program runs itself again as a small app, as "docker build" or as the static web server,
// so the tests need no other programs and work on every system.
func TestMain(m *testing.M) {
	if RunHelper() {
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "helper" {
		helperApp(os.Args[2:])
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "build" {
		fakeDockerCLI()
		return
	}
	os.Exit(m.Run())
}

func helperApp(args []string) {
	switch args[0] {
	case "serve": // answers with its environment; ends by itself on /crash
		fmt.Println("serving on", os.Getenv("PORT"))
		_ = http.ListenAndServe(os.Getenv("HOST")+":"+os.Getenv("PORT"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/crash" {
				os.Exit(7)
			}
			for _, kv := range os.Environ() {
				fmt.Fprintln(w, kv)
			}
		}))
	case "parent": // starts a child that would live on
		c := exec.Command(os.Args[0], "helper", "sleep")
		if err := c.Start(); err != nil {
			os.Exit(1)
		}
		fmt.Println("child", c.Process.Pid)
		_ = c.Wait()
	case "session", "daemon": // a child that leaves the group; the daemon's first program does not wait for it
		c := exec.Command(os.Args[0], "helper", "sleep")
		ownSession(c)
		if err := c.Start(); err != nil {
			os.Exit(1)
		}
		fmt.Println("child", c.Process.Pid)
		if args[0] == "session" {
			_ = c.Wait()
		}
	case "child-deaf", "child-sleep":
		fmt.Println("child", os.Getpid())
		helperApp([]string{strings.TrimPrefix(args[0], "child-")})
	case "sleep":
		fmt.Println("ready")
		time.Sleep(time.Minute)
	case "save": // needs a moment after the polite request
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, syscall.SIGTERM, os.Interrupt)
		fmt.Println("ready")
		<-stop
		time.Sleep(300 * time.Millisecond)
		fmt.Println("saved")
	case "protect":
		if err := errors.Join(os.MkdirAll("mod/cache", 0o700), os.WriteFile("mod/cache/f", nil, 0o400), os.Chmod("mod/cache", 0o500), os.Chmod("mod", 0o500)); err != nil {
			os.Exit(1)
		}
	case "deaf": // ignores the polite request
		signal.Ignore(syscall.SIGTERM, os.Interrupt)
		fmt.Println("ready")
		time.Sleep(time.Minute)
	case "exit":
		fmt.Println("bye")
		os.Exit(3)
	case "make": // a build step: writes what it saw
		cwd, _ := os.Getwd()
		out := strings.Join(os.Environ(), "\n") + "\ncwd=" + filepath.Base(cwd)
		if err := os.WriteFile("built.txt", []byte(out), 0o600); err != nil {
			os.Exit(1)
		}
		fmt.Println("\x1b[32mbuilding\x1b[0m 1%\rbuilding 100%")
	}
}

// self is the command line that runs helperApp.
func self(mode string) string {
	if goruntime.GOOS == "windows" {
		return `"` + os.Args[0] + `" helper ` + mode
	}
	return "'" + os.Args[0] + "' helper " + mode
}

// eventually waits for something another program does.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting until %s", what)
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	var e *core.Error
	if !errors.As(err, &e) || e.Code != code {
		t.Errorf("got error %v, want %s", err, code)
	}
	if e != nil && (e.Message.EN == "" || e.Message.TR == "") {
		t.Errorf("%s is not written in both languages", e.Code)
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type entry struct {
	name, body, link string
	kind             byte
}

func makeTar(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range entries {
		if e.kind == 0 {
			e.kind = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: e.kind, Linkname: e.link, Mode: 0o644, Size: int64(len(e.body)), Uid: 70, Gid: 71}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(w, e.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// listTar returns "name=content" for files, "name->target" for links and "name/" for folders, sorted.
func listTar(t *testing.T, r io.Reader) []string {
	t.Helper()
	var out []string
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			slices.Sort(out)
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		switch h.Typeflag {
		case tar.TypeSymlink, tar.TypeLink:
			out = append(out, h.Name+"->"+h.Linkname)
		case tar.TypeDir:
			out = append(out, h.Name)
		default:
			out = append(out, h.Name+"="+string(body))
		}
	}
}

func reachable(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err == nil {
		c.Close()
	}
	return err == nil
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	// A connection that is kept would lead to where the app was before its network changed.
	c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := c.Get(url)
	if err != nil {
		return 0, ""
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}
