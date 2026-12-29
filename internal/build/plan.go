// Package build recognises the language of a project and knows how to build and run it:
// as a Dockerfile for the docker driver, or as plain commands for the process driver.
package build

import (
	"context"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// Plan is what Detect found out about a project.
type Plan struct {
	Lang          string      // "go", "node", … ; "dockerfile" when only a Dockerfile was found; "" when nothing was recognised
	Label         string      // for people: "Node.js (Next.js)"
	Port          int         // port the app most likely listens on; 0 = not known
	BuildCmd      string      // empty when the project has its own Dockerfile
	RunCmd        string      // empty for web pages without a program and for projects with their own Dockerfile
	HasDockerfile bool        // a file named Dockerfile is at the top of the folder
	StaticDir     string      // folder with finished web pages, when the app is only pages; "." = the project itself
	Notes         []core.Text // things the person should know

	build, run string // the commands inside a container
	dir        string // folder of the app when more than that is sent to the build, "" = the same
	recipe     recipe
	host       func(goos string) (build, run string)

	secrets []string // see WithSecrets
	mark    string
}

// recipe holds what differs between languages in a generated Dockerfile. Every value is written by
// this package or checked against a strict pattern; what people type goes through shellForm.
type recipe struct {
	base      string   // image of the build stage
	baseEnv   []string // KEY=value
	jdk       string   // image with one more JDK for the build stage
	golang    string   // image with the Go tools, for a build stage of another language that needs them too
	prepare   []string // shell lines before anything is copied, e.g. system packages
	manifests []string // copied first, so that installing is cached until one of them changes; empty = copy everything first
	install   []string // shell lines
	copied    []string // shell lines once the whole source is there
	finish    []string // shell lines after our own build command, to keep the image small

	image string   // image of the final stage
	setup []string // shell lines run as root in the final stage
	env   []string // KEY=value
	spa   bool     // pages: unknown addresses open index.html
}

// detectors run in this order; the first that recognises the project wins. Languages that often carry a
// package.json just for their styles come before Node.
var detectors = []func(source) (Plan, bool){
	detectGo, detectRust, detectPHP, detectRuby, detectPython, detectJava, detectDotnet, detectDeno, detectNode, detectStatic,
}

// Detect looks at the files in dir. An unknown project is not an error: Lang is "" and Notes say what to do.
func Detect(dir string) (Plan, error) {
	return detectDir(dir, newWorkspaceSearch(context.Background()))
}

func detectDir(dir string, w *workspaceSearch) (Plan, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return Plan{}, err
	}
	defer root.Close()
	return detect(newSource(root), w)
}

func detect(s source, w *workspaceSearch) (Plan, error) {
	s.workspace = w
	var p Plan
	for _, d := range detectors {
		if !w.spend(0) {
			return Plan{}, w.err
		}
		if found, ok := d(s); ok {
			p = found
			break
		}
	}
	if !w.spend(0) {
		return Plan{}, w.err
	}
	p.build, p.run, p.dir = p.BuildCmd, p.RunCmd, s.sub
	if p.StaticDir == "" && usesSQLite(s, p) {
		p.Notes = append(p.Notes, sqliteNote(p, s.read("Dockerfile")))
	}
	if s.isFile("Dockerfile") {
		withDockerfile(&p, s.read("Dockerfile"))
	} else if p.Lang == "" {
		p.Notes = append(p.Notes, unknownNote(s))
	}
	return p, w.ctx.Err()
}

func withDockerfile(p *Plan, text string) {
	p.HasDockerfile = true
	// Their Dockerfile knows how to build and start; showing our commands would replace its own.
	p.BuildCmd, p.RunCmd = "", ""
	if p.Lang == "" {
		p.Lang, p.Label = "dockerfile", "Dockerfile"
	}
	p.Notes = append([]core.Text{core.T(
		"This project has its own Dockerfile. Gocker will use it.",
		"Bu projenin kendi Dockerfile dosyası var. Gocker onu kullanacak.")}, p.Notes...)
	if port := exposedPort(text); port != 0 {
		p.Port = port
	} else if p.Port == 0 {
		p.Notes = append(p.Notes, core.T(
			"The Dockerfile does not say which port the app uses. Enter the port your app listens on.",
			"Dockerfile, uygulamanın hangi portu kullandığını söylemiyor. Uygulamanızın dinlediği portu yazın."))
	}
}

var exposeLine = lazyre.New(`(?im)^[ \t]*EXPOSE[ \t]+(\d{1,5})(?:/tcp)?\b`)

func exposedPort(dockerfile string) int {
	port := 0
	for _, m := range exposeLine.FindAllStringSubmatch(dockerfile, -1) {
		if n := toPort(m[1]); n != 0 {
			port = n // the last stage is the one that runs
		}
	}
	return port
}

func toPort(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// markers are files that show where a project starts.
var markers = []string{"Dockerfile", "package.json", "go.mod", "requirements.txt", "pyproject.toml", "composer.json", "Gemfile", "Cargo.toml", "pom.xml", "build.gradle", "build.gradle.kts", "deno.json", "index.html"}

func unknownNote(s source) core.Text {
	if s.first("hugo.toml", "hugo.yaml", "hugo.json") != "" {
		return core.T(
			"This is a Hugo site. Gocker cannot build it by itself yet: add a Dockerfile, or commit the finished pages in the public folder.",
			"Bu bir Hugo sitesi. Gocker onu henüz kendiliğinden derleyemiyor: bir Dockerfile ekleyin ya da public klasöründeki hazır sayfaları depoya koyun.")
	}
	_, dirs := s.list(".")
	var found []string
	for _, d := range dirs {
		_, below := s.list(d)
		for _, dir := range append([]string{d}, prefixed(d, below)...) {
			if len(found) < 4 && slices.ContainsFunc(markers, func(m string) bool { return s.isFile(dir + "/" + m) }) {
				found = append(found, dir)
			}
		}
	}
	if len(found) > 0 {
		names := strings.Join(found, ", ")
		return core.Tf(
			"There is no project at the top of this repository, but there is one in: %s. Choose that folder as the app's folder.",
			"Bu deponun en üstünde bir proje yok, ama şurada var: %s. Uygulamanın klasörü olarak onu seçin.", names)
	}
	return core.T(
		"We could not tell which language this project uses. Add a Dockerfile to the repository, or choose the folder your app is in.",
		"Bu projenin hangi dille yazıldığını anlayamadık. Depoya bir Dockerfile ekleyin ya da uygulamanızın bulunduğu klasörü seçin.")
}

func prefixed(dir string, names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = dir + "/" + n
	}
	return out
}

// Host holds what to run without a container. The process driver keeps it next to each release,
// so an old version still starts the way it was built.
type Host struct {
	Build  string `json:"build"`
	Run    string `json:"run"`
	Static string `json:"static"` // folder that only has to be served, when there is no program
	Enter  string `json:"enter"`  // goes before the person's own commands, so that they run in the app's folder
	Dir    string `json:"dir"`    // that folder inside the release, "" = the release itself

	// The usual commands inside a container. The panel fills its form with them, so on an app they mean "the usual way".
	ContainerBuild string `json:"containerBuild"`
	ContainerRun   string `json:"containerRun"`
}

// OnHost returns the commands for running without a container on goos.
func (p Plan) OnHost(goos string) Host {
	h := Host{Static: p.StaticDir, Enter: enterFolder(goos, p.dir), Dir: p.dir, ContainerBuild: p.build, ContainerRun: p.run}
	if h.Static != "" {
		h.Static = path.Join(p.dir, h.Static)
	}
	if p.host != nil {
		h.Build, h.Run = p.host(goos)
	}
	return h
}

// Commands applies the app's own commands. When static is not empty there is no program to start.
func (h Host) Commands(app core.App) (build, run, static string, err error) {
	if err := CheckCommand("buildCmd", app.BuildCmd); err != nil {
		return "", "", "", err
	}
	if err := CheckCommand("runCmd", app.RunCmd); err != nil {
		return "", "", "", err
	}
	build, run = h.Build, h.Run
	if app.BuildCmd != "" && app.BuildCmd != h.ContainerBuild {
		build = h.Enter + app.BuildCmd
	}
	if app.RunCmd != "" && app.RunCmd != h.ContainerRun {
		run = h.Enter + app.RunCmd
	}
	if run != "" {
		return build, run, "", nil
	}
	if h.Static == "" {
		return "", "", "", core.Bad("runCmd", "no_run_command", core.T(
			"We do not know how to start this app. Enter its start command in the app's settings.",
			"Bu uygulamanın nasıl başlatılacağını bilmiyoruz. Uygulamanın ayarlarına başlatma komutunu yazın."))
	}
	return build, "", h.Static, nil
}

// both is for commands that are the same on every system.
func both(build, run string) func(string) (string, string) {
	return func(string) (string, string) { return build, run }
}

// portVar is how a shell command reads PORT.
func portVar(goos string) string {
	if goos == "windows" {
		return "%PORT%"
	}
	return "$PORT"
}

// match returns the first group of re in text, or "".
func match(re *lazyre.Regexp, text string) string {
	if m := re.FindStringSubmatch(text); m != nil {
		return m[1]
	}
	return ""
}
