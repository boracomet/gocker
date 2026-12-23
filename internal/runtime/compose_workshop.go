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
	"os"
	"path"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/compose"
	"github.com/boracomet/gocker/internal/core"
)

// Docker Compose runs in a container of its own, next to the project: nobody has to install it, it is the same version
// on every machine, and a server only needs the engine it has anyway.
const (
	// cliImage holds the docker command with compose and buildx. Pinned to exact bytes (docker:28-cli).
	cliImage  = "docker@sha256:625d9431a9f54c5a2bc90f24f0e1c3d55b1349fd857dd85035f98c2c9acbdd4d"
	cliBinary = "/usr/local/bin/docker"
	workDir   = "/gocker" // our own files inside
	benchTime = 2 * time.Hour
	maxAnswer = 16 << 20 // of "compose config"
)

type workshop struct {
	d      *Docker
	e      *engine
	id     string
	mounts []mount
}

// socket is where the engine listens on its own machine.
func (d *Docker) socket(e *engine) string {
	if d.opts.Socket != nil {
		if s := d.opts.Socket(); s != "" {
			return s
		}
	}
	if s, ok := strings.CutPrefix(e.host, "unix://"); ok && goruntime.GOOS == "linux" {
		return s
	}
	return "/var/run/docker.sock" // Docker Desktop and the like: inside their small Linux
}

// openWorkshop starts the container. engine tells whether it may talk to the engine.
func (d *Docker) openWorkshop(ctx context.Context, e *engine, panel string, log io.Writer, mounts ...mount) (*workshop, error) {
	r := createRequest{
		Image: cliImage, Entrypoint: []string{"sleep"}, Cmd: []string{fmt.Sprint(int(benchTime.Seconds()))},
		Labels: panelLabels(panel, labels{labelHelper: "compose"}),
		HostConfig: hostConfig{
			PidsLimit: 1024, Init: new(true),
			SecurityOpt: []string{"no-new-privileges", "label=disable"}, // SELinux hides the socket otherwise
			Mounts:      append([]mount{{Type: "bind", Source: d.socket(e), Target: "/var/run/docker.sock"}}, mounts...),
		},
	}
	var info struct{ SecurityOptions []string }
	if err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
		return nil, d.engineError(err)
	}
	if slices.ContainsFunc(info.SecurityOptions, func(s string) bool { return strings.HasPrefix(s, "name=userns") }) {
		r.HostConfig.UsernsMode = "host"
	}
	name := "gocker-helper-" + core.NewSecret(8)
	id, err := e.create(ctx, name, r)
	if hasStatus(err, http.StatusNotFound) {
		fmt.Fprintln(log, "Downloading Docker's own tool for compose projects. This happens once.")
		if err := d.pullImage(ctx, e, cliImage, log); err != nil {
			return nil, err
		}
		id, err = e.create(ctx, name, r)
	}
	if err != nil {
		return nil, errWorkshop.With(d.engineError(err))
	}
	d.mu.Lock()
	d.helpers[id] = true
	d.mu.Unlock()
	w := &workshop{d: d, e: e, id: id}
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		w.close(ctx)
		return nil, errWorkshop.With(d.engineError(err))
	}
	return w, nil
}

func (w *workshop) close(ctx context.Context) { w.d.dropHelper(ctx, w.e, w.id) }

// note is a small file for the workshop.
type note struct {
	name string // below workDir
	text []byte
}

// put lays files into workDir. tree is a packed archive that is unpacked later, "" for none.
func (w *workshop) put(ctx context.Context, tree string, notes ...note) error {
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := func() error {
			dir := strings.TrimPrefix(workDir, "/")
			if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: dir + "/", Mode: 0o700}); err != nil {
				return err
			}
			for _, n := range notes {
				if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: dir + "/" + n.name, Mode: 0o600, Size: int64(len(n.text))}); err != nil {
					return err
				}
				if _, err := tw.Write(n.text); err != nil {
					return err
				}
			}
			if tree != "" {
				f, err := os.Open(tree)
				if err != nil {
					return err
				}
				defer f.Close()
				st, err := f.Stat()
				if err != nil {
					return err
				}
				if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: dir + "/tree.tar.gz", Mode: 0o600, Size: st.Size()}); err != nil {
					return err
				}
				if _, err := io.Copy(tw, f); err != nil {
					return err
				}
			}
			return tw.Close()
		}()
		pw.CloseWithError(err)
	}()
	defer pr.Close()
	return w.d.engineError(w.e.putArchive(ctx, w.id, "/", struct{ io.Reader }{pr}))
}

// exitError tells that a command in the workshop ended with a code of its own.
type exitError struct {
	what string
	code int
}

func (e *exitError) Error() string { return fmt.Sprintf("%s ended with %d", e.what, e.code) }

func (w *workshop) run(ctx context.Context, what string, env []string, out, log io.Writer, cmd ...string) error {
	code, err := w.d.Exec(ctx, w.id, core.ExecSpec{Cmd: cmd, Env: env, Stdout: out, Stderr: log})
	if err == nil && code != 0 {
		err = &exitError{what, code}
	}
	return err
}

// unpackScript lays the files of a version over what is there. Files that only the version before had go away; what
// the project itself has written since stays, with its owner. A container may have put a link where a folder belongs:
// it must not lead us somewhere else. The variables of the app follow those of the project's own .env, so they win.
const unpackScript = `set -e
umask 022
mkdir -p "$1"; cd "$1"
while IFS= read -r d; do if [ -L "$d" ] || { [ -e "$d" ] && [ ! -d "$d" ]; }; then rm -f "$d"; fi; done < ` + workDir + `/dirs
tar -xzf ` + workDir + `/tree.tar.gz -o --no-same-permissions
if [ -f .gocker-files ] && [ ! -L .gocker-files ]; then
  sort ` + workDir + `/files > ` + workDir + `/now
  sort .gocker-files | comm -23 - ` + workDir + `/now | while IFS= read -r f; do case "/$f/" in */../*|//*) ;; *) rm -f "./$f" 2>/dev/null || true;; esac; done
fi
rm -f .gocker-files; cp ` + workDir + `/files .gocker-files
cd "$2"
own="$3"
[ "$own" = yes ] || rm -f .env
{ if [ "$own" = yes ]; then cat .env; echo; fi; cat ` + workDir + `/env; } > ` + workDir + `/env.new
rm -f .env; cp ` + workDir + `/env.new .env; chmod 600 .env
`

// linkScript fails when one of the paths leads over a link: the engine would follow it out of the project.
const linkScript = `top=$1; shift
for p in "$@"; do q=$p; while [ "$q" != "$top" ] && [ -n "$q" ]; do if [ -L "$q" ]; then echo "$p"; exit 4; fi; q=${q%/*}; done; done`

// composeCommand is one call of compose.
func composeCommand(p *project, args ...string) []string {
	return append([]string{cliBinary, "compose", "--ansi", "never", "--progress", "plain", "-p", p.name, "--project-directory", p.root}, args...)
}

// envFile writes variables the way compose reads them, without any of them being taken for something else.
func envFile(env map[string]string) []byte {
	var b bytes.Buffer
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	double := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `\$`)
	for _, k := range keys {
		if v := env[k]; !strings.Contains(v, "'") && !strings.HasSuffix(v, `\`) {
			fmt.Fprintf(&b, "%s='%s'\n", k, v)
		} else {
			fmt.Fprintf(&b, "%s=\"%s\"\n", k, double.Replace(v))
		}
	}
	return b.Bytes()
}

// limited keeps the start of an answer and notices when there was more.
type limited struct {
	bytes.Buffer
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > maxAnswer {
		l.over = true
		return len(p), nil
	}
	return l.Buffer.Write(p)
}

// config asks compose what the project looks like with everything worked out.
func (w *workshop) config(ctx context.Context, p *project, log io.Writer) (*compose.File, error) {
	ask := func(more ...string) (*compose.File, error) {
		args := append([]string{"-f", p.file}, p.envArgs...)
		var out limited
		if err := w.run(ctx, "compose config", nil, &out, log, composeCommand(p, append(append(args, "config", "--format", "json"), more...)...)...); err != nil {
			if code := (*exitError)(nil); errors.As(err, &code) {
				return nil, errComposeFile.With(err)
			}
			return nil, err
		}
		if out.over {
			return nil, errComposeFile.With(errors.New("the answer is too long"))
		}
		f, err := compose.Parse(out.Bytes())
		var known *core.Error
		if err != nil && !errors.As(err, &known) {
			err = errComposeFile.With(err)
		}
		return f, err
	}
	f, err := ask()
	if err != nil || !p.kept || len(p.env) == 0 {
		return f, err
	}
	// The files of a project that existed before are not ours to change, and a service may read its .env by itself.
	raw, err := ask("--no-env-resolution", "--no-interpolate") // the first one alone does nothing before Compose 5
	if err != nil {
		return nil, err
	}
	f.Override(raw, path.Join(p.root, ".env"), p.env)
	return f, nil
}

// signIn lets the docker command in the workshop use the sign-ins for private images.
func (w *workshop) signIn(ctx context.Context) error {
	all := w.d.logins(ctx)
	if len(all) == 0 {
		return nil
	}
	auths := map[string]any{}
	for _, l := range all {
		auths[l.server()] = map[string]string{"auth": base64.StdEncoding.EncodeToString([]byte(l.Username + ":" + l.Password))}
	}
	raw, err := json.Marshal(map[string]any{"auths": auths})
	if err != nil {
		return err
	}
	return w.put(ctx, "", note{"config.json", raw})
}
