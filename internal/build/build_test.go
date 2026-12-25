package build

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type files map[string]string

func project(t *testing.T, f files) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range f {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var projects = []struct {
	name   string
	files  files
	lang   string
	label  string
	port   int
	build  string
	run    string
	static string
	docker []string // lines the Dockerfile must have
	host   string   // start command on Linux without a container
}{
	{name: "go at the top", files: files{"go.mod": "module x\n", "go.sum": "", "main.go": "package main\nfunc main(){ http.ListenAndServe(\":3333\", nil) }"},
		lang: "go", label: "Go", port: 3333, build: "go build -o bin/app .", run: "./bin/app",
		docker: []string{`COPY ["go.mod","go.sum","./"]`, "RUN go mod download", "ENV CGO_ENABLED=0"}, host: "./bin/app"},
	{name: "go in cmd, PORT wins over a literal", files: files{"go.mod": "module x\nrequire github.com/mattn/go-sqlite3 v1\n", "cmd/tool/main.go": "package main", "cmd/server/main.go": "package main\nvar p = os.Getenv(\"PORT\")\nvar _ = http.ListenAndServe(\":3333\", nil)"},
		lang: "go", label: "Go", port: 8080, build: "go build -o bin/app ./cmd/server", run: "./bin/app", docker: []string{"ENV CGO_ENABLED=1"}, host: "./bin/app"},
	{name: "next with go handlers but no go program", files: files{"go.mod": "module x\n", "go.sum": "", "internal/shared/shared.go": "package shared", "src/app/api/hello/route.go": "package route", "package.json": `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`, "package-lock.json": "{}"},
		lang: "node", label: "Node.js (Next.js)", port: 3000, build: "npm run build", run: "npm run start", host: "npx next start -H 127.0.0.1"},
	{name: "pages with a formatter", files: files{"index.html": "<h1>", "package.json": `{"devDependencies":{"prettier":"3"}}`},
		lang: "static", label: "HTML", port: 8080, static: "."},
	{name: "node that lints with deno", files: files{"deno.json": `{"lint":{}}`, "package.json": `{"scripts":{"start":"node a.js"}}`, "package-lock.json": "{}"},
		lang: "node", label: "Node.js", port: 3000, run: "npm run start", host: "npm run start"},
	{name: "django with styles from node", files: files{"requirements.txt": "Django==5.1.4\n", "manage.py": "os.environ.setdefault(\"DJANGO_SETTINGS_MODULE\", \"shop.settings\")", "package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`, "package-lock.json": "{}"},
		lang: "python", label: "Python (Django)", port: 8000, build: "npm run build", run: "gunicorn shop.wsgi:application --bind 0.0.0.0:$PORT", host: ".venv/bin/gunicorn shop.wsgi:application --bind 127.0.0.1:$PORT",
		docker: []string{"RUN apt-get update && apt-get install -y --no-install-recommends nodejs npm && rm -rf /var/lib/apt/lists/*", "RUN npm ci", `RUN ["sh","-c","npm run build"]`, "RUN rm -rf node_modules"}},
	{name: "fastapi in a package under src", files: files{"requirements.txt": "fastapi\nuvicorn\n", "src/shop/main.py": "from fastapi import FastAPI\napp = FastAPI()\n"},
		lang: "python", label: "Python (FastAPI)", port: 8000, run: "uvicorn --app-dir src shop.main:app --host 0.0.0.0 --port $PORT", host: ".venv/bin/uvicorn --app-dir src shop.main:app --host 127.0.0.1 --port $PORT"},
	{name: "fastapi made in a function", files: files{"requirements.txt": "fastapi\nuvicorn\n", "main.py": "def create_app():\n    return FastAPI()\n"},
		lang: "python", label: "Python (FastAPI)", port: 8000, run: "uvicorn --factory main:create_app --host 0.0.0.0 --port $PORT", host: ".venv/bin/uvicorn --factory main:create_app --host 127.0.0.1 --port $PORT"},
	{name: "dotnet deep under src", files: files{"src/Company/Api/Api.csproj": `<Project Sdk="Microsoft.NET.Sdk.Web"><TargetFramework>net10.0</TargetFramework></Project>`},
		lang: "dotnet", label: ".NET 10", port: 8080, build: "dotnet publish src/Company/Api/Api.csproj -c Release -o out", run: "cd out && ASPNETCORE_URLS=http://0.0.0.0:$PORT exec dotnet Api.dll", host: "cd out && ASPNETCORE_URLS=http://127.0.0.1:$PORT exec dotnet Api.dll"},
	{name: "next", files: files{"package.json": `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`, "package-lock.json": "{}"},
		lang: "node", label: "Node.js (Next.js)", port: 3000, build: "npm run build", run: "npm run start",
		docker: []string{`COPY ["package.json","package-lock.json","./"]`, "RUN npm ci", "FROM node:24-slim"}, host: "npx next start -H 127.0.0.1"},
	{name: "next export", files: files{"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"16"}}`, "next.config.mjs": "export default { output: 'export' }", "yarn.lock": ""},
		lang: "node", label: "Node.js (Next.js)", port: 8080, build: "yarn run build", static: "out", docker: []string{"RUN yarn install --frozen-lockfile", `COPY --from=build ["/app/out/","/usr/share/nginx/html/"]`}},
	{name: "vite with pnpm", files: files{"package.json": `{"scripts":{"build":"vite build","start":"vite"},"devDependencies":{"vite":"7"},"engines":{"node":"^20"}}`, "pnpm-lock.yaml": "", "vite.config.ts": "build: { outDir: './build/web' }"},
		lang: "node", label: "Node.js (Vite)", port: 8080, build: "pnpm run build", static: "build/web",
		docker: []string{"FROM node:20 AS build", "RUN npm install -g pnpm@10", "RUN pnpm install --frozen-lockfile", `COPY --from=build ["/app/build/web/","/usr/share/nginx/html/"]`}},
	{name: "vite output outside the project is ignored", files: files{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`, "vite.config.js": `outDir: "../../etc"`},
		lang: "node", label: "Node.js (Vite)", port: 8080, build: "npm run build", static: "dist"},
	{name: "express", files: files{"package.json": `{"main":"src/index.js","dependencies":{"express":"5"},"scripts":{"postinstall":"node x"}}`, "src/index.js": "const port = process.env.PORT || 4000\napp.listen(port)", "bun.lock": ""},
		lang: "node", label: "Node.js", port: 4000, run: "bun src/index.js", docker: []string{"FROM oven/bun:1 AS build", "RUN bun install --frozen-lockfile"}, host: "bun src/index.js"},
	{name: "angular", files: files{"package.json": `{"scripts":{"start":"ng serve","build":"ng build"},"dependencies":{"@angular/core":"20"}}`, "angular.json": `{"projects":{"shop":{"architect":{"build":{"builder":"@angular/build:application","options":{}}}}}}`},
		lang: "node", label: "Node.js (Angular)", port: 8080, build: "npm run build", static: "dist/shop/browser"},
	{name: "django", files: files{"requirements.txt": "Django==5\npsycopg2==2.9\n", "manage.py": "os.environ.setdefault('DJANGO_SETTINGS_MODULE', 'shop.settings')", "shop/settings.py": "STATIC_ROOT = 'x'", ".python-version": "3.12.4"},
		lang: "python", label: "Python (Django)", port: 8000, run: "python manage.py collectstatic --noinput && gunicorn shop.wsgi:application --bind 0.0.0.0:$PORT",
		docker: []string{"FROM python:3.12 AS build", "RUN python -m pip install gunicorn"}, host: ".venv/bin/gunicorn shop.wsgi:application --bind 127.0.0.1:$PORT"},
	{name: "flask factory", files: files{"requirements.txt": "flask\ngunicorn\n", "app/__init__.py": "def create_app():\n  return Flask(__name__)"},
		lang: "python", label: "Python (Flask)", port: 8000, run: `gunicorn "app:create_app()" --bind 0.0.0.0:$PORT`, host: `.venv/bin/gunicorn "app:create_app()" --bind 127.0.0.1:$PORT`},
	{name: "fastapi with uv", files: files{"pyproject.toml": "[project]\nrequires-python = \">=3.10,<3.13\"\ndependencies = [\"fastapi\", \"uvicorn\"]", "uv.lock": "", "app/main.py": "api = FastAPI()"},
		lang: "python", label: "Python (FastAPI)", port: 8000, run: "uvicorn app.main:api --host 0.0.0.0 --port $PORT",
		docker: []string{"FROM python:3.12 AS build", `COPY ["pyproject.toml","uv.lock","./"]`}, host: ".venv/bin/uvicorn app.main:api --host 127.0.0.1 --port $PORT"},
	{name: "rails", files: files{"Gemfile": "ruby \"3.3.6\"\ngem \"rails\"\ngem \"propshaft\"\ngem 'pg'", "config/application.rb": "", "config.ru": ""},
		lang: "ruby", label: "Ruby on Rails", port: 3000, build: "SECRET_KEY_BASE_DUMMY=1 SECRET_KEY_BASE=unused bundle exec rails assets:precompile", run: "bundle exec rails server -b 0.0.0.0 -p $PORT",
		docker: []string{"FROM ruby:3.3.6-slim AS build"}, host: "RAILS_ENV=production RAILS_LOG_TO_STDOUT=1 RAILS_SERVE_STATIC_FILES=1 bundle exec rails server -b 127.0.0.1 -p $PORT"},
	{name: "laravel", files: files{"composer.json": `{"require":{"php":"^8.2","ext-gd":"*","ext-odd":"*"}}`, "artisan": "", "public/index.php": "<?php", "public/.htaccess": "", "package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7"}}`},
		lang: "php", label: "PHP (Laravel)", port: 8080, build: "npm run build", run: "apache2-foreground",
		docker: []string{"FROM php:8.4-apache", "RUN composer dump-autoload --optimize --no-dev --no-scripts"}, host: phpServer("linux", "public")},
	{name: "rust", files: files{"Cargo.toml": "[package]\nname = \"shop\"\n[[bin]]\nname = \"shop-web\"\n"},
		lang: "rust", label: "Rust", port: 8080, build: "cargo build --release", run: "./target/release/shop-web", host: "./target/release/shop-web"},
	{name: "maven", files: files{"pom.xml": "<properties><java.version>17</java.version></properties>"},
		lang: "java", label: "Java (Maven)", port: 8080, run: "java -Dserver.port=$PORT -jar app.jar",
		build:  `mvn -B -DskipTests package && cp "$(ls target/*.jar | grep -v -e '-sources' -e '-javadoc' -e '-plain' -e '/original-' | head -n 1)" app.jar`,
		docker: []string{"FROM maven:3-eclipse-temurin-17 AS build", "FROM eclipse-temurin:17-jre"}, host: "java -Dserver.address=127.0.0.1 -Dserver.port=$PORT -jar app.jar"},
	{name: "dotnet", files: files{"Shop/Shop.csproj": `<Project Sdk="Microsoft.NET.Sdk.Web"><TargetFramework>net8.0</TargetFramework></Project>`, "Lib/Lib.csproj": "<Project/>"},
		lang: "dotnet", label: ".NET 8", port: 8080, build: "dotnet publish Shop/Shop.csproj -c Release -o out", run: "cd out && ASPNETCORE_URLS=http://0.0.0.0:$PORT exec dotnet Shop.dll",
		docker: []string{"FROM mcr.microsoft.com/dotnet/aspnet:8.0"}, host: "cd out && ASPNETCORE_URLS=http://127.0.0.1:$PORT exec dotnet Shop.dll"},
	{name: "deno", files: files{"deno.json": "{}", "main.ts": "export default { fetch() {} }"},
		lang: "deno", label: "Deno", port: 8000, build: "deno cache main.ts", run: "deno serve -A --host 0.0.0.0 --port $PORT main.ts", host: "deno serve -A --host 127.0.0.1 --port $PORT main.ts"},
	{name: "html", files: files{"index.html": "<h1>hi</h1>"}, lang: "static", label: "HTML", port: 8080, static: ".",
		docker: []string{"FROM " + nginxImage, `COPY ["./","/usr/share/nginx/html/"]`}},
}

var instruction = regexp.MustCompile(`^(#|FROM|WORKDIR|ENV|RUN|COPY|ARG|USER|EXPOSE|CMD) ?`)

func TestDetect(t *testing.T) {
	for _, c := range projects {
		t.Run(c.name, func(t *testing.T) {
			p, err := Detect(project(t, c.files))
			if err != nil {
				t.Fatal(err)
			}
			if p.Lang != c.lang || p.Label != c.label || p.Port != c.port || p.BuildCmd != c.build || p.RunCmd != c.run || p.StaticDir != c.static {
				t.Errorf("got lang=%q label=%q port=%d static=%q\nbuild=%q\nrun=%q", p.Lang, p.Label, p.Port, p.StaticDir, p.BuildCmd, p.RunCmd)
			}
			for _, n := range p.Notes {
				if n.EN == "" || n.TR == "" {
					t.Errorf("note without both languages: %+v", n)
				}
			}
			text, err := p.Dockerfile(core.App{})
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(text), "\n")
			for _, l := range lines {
				if l != "" && !instruction.MatchString(l) {
					t.Errorf("not an instruction: %q", l)
				}
			}
			for _, want := range c.docker {
				if !slices.Contains(lines, want) {
					t.Errorf("missing line %q in\n%s", want, text)
				}
			}
			user := ""
			for _, l := range lines {
				if u, ok := strings.CutPrefix(l, "USER "); ok {
					user = u
				}
			}
			if user == "" || user == "root" {
				t.Errorf("the app would run as %q", user)
			}
			if !strings.Contains(text, "PORT=") {
				t.Error("PORT is not set")
			}
			_, run, static, err := p.OnHost("linux").Commands(core.App{})
			if err != nil || run != c.host || static != c.static {
				t.Errorf("on the host: run=%q static=%q err=%v", run, static, err)
			}
			// The commands the panel shows are for containers; keeping them must not change what runs here.
			if _, kept, _, err := p.OnHost("linux").Commands(core.App{BuildCmd: p.BuildCmd, RunCmd: p.RunCmd}); err != nil || kept != c.host {
				t.Errorf("with the shown commands: run=%q err=%v", kept, err)
			}
			if _, _, _, err := p.OnHost("windows").Commands(core.App{}); err != nil {
				t.Errorf("on windows: %v", err)
			}
		})
	}
}

func TestOwnDockerfile(t *testing.T) {
	p, err := Detect(project(t, files{"Dockerfile": "FROM x AS a\nEXPOSE 1\nFROM y\nexpose 5000/tcp\n", "package.json": `{"scripts":{"start":"node x"}}`}))
	if err != nil {
		t.Fatal(err)
	}
	if !p.HasDockerfile || p.Lang != "node" || p.Port != 5000 || p.RunCmd != "" || p.BuildCmd != "" {
		t.Errorf("%+v", p)
	}
	if _, run, _, err := p.OnHost("linux").Commands(core.App{}); err != nil || run != "npm run start" {
		t.Errorf("without containers: %q %v", run, err)
	}
	p, _ = Detect(project(t, files{"Dockerfile": "FROM y\n"}))
	if p.Lang != "dockerfile" || p.Port != 0 || len(p.Notes) != 2 {
		t.Errorf("%+v", p)
	}
}

func TestUnknownProject(t *testing.T) {
	p, err := Detect(project(t, files{"README.md": "x", "apps/web/package.json": "{}"}))
	if err != nil {
		t.Fatal(err)
	}
	if p.Lang != "" || len(p.Notes) != 1 || !strings.Contains(p.Notes[0].EN, "apps/web") {
		t.Errorf("%+v", p)
	}
	var e *core.Error
	if _, err := p.Dockerfile(core.App{}); !errors.As(err, &e) || e.Code != "unknown_language" {
		t.Errorf("got %v", err)
	}
	if _, _, _, err := p.OnHost("linux").Commands(core.App{}); !errors.As(err, &e) || e.Code != "no_run_command" {
		t.Errorf("got %v", err)
	}
	if _, run, _, err := p.OnHost("linux").Commands(core.App{RunCmd: "./start"}); err != nil || run != "./start" {
		t.Errorf("got %q %v", run, err)
	}
}

// A Go program in a folder of its own is found, and the person's own command still counts.
// Without any program go.mod does not make it one: the other languages get their turn.
func TestGoProgramInAnotherFolder(t *testing.T) {
	const command = "go build -o bin/app ./server"
	styles := `{"scripts":{"css":"tailwindcss -i a.css -o b.css"},"devDependencies":{"tailwindcss":"4"}}`
	next := `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`
	for name, c := range map[string]struct {
		files files
		lang  string
		build string // our own command
	}{
		"in a folder":                {files{"go.mod": "module x\n", "server/main.go": "package main"}, "go", "./server"},
		"deeper":                     {files{"go.mod": "module x\n", "services/web/api/main.go": "package main", "examples/a/main.go": "package main"}, "go", "./services/web/api"},
		"beside a package.json":      {files{"go.mod": "module x\n", "server/main.go": "package main", "package.json": styles}, "go", "./server"},
		"only packages":              {files{"go.mod": "module x\n", "shop/shop.go": "package shop"}, "", ""},
		"only helpers for go run":    {files{"go.mod": "module x\n", "tools/gen.go": "//go:build ignore\n\npackage main", "package.json": next}, "node", ""},
		"only in packages of others": {files{"go.mod": "module x\n", "node_modules/a/main.go": "package main", "vendor/b/main.go": "package main", "a/testdata/main.go": "package main", "_old/main.go": "package main", "package.json": next}, "node", ""},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := Detect(project(t, c.files))
			if err != nil || p.Lang != c.lang {
				t.Fatalf("got lang=%q, want %q (%v)", p.Lang, c.lang, err)
			}
			if c.lang != "go" {
				return
			}
			if p.BuildCmd != "go build -o bin/app "+c.build {
				t.Errorf("our command is %q", p.BuildCmd)
			}
			text, err := p.Dockerfile(core.App{BuildCmd: command})
			if err != nil || !strings.Contains(text, "FROM golang:") || !strings.Contains(text, command) {
				t.Errorf("not built with the person's command: %v\n%s", err, text)
			}
		})
	}
}

func TestSearchForGoProgramEnds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need extra rights on Windows")
	}
	dir := project(t, files{"go.mod": "module x\n", "a/a.go": "package a", "b/b.go": "package b"})
	for _, link := range []string{"loop", "a/up", "b/up"} {
		if err := os.Symlink(dir, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(".", filepath.Join(dir, "a", "self")); err != nil {
		t.Fatal(err)
	}
	if p, err := Detect(dir); err != nil || p.Lang != "" {
		t.Errorf("got %q %v", p.Lang, err)
	}
}

// What a person types must stay one argument of one instruction.
func TestCommandsCannotAddInstructions(t *testing.T) {
	p, err := Detect(project(t, files{"go.mod": "module x\n", "main.go": "package main"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"a\nUSER root", "a\r\nRUN x", "a\x00b", "a\u2028b", strings.Repeat("x", maxCommand+1)} {
		if _, err := p.Dockerfile(core.App{BuildCmd: bad}); err == nil {
			t.Errorf("build command %q was accepted", bad[:min(len(bad), 20)])
		}
		if _, err := p.Dockerfile(core.App{RunCmd: bad}); err == nil {
			t.Errorf("start command %q was accepted", bad[:min(len(bad), 20)])
		}
	}
	tricky := `echo "hi" 'there' \"] && x $(id) # \`
	text, err := p.Dockerfile(core.App{BuildCmd: tricky, RunCmd: tricky, Port: 9}, "B_KEY", "A_KEY", "A_KEY", "bad name\nUSER root")
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{"RUN [", "CMD ["} {
		i := strings.Index(text, prefix)
		line, _, _ := strings.Cut(text[i+4:], "\n")
		var got []string
		if err := json.Unmarshal([]byte(line), &got); err != nil || !slices.Equal(got, []string{"sh", "-c", tricky}) {
			t.Errorf("%s became %q (%v)", prefix, got, err)
		}
	}
	if !strings.Contains(text, "ARG A_KEY\nARG B_KEY\nRUN [") || strings.Contains(text, "USER root") {
		t.Errorf("arguments are wrong:\n%s", text)
	}
	if !strings.Contains(text, "PORT=9 ") || !strings.Contains(text, "EXPOSE 9\n") {
		t.Errorf("the app's port is missing:\n%s", text)
	}
	if got := DeclaredArgs(text + "arg C=1 D\n"); !slices.Equal(got, []string{"A_KEY", "B_KEY", "C", "D"}) {
		t.Errorf("declared: %q", got)
	}
}

func TestNeverLeavesTheProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need extra rights on Windows")
	}
	outside := project(t, files{"package.json": `{"scripts":{"start":"node secret"}}`, "go.mod": "module x"})
	dir := project(t, files{"index.html": "x", "inside/go.mod": "module y"})
	for link, target := range map[string]string{
		"package.json": filepath.Join(outside, "package.json"), "go.mod": filepath.Join(outside, "go.mod"),
		"out": outside, "ok": "inside",
	} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if p, err := Detect(dir); err != nil || p.Lang != "static" {
		t.Errorf("followed a link: %+v %v", p, err)
	}
	for _, bad := range []string{"..", "../x", "a/../../x", "out", "inside/../../..", "x\x00", "index.html"} {
		if got, err := SourceDir(dir, bad); err == nil {
			t.Errorf("%q gave %q", bad, got)
		}
	}
	for _, good := range []string{"", ".", "/", "inside", "/inside/", `inside\`, "ok"} {
		if _, err := SourceDir(dir, good); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
	var e *core.Error
	if _, err := SourceDir(dir, "nope"); !errors.As(err, &e) || e.Code != "root_dir_missing" {
		t.Errorf("got %v", err)
	}
}

func TestLargeFilesAreNotRead(t *testing.T) {
	dir := project(t, files{"package.json": `{"scripts":{"start":"x"},"pad":"` + strings.Repeat("a", maxFile) + `"}`})
	p, err := Detect(dir)
	if err != nil || p.Lang != "node" || p.RunCmd != "" {
		t.Errorf("%+v %v", p, err)
	}
}

func TestVersions(t *testing.T) {
	for want, n := range map[string]int{"": 24, "20.11.1": 20, "v22": 22, ">=18": 24, "^21": 22, "14": 24, "lts/*": 24, ">=26": 26, "99": 24} {
		if got := nodeVersion(want); got != n {
			t.Errorf("node %q: %d, want %d", want, got, n)
		}
	}
	for want, v := range map[string]string{"": "8.4", "^8.2": "8.4", "~8.2.0": "8.2", "8.3.*": "8.3", "^7.4|^8.0": "8.4", "7.4.*": "7.4", ">=8.5": "8.5"} {
		if got := phpVersion(want); got != v {
			t.Errorf("php %q: %s, want %s", want, got, v)
		}
	}
	for want, v := range map[string]string{"": "21", "8": "17", "17": "17", "21": "21", "24": "25"} {
		if got := javaVersion(want); got != v {
			t.Errorf("java %q: %s, want %s", want, got, v)
		}
	}
}
