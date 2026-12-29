package runtime

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/build"
	"github.com/boracomet/gocker/internal/core"
)

// dockerfileName is where the build finds its Dockerfile. A file of that name in the source is left out,
// so the two can never be mixed up.
const dockerfileName = ".gocker.Dockerfile"

// Build makes an image from a source folder: with the project's own Dockerfile, or with one written for its language.
func (d *Docker) Build(ctx context.Context, r core.BuildRequest, log io.Writer) (string, error) {
	if !idPattern.MatchString(r.App.ID) || !idPattern.MatchString(r.DeploymentID) || !slugPattern.MatchString(r.App.Slug) || r.Number < 1 {
		return "", errBuildFailed.With(errInvalidSpec)
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return "", err
	}
	dir, plan, err := build.Find(ctx, r.Dir, r.App)
	if err != nil {
		return "", err
	}
	names := buildArgNames(r.Env)
	plan = plan.WithSecrets(r.SecretsMark, slices.Collect(maps.Keys(r.Secrets))...)
	dockerfile, skip, err := chooseDockerfile(dir, plan, r.App, names, log)
	if err != nil {
		return "", err
	}
	secrets := usedSecrets(dockerfile, r.Secrets, log)
	// Only what the Dockerfile asks for is passed on.
	declared := build.DeclaredArgs(dockerfile)
	args := map[string]string{}
	for _, n := range names {
		if slices.Contains(declared, n) {
			args[n] = r.Env[n]
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()

	job := buildJob{
		// The random part keeps other people of this engine from guessing the image of an app.
		tag:    imagePrefix + r.App.Slug + ":" + strconv.Itoa(r.Number) + "-" + core.NewSecret(10),
		labels: labels{labelImagePanel: panel, labelImageApp: r.App.ID, labelImageDeployment: r.DeploymentID},
		args:   args,
		logins: d.logins(ctx),

		secrets: secrets,
	}
	docker, host := "", e.host
	if !e.podman { // Podman builds modern Dockerfiles through the API
		docker = d.cli(ctx)
	}
	if docker != "" && host == farHost {
		var end func()
		if host, end, err = bridge(ctx, e.dial); err != nil {
			docker = "" // the engine's own builder still works
		} else {
			defer end()
		}
	}
	if docker == "" && len(secrets) > 0 { // never fall back to a way that leaves them in the image
		return "", errSecretsNeedBuildKit
	}
	stages := findStages(dockerfile, args)
	d.refreshBases(ctx, stages, log)
	if docker == "" {
		dockerfile = markStages(dockerfile, stages, panel)
		defer d.pruneStages(ctx, e, panel)
	}
	pr, pw := io.Pipe()
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		pw.CloseWithError(writeContext(ctx, pw, root, dockerfile, skip))
	}()
	said := &limitWatch{Writer: log}
	if docker != "" {
		err = buildWithCLI(ctx, docker, host, job, pr, said)
	} else {
		err = e.build(ctx, job, pr, said)
	}
	pr.Close() // ends the sender when the build stopped early
	<-sent
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return "", ctx.Err()
	case needsBuildKit(err):
		return "", errNeedsBuildKit.With(err)
	case said.limited(err):
		return "", errPullLimit.With(err)
	default:
		if known := d.engineError(err); known != err {
			return "", known
		}
		return "", errBuildFailed.With(err)
	}
	i, err := e.image(ctx, job.tag)
	if err != nil {
		return "", errBuildFailed.With(err)
	}
	i.tellAboutData(log)
	return job.tag, nil
}

// chooseDockerfile returns the Dockerfile to use and which files stay out of the build.
func chooseDockerfile(dir string, plan build.Plan, app core.App, args []string, log io.Writer) (string, skipFunc, error) {
	own := app.BuildMethod == core.BuildDockerfile
	name := app.Dockerfile
	if !own && plan.HasDockerfile && app.BuildCmd == "" { // somebody already knows how to build this
		own, name = true, ""
	}
	ignore, err := readIgnore(dir)
	if err != nil {
		return "", nil, err
	}
	if own {
		text, err := build.ReadDockerfile(dir, name)
		if err != nil {
			return "", nil, err
		}
		fmt.Fprintln(log, "Using the Dockerfile of the project.")
		return text, contextFilter(ignore, nil), nil
	}
	text, err := plan.Dockerfile(app, args...)
	if err != nil {
		return "", nil, err
	}
	fmt.Fprintln(log, "Detected "+plan.Label+".")
	// These hold programs for the machine they were made on; the build makes its own.
	return text, contextFilter(ignore, []string{"node_modules", ".venv", "venv"}), nil
}

func readIgnore(dir string) (ignoreList, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ignoreList{}, err
	}
	defer root.Close()
	st, err := root.Stat(".dockerignore")
	if err != nil || !st.Mode().IsRegular() || st.Size() > 256<<10 {
		return ignoreList{}, nil
	}
	raw, err := root.ReadFile(".dockerignore")
	return parseIgnore(string(raw)), err
}

func contextFilter(ignore ignoreList, folders []string) skipFunc {
	return func(rel string, dir bool) (bool, bool) {
		if isGit(rel) || rel == dockerfileName || (dir && slices.Contains(folders, rel)) {
			return true, false
		}
		return ignore.match(rel), ignore.negate
	}
}

func writeContext(ctx context.Context, w io.Writer, root *os.Root, dockerfile string, skip skipFunc) error {
	tw := tar.NewWriter(w)
	if err := tw.WriteHeader(&tar.Header{Name: dockerfileName, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(dockerfile))}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, dockerfile); err != nil {
		return err
	}
	if err := writeTree(ctx, tw, root, skip); err != nil {
		return err
	}
	return tw.Close()
}

type buildJob struct {
	tag    string
	labels labels
	args   map[string]string
	logins []Login

	secrets map[string]string // for BuildKit only
}

// usedSecrets returns those a Dockerfile asks for. Somebody who wrote his own is told what is missing in it.
func usedSecrets(dockerfile string, all map[string]string, log io.Writer) map[string]string {
	used := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if build.UsesSecret(dockerfile, k) {
			used[k] = all[k]
			continue
		}
		if build.IsOurs(dockerfile) { // plain pages: nothing is built
			continue
		}
		fmt.Fprintf(log, "The Dockerfile does not use the secret %s. Where a command needs it, write: RUN --mount=type=secret,id=%s %s=\"$(cat /run/secrets/%s)\" your-command\n", k, k, k, k)
	}
	return used
}

// build uses the engine's own builder.
func (e *engine) build(ctx context.Context, j buildJob, source io.Reader, log io.Writer) error {
	args, err := json.Marshal(j.args)
	if err != nil {
		return err
	}
	labels, err := json.Marshal(j.labels)
	if err != nil {
		return err
	}
	q := url.Values{
		"t": {j.tag}, "dockerfile": {dockerfileName}, "rm": {"1"}, "forcerm": {"1"},
		"buildargs": {string(args)}, "labels": {string(labels)},
	}
	res, err := e.send(ctx, http.MethodPost, "/build", q, source, "application/x-tar", buildLogins(j.logins))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return progress(res.Body, log)
}

func needsBuildKit(err error) bool {
	var a *apiError
	if !errors.As(err, &a) {
		return false
	}
	m := strings.ToLower(a.Message)
	return strings.Contains(m, "requires buildkit") || strings.Contains(m, "unknown flag: mount") || strings.Contains(m, "unknown flag: chmod") || strings.Contains(m, "unknown flag: link")
}

// buildWithCLI runs "docker build" with BuildKit. The source arrives on its standard input.
func buildWithCLI(ctx context.Context, docker, host string, j buildJob, source io.Reader, log io.Writer) error {
	conf, remove, err := cliConfig(j.logins)
	if err != nil {
		return err
	}
	defer remove()
	cmd := exec.Command(docker, cliArgs(j)...)
	cmd.Env = append(cliEnv(host, j.args), secretEnv(j.secrets)...)
	if conf != "" {
		cmd.Env = append(cmd.Env, "DOCKER_CONFIG="+conf) // the last one counts
	}
	cmd.Dir = filepath.Dir(docker) // not a folder where others can leave files
	cmd.Stdin = source
	return runToEnd(ctx, cmd, log)
}

// cliArgs holds the names of build variables only. Their values travel in the environment, because
// every user of the machine can read the arguments of a running program.
func cliArgs(j buildJob) []string {
	args := []string{"build", "--progress=plain", "--tag", j.tag, "--file", dockerfileName}
	for _, k := range slices.Sorted(maps.Keys(j.labels)) {
		args = append(args, "--label", k+"="+j.labels[k])
	}
	for _, k := range slices.Sorted(maps.Keys(j.args)) {
		args = append(args, "--build-arg", k)
	}
	for i, k := range slices.Sorted(maps.Keys(j.secrets)) {
		args = append(args, "--secret", "id="+k+",env="+secretVar(i))
	}
	return append(args, "-")
}

// secretVar is the variable in which the docker command finds a secret. It has a name of ours, because the names people
// choose could change how a program on the host works.
func secretVar(i int) string { return "BUILD_SECRET_" + strconv.Itoa(i) }

func secretEnv(secrets map[string]string) (env []string) {
	for i, k := range slices.Sorted(maps.Keys(secrets)) {
		env = append(env, secretVar(i)+"="+secrets[k])
	}
	return env
}

func cliEnv(host string, args map[string]string) []string {
	env := hostEnv()
	for _, k := range []string{"DOCKER_CONFIG", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	maps.Copy(env, args)
	env["DOCKER_HOST"] = host
	env["DOCKER_BUILDKIT"] = "1"
	env["BUILDX_BUILDER"] = "default"           // the engine we talk to, not a builder chosen elsewhere
	env["BUILDX_NO_DEFAULT_ATTESTATIONS"] = "1" // a plain image, without a record of how it was built
	env["BUILDKIT_PROGRESS"] = "plain"
	return envList(env)
}

// buildArgNames returns the variables a build may see. Names that would change how the docker command
// itself works are left out: whoever may edit an app's variables must not steer a program on the host.
func buildArgNames(env map[string]string) []string {
	var out []string
	for k := range env {
		if envPattern.MatchString(k) && !strings.ContainsAny(k, ".-") && !steersHost(k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func steersHost(name string) bool {
	name = strings.ToUpper(name)
	for _, p := range []string{"LD_", "DYLD_", "DOCKER_", "BUILDX_", "BUILDKIT_", "BUILDCTL_", "COMPOSE_", "GOCKER_", "OTEL_", "XDG_", "SSL_", "GIT_", "SSH_", "LC_", "MALLOC_"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	switch name {
	case "PATH", "PATHEXT", "HOME", "USER", "LOGNAME", "SHELL", "IFS", "ENV", "BASH_ENV", "TMPDIR", "TEMP", "TMP", "LANG", "PORT",
		"USERPROFILE", "APPDATA", "LOCALAPPDATA", "PROGRAMDATA", "PROGRAMFILES", "SYSTEMROOT", "SYSTEMDRIVE", "WINDIR", "COMSPEC", "HOMEDRIVE", "HOMEPATH",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "FTP_PROXY",
		"GODEBUG", "GOTRACEBACK", "GOGC", "GOMEMLIMIT", "GOMAXPROCS", "GOCOVERDIR", "GCONV_PATH", "LOCPATH", "HOSTALIASES", "RES_OPTIONS", "LOCALDOMAIN", "PASSWORD_STORE_DIR", "GNUPGHOME":
		return true
	}
	return false
}
