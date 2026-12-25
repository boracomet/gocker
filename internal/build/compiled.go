package build

import (
	"go/build/constraint"
	"path"
	"runtime"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// safeName is what a name taken from a project file must look like before it goes into a command.
var safeName = lazyre.New(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,127}$`)

var (
	goListen = lazyre.New(`(?:ListenAndServe|Listen|\.Run|\.Start|Addr:?\s*=?)\s*\(?\s*(?:"tcp",\s*)?"[a-zA-Z0-9.]*:(\d{2,5})"`)
	goLocal  = lazyre.New(`"(?:127\.0\.0\.1|localhost):\d{2,5}"`)
	goMain   = lazyre.New(`(?m)^package main\b`)
)

const golangImage = "golang:1-alpine"

func detectGo(s source) (Plan, bool) {
	if !s.isFile("go.mod") {
		return Plan{}, false
	}
	mod := s.read("go.mod")
	pkg, others := goMainPackage(s)
	if pkg == "" {
		// go.mod alone is not a program: a Next.js project can carry Go handlers (package route under
		// src/app/api) with nothing for "go build" to build. The other languages get their turn.
		return Plan{}, false
	}
	p := Plan{Lang: "go", Label: "Go", Port: 8080, BuildCmd: "go build -o bin/app " + pkg, RunCmd: "./bin/app"}
	if len(others) > 0 {
		p.Notes = append(p.Notes, severalNote(pkg, others))
	}
	code := s.mainText(pkg)
	if n := toPort(match(goListen, code)); n != 0 && !strings.Contains(code, `"PORT"`) {
		p.Port = n
	}
	if goLocal.MatchString(code) {
		p.Notes = append(p.Notes, localOnlyNote)
	}
	p.recipe = recipe{
		base: golangImage, baseEnv: []string{"CGO_ENABLED=0"},
		manifests: s.existing("go.mod", "go.sum"), install: []string{"go mod download"},
		image: alpine, setup: []string{"apk add --no-cache ca-certificates tzdata && " + addUserAlp},
	}
	if strings.Contains(mod, "github.com/mattn/go-sqlite3") { // needs a C compiler
		p.recipe.baseEnv = []string{"CGO_ENABLED=1"}
		p.recipe.prepare = []string{"apk add --no-cache gcc musl-dev"}
	}
	if s.isDir("vendor") || strings.Contains(mod, "=> ./") || strings.Contains(mod, "=> ../") {
		p.recipe.manifests, p.recipe.install = nil, nil // the build needs the whole source
	}
	p.host = func(goos string) (string, string) {
		if goos == "windows" {
			return "go build -o bin/app.exe " + pkg, `bin\app.exe`
		}
		return "go build -o bin/app " + pkg, "./bin/app"
	}
	return p, true
}

func severalNote(chosen string, others []string) core.Text {
	return core.Tf(
		"This project holds several programs. Gocker will run %s; to run another one, change the build command. Also found: %s.",
		"Bu projede birden fazla program var. Gocker %s programını çalıştıracak; başka birini çalıştırmak için derleme komutunu değiştirin. Diğerleri: %s.",
		chosen, strings.Join(others, ", "))
}

// goMainPackage finds the program: the top folder, one under cmd/, or else one in any other folder. others are
// programs it passed over. pkg is "" when the project holds no program at all. Beside Go handlers of Next.js one in
// another folder is a helper.
func goMainPackage(s source) (pkg string, others []string) {
	if s.hasMain(".") {
		return ".", nil
	}
	var found []string
	_, dirs := s.list("cmd")
	for _, d := range dirs {
		if safeName.MatchString(d) && s.hasMain("cmd/"+d) {
			found = append(found, "./cmd/"+d)
		}
	}
	if s.hasMain("cmd") {
		found = append([]string{"./cmd"}, found...)
	}
	if len(found) == 0 && !hasGoRoutes(s) {
		found = s.mainElsewhere()
	}
	if len(found) == 0 {
		return "", nil
	}
	best := 0
	for _, want := range []string{"./cmd/server", "./cmd/web", "./cmd/api", "./cmd/app"} {
		if i := slices.Index(found, want); i >= 0 {
			best = i
			break
		}
	}
	return found[best], slices.Delete(slices.Clone(found), best, best+1)
}

// goHelper matches folders whose programs are seldom the one to put online.
var goHelper = lazyre.New(`(?i)(?:^|/)(?:examples?|_?tools?|scripts?|hack|internal|tests?|e2e|demos?|gen|generate)(?:/|$)`)

// mainElsewhere finds programs in every folder, the nearest first and helpers last. Folders that Go itself passes
// over, and packages of others, do not count. The limits also end links that lead in a circle.
func (s source) mainElsewhere() []string {
	var found, helpers []string
	dirs := []string{"."}
	for i := 0; i < len(dirs) && len(found) < 5; i++ {
		if dirs[i] != "." && safePath.MatchString(dirs[i]) && s.hasMain(dirs[i]) {
			if goHelper.MatchString(dirs[i]) {
				helpers = append(helpers, "./"+dirs[i])
			} else {
				found = append(found, "./"+dirs[i])
			}
		}
		_, below := s.list(dirs[i])
		for _, d := range below {
			if len(dirs) < maxFolders && d != "vendor" && d != "node_modules" && d != "testdata" && !strings.HasPrefix(d, "_") {
				dirs = append(dirs, path.Join(dirs[i], d))
			}
		}
	}
	if len(found) == 0 {
		return helpers[:min(len(helpers), 5)]
	}
	return found
}

func (s source) hasMain(dir string) bool {
	for _, f := range s.withSuffix(dir, ".go") {
		if text := s.read(f); !strings.HasSuffix(f, "_test.go") && goMain.MatchString(text) && goBuildsHere(text) {
			return true
		}
	}
	return false
}

// goBuildsHere tells whether a Go file is part of a normal build for Linux. Helpers that are only started
// with "go run" carry the line //go:build ignore.
func goBuildsHere(text string) bool {
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) {
			continue
		}
		x, err := constraint.Parse(line)
		return err != nil || x.Eval(func(tag string) bool {
			return tag == "linux" || tag == "unix" || tag == "gc" || tag == "cgo" || tag == runtime.GOARCH || strings.HasPrefix(tag, "go1.")
		})
	}
	return true
}

func (s source) mainText(pkg string) string {
	var b strings.Builder
	for _, f := range s.withSuffix(path.Clean(pkg), ".go") {
		if b.Len() < maxFile && !strings.HasSuffix(f, "_test.go") {
			b.WriteString(s.read(f))
		}
	}
	return b.String()
}

var localOnlyNote = core.T(
	"The code seems to listen on 127.0.0.1 or localhost only. Inside a container nobody can reach it there: listen on 0.0.0.0 and on the port in the PORT variable.",
	"Kod yalnızca 127.0.0.1 ya da localhost üzerinde dinliyor gibi görünüyor. Kapsayıcı içinde oraya kimse ulaşamaz: 0.0.0.0 adresinde ve PORT değişkenindeki portta dinleyin.")

var (
	tomlSection = lazyre.New(`^\s*\[+\s*([^\]]+?)\s*\]+\s*(?:#.*)?$`)
	tomlString  = lazyre.New(`^\s*([A-Za-z0-9_-]+)\s*=\s*["']([^"']*)["']`)
)

// tomlValues returns every string value of key in section. It understands the simple form manifests use.
func tomlValues(text, section, key string) []string {
	var out []string
	cur := ""
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if m := tomlSection.FindStringSubmatch(line); m != nil {
			cur = m[1]
		} else if m := tomlString.FindStringSubmatch(line); m != nil && cur == section && m[1] == key {
			out = append(out, m[2])
		}
	}
	return out
}

func tomlValue(text, section, key string) string {
	if v := tomlValues(text, section, key); len(v) > 0 {
		return v[0]
	}
	return ""
}

var (
	rustListen = lazyre.New(`(?:"0\.0\.0\.0:|"\[::\]:|"0\.0\.0\.0"\s*,\s*|\[\s*0\s*,\s*0\s*,\s*0\s*,\s*0\s*\]\s*,\s*)(\d{2,5})\b`)
	rustLocal  = lazyre.New(`(?:bind\(\s*\(?\s*"(?:127\.0\.0\.1|localhost)(?::|"\s*,\s*)|\[\s*127\s*,\s*0\s*,\s*0\s*,\s*1\s*\]\s*,\s*)(\d{2,5})\b`)
	// rustSpecial finds manifests that name further files of the project, so they cannot be used alone.
	rustSpecial = lazyre.New(`(?m)^\s*(?:\[\[|\[lib\]|\[workspace|build\s*=|default-run\s*=)|\bpath\s*=`)
	rustRocket  = lazyre.New(`(?m)^\s*(?:rocket\s*=|\[dependencies\.rocket\])`)
)

// readRustServer looks for the port in the program's main file.
func readRustServer(code string, p *Plan) {
	if strings.Contains(code, `"PORT"`) {
		return
	}
	if n := toPort(match(rustListen, code)); n != 0 {
		p.Port = n
	} else if n := toPort(match(rustLocal, code)); n != 0 {
		p.Port = n
		p.Notes = append(p.Notes, localOnlyNote)
	} else {
		p.Notes = append(p.Notes, core.T(
			"We could not find the port in the code. The program must listen on 0.0.0.0 and on the port in the PORT variable.",
			"Koddaki portu bulamadık. Program 0.0.0.0 adresinde ve PORT değişkenindeki portta dinlemelidir."))
	}
}

func detectRust(s source) (Plan, bool) {
	if !s.isFile("Cargo.toml") {
		return Plan{}, false
	}
	toml := s.read("Cargo.toml")
	bin := tomlValue(toml, "package", "default-run")
	if bin == "" {
		bin = tomlValue(toml, "bin", "name")
	}
	if bin == "" {
		bin = tomlValue(toml, "package", "name")
	}
	p := Plan{Lang: "rust", Label: "Rust", Port: 8080, BuildCmd: "cargo build --release"}
	if safeName.MatchString(bin) {
		p.RunCmd = "./target/release/" + bin
	} else {
		p.Notes = append(p.Notes, core.T(
			"We could not find the name of the program to run. Enter the start command, for example ./target/release/my-app.",
			"Çalıştırılacak programın adını bulamadık. Başlatma komutunu yazın, örneğin ./target/release/uygulamam."))
	}
	p.recipe = recipe{
		base:    "rust:1-slim-trixie",
		prepare: []string{aptInstall("pkg-config", "libssl-dev")},
		// Only the finished program is needed, not the gigabytes around it.
		finish: []string{"find target -mindepth 1 -maxdepth 1 ! -name release -exec rm -rf {} + && rm -rf target/release/deps target/release/build target/release/incremental target/release/.fingerprint"},
		image:  "debian:trixie-slim", setup: []string{aptInstall("ca-certificates", "tzdata") + " && " + addUser},
	}
	if name := tomlValue(toml, "package", "name"); safeName.MatchString(name) && s.isFile("src/main.rs") && !rustSpecial.MatchString(toml) {
		// Compiles the packages with an empty program first, so that they are cached until one of them changes.
		// Cargo goes by the age of files: without the clean it could take the empty program for the finished one.
		p.recipe.manifests = s.existing("Cargo.toml", "Cargo.lock", "rust-toolchain", "rust-toolchain.toml")
		p.recipe.install = []string{"mkdir -p src && echo 'fn main() {}' > src/main.rs && (cargo build --release && cargo clean --release -p " + name + " || rm -rf target) && rm -rf src"}
	}
	if s.isFile("rust-toolchain") || s.isFile("rust-toolchain.toml") {
		p.Notes = append(p.Notes, core.T(
			"This project asks for its own Rust version. It is downloaded during the build, so the first build takes longer.",
			"Bu proje kendi Rust sürümünü istiyor. Sürüm derleme sırasında indirilir, bu yüzden ilk derleme daha uzun sürer."))
	}
	program, rocket := p.RunCmd, rustRocket.MatchString(toml)
	if !rocket {
		readRustServer(s.read(s.first("src/main.rs", "src/bin/"+bin+".rs")), &p)
	} else if program != "" { // Rocket does not know PORT and listens on 127.0.0.1 by itself
		p.RunCmd = "ROCKET_ADDRESS=0.0.0.0 ROCKET_PORT=$PORT " + program
	}
	p.host = func(goos string) (string, string) {
		run, set := program, ""
		if goos == "windows" && run != "" {
			run = `target\release\` + bin + ".exe"
		}
		if rocket && run != "" {
			if set = "ROCKET_ADDRESS=127.0.0.1 ROCKET_PORT=$PORT "; goos == "windows" {
				set = `set "ROCKET_ADDRESS=127.0.0.1" && set "ROCKET_PORT=%PORT%" && `
			}
		}
		return "cargo build --release", set + run
	}
	return p, true
}

func aptInstall(pkgs ...string) string {
	return "apt-get update && apt-get install -y --no-install-recommends " + strings.Join(pkgs, " ") + " && rm -rf /var/lib/apt/lists/*"
}

var (
	netTarget = lazyre.New(`<TargetFrameworks?>\s*net(\d{1,2})\.0`)
	netOld    = lazyre.New(`<TargetFrameworks?>\s*net(?:coreapp)?([1-7]\.\d)\b`) // no longer supported
	netSDK    = lazyre.New(`"sdk"\s*:\s*\{[^}]*"version"\s*:\s*"((\d{1,2})\.\d\.\d{3})"`)
	netRoll   = lazyre.New(`"rollForward"\s*:\s*"(?i:(?:latest)?(?:feature|minor|major))"`)
	netName   = lazyre.New(`<AssemblyName>\s*([^<\s]+)\s*<`)
)

// netSDKVersion returns the tag of the image that builds for .NET version. The program in it obeys global.json,
// which by default allows only newer patches of the version it names.
func netSDKVersion(s source, version string) string {
	global := s.read("global.json")
	m := netSDK.FindStringSubmatch(global)
	switch {
	case m == nil:
		return version
	case !netRoll.MatchString(global):
		return m[1]
	case toPort(m[2]) > toPort(strings.TrimSuffix(version, ".0")):
		return m[2] + ".0"
	}
	return version
}

func detectDotnet(s source) (Plan, bool) {
	projects := append(s.withSuffix(".", ".csproj"), s.withSuffix(".", ".fsproj")...)
	atTop := len(projects) > 0
	if !atTop {
		_, dirs := s.list(".")
		under := prefixed("src", second(s.list("src")))
		for _, d := range slices.Clone(under) { // src/Company/Api
			under = append(under, prefixed(d, second(s.list(d)))...)
		}
		for _, d := range append(dirs, under...) {
			projects = append(projects, s.withSuffix(d, ".csproj")...)
		}
	}
	projects = slices.DeleteFunc(projects, func(n string) bool { return !safePath.MatchString(n) })
	if len(projects) == 0 {
		return Plan{}, false
	}
	proj := projects[0]
	for _, c := range projects {
		if strings.Contains(s.read(c), "Microsoft.NET.Sdk.Web") {
			proj = c
			break
		}
	}
	text := s.read(proj)
	version := "10.0"
	switch v := match(netTarget, text); v {
	case "8", "9", "11":
		version = v + ".0"
	}
	name := match(netName, text)
	if !safeName.MatchString(name) {
		name = strings.TrimSuffix(path.Base(proj), path.Ext(proj))
	}
	dll := name + ".dll"
	publish := "dotnet publish " + proj + " -c Release -o out"
	p := Plan{
		Lang: "dotnet", Label: ".NET " + strings.TrimSuffix(version, ".0"), Port: 8080,
		BuildCmd: publish,
		// The program looks for appsettings.json and wwwroot in the folder it is started from.
		RunCmd: "cd out && ASPNETCORE_URLS=http://0.0.0.0:$PORT exec dotnet " + dll,
		recipe: recipe{
			base: "mcr.microsoft.com/dotnet/sdk:" + netSDKVersion(s, version), baseEnv: []string{"DOTNET_CLI_TELEMETRY_OPTOUT=1", "DOTNET_NOLOGO=1"},
			finish: []string{"find . -mindepth 1 -maxdepth 1 ! -name out -exec rm -rf {} +"},
			image:  "mcr.microsoft.com/dotnet/aspnet:" + version, setup: []string{addUser},
		},
	}
	roll, winRoll := "", ""
	if old := match(netOld, text); old != "" {
		p.recipe.env = []string{"DOTNET_ROLL_FORWARD=Major"} // lets it start on a newer .NET
		roll, winRoll = "DOTNET_ROLL_FORWARD=Major ", `set "DOTNET_ROLL_FORWARD=Major" && `
		now := strings.TrimSuffix(version, ".0")
		p.Notes = append(p.Notes, core.Tf(
			"This project was written for .NET %s, which is no longer supported. Gocker will run it with .NET %s. If something does not work, raise TargetFramework in %s to net%s.",
			"Bu proje artık desteklenmeyen .NET %s için yazılmış. Gocker onu .NET %s ile çalıştıracak. Bir şey çalışmazsa %s dosyasındaki TargetFramework değerini net%s yapın.",
			old, now, proj, version))
	}
	if atTop && !strings.Contains(text, "<ProjectReference") {
		p.recipe.manifests = append([]string{proj}, s.existing("Directory.Build.props", "Directory.Packages.props", "global.json", "nuget.config", "NuGet.Config", "NuGet.config")...)
		p.recipe.install = []string{"dotnet restore " + proj}
	}
	p.host = func(goos string) (string, string) {
		if goos == "windows" {
			return publish, `cd out && ` + winRoll + `set "ASPNETCORE_URLS=http://127.0.0.1:%PORT%" && dotnet ` + dll
		}
		return publish, "cd out && " + roll + "ASPNETCORE_URLS=http://127.0.0.1:$PORT exec dotnet " + dll
	}
	return p, true
}

var safePath = lazyre.New(`^[A-Za-z0-9_][A-Za-z0-9_.@/-]{0,199}$`)

func second[A, B any](_ A, b B) B { return b }
