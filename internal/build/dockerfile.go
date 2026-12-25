package build

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	nginxImage = "nginxinc/nginx-unprivileged:1-alpine"
	alpine     = "alpine:3.23"

	// Apps run as this user. The number is written out, so the driver can give new storage to it.
	appUser = "10001:10001"
	// /app and /data belong to the app, so it can write next to its code and into storage mounted at /data.
	appFolders = "mkdir -p /app /data && chown " + appUser + " /app /data"
	addUser    = "useradd --uid 10001 --home-dir /app --no-create-home --shell /usr/sbin/nologin gocker && " + appFolders
	addUserAlp = "adduser -D -H -h /app -u 10001 gocker && " + appFolders
)

// written is how every Dockerfile of ours begins.
const written = "# Written by Gocker for "

// IsOurs tells whether Gocker wrote a Dockerfile.
func IsOurs(dockerfile string) bool { return strings.HasPrefix(dockerfile, written) }

var argName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// Dockerfile writes a Dockerfile for the plan. The app's own commands and port win over the detected ones.
// buildArgs are names of variables the build command may read; their values never appear in the file.
func (p Plan) Dockerfile(app core.App, buildArgs ...string) (string, error) {
	if err := CheckCommand("buildCmd", app.BuildCmd); err != nil {
		return "", err
	}
	if err := CheckCommand("runCmd", app.RunCmd); err != nil {
		return "", err
	}
	if app.Port < 0 || app.Port > 65535 {
		return "", core.Bad("port", "bad_port", core.T("The port must be a number between 1 and 65535.", "Port 1 ile 65535 arasında bir sayı olmalı."))
	}
	if p.recipe.image == "" {
		return "", core.Bad("buildMethod", "unknown_language", core.T(
			"We could not tell which language this project uses. Add a Dockerfile to the repository, or choose the folder your app is in.",
			"Bu projenin hangi dille yazıldığını anlayamadık. Depoya bir Dockerfile ekleyin ya da uygulamanızın bulunduğu klasörü seçin."))
	}
	build, run, port := p.build, p.run, p.Port
	if app.BuildCmd != "" {
		build = app.BuildCmd
	}
	if app.RunCmd != "" {
		run = app.RunCmd
	}
	if app.Port != 0 {
		port = app.Port
	}
	pages := run == "" && p.StaticDir != ""
	if run == "" && !pages {
		return "", core.Bad("runCmd", "no_run_command", core.T(
			"We do not know how to start this app. Enter its start command in the app's settings.",
			"Bu uygulamanın nasıl başlatılacağını bilmiyoruz. Uygulamanın ayarlarına başlatma komutunu yazın."))
	}

	var w writer
	w.line("%s%s", written, p.Label)
	if p.recipe.base != "" {
		p.buildStage(&w, build, app.BuildCmd != "" && app.BuildCmd != p.build, buildArgs)
	}
	if pages || p.Lang == "static" {
		p.pagesStage(&w, port, run)
	} else {
		p.finalStage(&w, port, run)
	}
	return w.String(), nil
}

var argLine = lazyre.New(`(?im)^[ \t]*ARG[ \t]+(.+)$`)

// DeclaredArgs returns the names a Dockerfile takes as build arguments.
func DeclaredArgs(dockerfile string) []string {
	var out []string
	for _, m := range argLine.FindAllStringSubmatch(dockerfile, -1) {
		for _, f := range strings.Fields(m[1]) {
			if name, _, _ := strings.Cut(f, "="); argName.MatchString(name) && !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// WithSecrets returns the plan with secrets for its build. Every command that installs or builds finds them as
// variables; Docker shows them only while that command runs and writes them nowhere. mark is a word that changes
// together with the secrets: without it Docker would take the result of a step that ran with the old ones.
func (p Plan) WithSecrets(mark string, names ...string) Plan {
	p.mark, p.secrets = "", nil
	for _, n := range names {
		if argName.MatchString(n) && !slices.Contains(p.secrets, n) {
			p.secrets = append(p.secrets, n)
		}
	}
	slices.Sort(p.secrets)
	if markWord.MatchString(mark) {
		p.mark = mark
	}
	return p
}

var markWord = lazyre.New(`^[0-9a-f]{1,64}$`)

// secretRun returns what stands between RUN and a command that may use the secrets, and what the command starts with.
// They are read from files, because giving them as variables right away needs a newer Docker.
func (p Plan) secretRun() (mounts, start string) {
	if len(p.secrets) == 0 {
		return "", ""
	}
	if p.mark != "" {
		start = ": " + p.mark + "; "
	}
	start += "export"
	for _, n := range p.secrets {
		mounts += "--mount=type=secret,id=" + n + ",mode=0444 " // also when the build image has a user of its own
		start += fmt.Sprintf(` %s="$(cat /run/secrets/%s)"`, n, n)
	}
	return mounts, start + "; "
}

// UsesSecret tells whether a Dockerfile asks for a secret.
func UsesSecret(dockerfile, name string) bool {
	for _, m := range secretMount.FindAllString(dockerfile, -1) {
		for _, part := range strings.Split(m, ",") {
			if v, ok := strings.CutPrefix(strings.TrimPrefix(part, "--mount="), "id="); ok && strings.Trim(v, `"'`) == name {
				return true
			}
		}
	}
	return false
}

var secretMount = lazyre.New(`--mount=\S*type=secret\S*`)

type writer struct{ strings.Builder }

func (w *writer) line(format string, args ...any) {
	fmt.Fprintf(w, format, args...)
	w.WriteByte('\n')
}

func (w *writer) runs(lines []string) {
	for _, l := range lines {
		w.line("RUN %s", l)
	}
}

func (w *writer) env(kv ...string) {
	if len(kv) > 0 {
		w.line("ENV %s", strings.Join(kv, " "))
	}
}

func (p Plan) buildStage(w *writer, build string, custom bool, buildArgs []string) {
	r := p.recipe
	w.line("FROM %s AS build", r.base)
	w.line("WORKDIR /app")
	w.env(r.baseEnv...)
	if r.jdk != "" { // Gradle looks for JDKs in this folder
		w.line("COPY --from=%s /opt/java/openjdk /usr/lib/jvm/extra", r.jdk)
	}
	if r.golang != "" {
		w.line("COPY --from=%s /usr/local/go /usr/local/go", r.golang)
		w.line("ENV PATH=/usr/local/go/bin:$PATH")
	}
	w.runs(r.prepare)
	mounts, start := p.secretRun()
	runs := func(lines []string) {
		for _, l := range lines {
			w.line("RUN %s", mounts+start+l)
		}
	}
	if len(r.manifests) > 0 {
		files := slices.Clone(r.manifests)
		for _, m := range r.manifests { // COPY takes a folder apart when it is named together with files
			if strings.HasSuffix(m, "/") {
				w.line("COPY %s", jsonList(m, "./"+m))
				files = slices.DeleteFunc(files, func(f string) bool { return f == m })
			}
		}
		w.line("COPY %s", jsonList(append(files, "./")...))
		runs(r.install)
		w.line("COPY . .")
	} else {
		w.line("COPY . .")
		runs(r.install)
	}
	runs(r.copied)
	args := slices.Clone(buildArgs)
	slices.Sort(args) // a stable order keeps the build cache valid
	for _, a := range slices.Compact(args) {
		if argName.MatchString(a) {
			w.line("ARG %s", a)
		}
	}
	if p.dir != "" { // packages were installed for the whole workspace, the rest happens in the app's folder
		w.line("WORKDIR /app/%s", p.dir)
	}
	if build != "" {
		w.line("RUN %s", mounts+shellForm(start+build))
	}
	if !custom {
		runs(r.finish)
	}
	w.line("")
}

func (p Plan) finalStage(w *writer, port int, run string) {
	r := p.recipe
	w.line("FROM %s", r.image)
	env := slices.Clone(r.env)
	if port != 0 {
		env = append(env, "PORT="+strconv.Itoa(port))
	}
	w.env(append(env, "HOST=0.0.0.0")...)
	w.runs(r.setup)
	w.line("WORKDIR /app")
	w.line("COPY --from=build --chown=%s /app /app", appUser)
	if p.dir != "" {
		w.line("WORKDIR /app/%s", p.dir)
	}
	w.line("USER %s", appUser)
	if port != 0 {
		w.line("EXPOSE %d", port)
	}
	w.line("CMD %s", shellForm(run))
}

// pagesStage serves a folder with nginx, which needs only a few megabytes of memory.
func (p Plan) pagesStage(w *writer, port int, run string) {
	if port == 0 {
		port = 8080
	}
	fallback := "=404"
	if p.recipe.spa {
		fallback = "/index.html"
	}
	conf := []string{
		"server {",
		"  listen " + strconv.Itoa(port) + ";",
		"  root /usr/share/nginx/html;",
		"  index index.html;",
		"  error_page 404 /404.html;",
		"  absolute_redirect off;", // the visitor's address is the proxy's, not this port
		"  server_tokens off;",
		"  gzip on;",
		"  gzip_types text/css text/plain application/javascript text/javascript application/json image/svg+xml application/manifest+json;",
		`  location ~ /\.(?!well-known) { return 404; }`,
		// Links on the page of a folder are relative to it, so its address needs the slash. A folder without a
		// page of its own is not looked at: Next.js writes blog.html next to a folder named blog.
		"  if (-f $request_filename/index.html) { rewrite ^(.*[^/])$ $1/ redirect; }",
		"  location / { try_files $uri $uri.html $uri/index.html " + fallback + "; }",
		"}",
	}
	w.line("FROM %s", nginxImage)
	w.line("ENV PORT=%d", port)
	w.line("USER root")
	w.line(`RUN rm -rf /usr/share/nginx/html/* && printf '%%s\n' '%s' > /etc/nginx/conf.d/default.conf`, strings.Join(conf, `' '`))
	if p.recipe.base != "" {
		dir := path.Join("/app", p.dir, p.StaticDir)
		w.line("COPY %s", "--from=build "+jsonList(dir+"/", "/usr/share/nginx/html/"))
	} else {
		dir := "./"
		if p.StaticDir != "." {
			dir = p.StaticDir + "/"
		}
		w.line("COPY %s", jsonList(dir, "/usr/share/nginx/html/"))
	}
	w.line("USER 101:101")
	w.line("EXPOSE %d", port)
	if run != "" {
		w.line("CMD %s", shellForm(run))
	}
}
