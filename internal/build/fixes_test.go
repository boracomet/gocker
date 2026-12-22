package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

const (
	pkgStart = `"scripts":{"start":"node server.js"}`
	netWeb   = `<Project Sdk="Microsoft.NET.Sdk.Web"><TargetFramework>net10.0</TargetFramework></Project>`
	cargo    = "[package]\nname = \"shop\"\n[dependencies]\nserde = \"1\"\n"
	hugo     = "This is a Hugo site"
)

// Each case is a finding of the review of the recipes. want holds whole lines of the Dockerfile.
func TestReviewedRecipes(t *testing.T) {
	for _, c := range []struct {
		name  string
		files files
		plan  Plan     // Port, BuildCmd, RunCmd and StaticDir; empty = not checked
		want  []string // lines of the Dockerfile
		never string   // must not be in it
		host  []string // parts of the build and the start command on Linux without a container
		win   []string // the same on Windows
		note  string   // part of a note, "-" = none about this
	}{
		{name: "django loads its settings only at the start", files: files{"requirements.txt": "django\ngunicorn", "manage.py": "'DJANGO_SETTINGS_MODULE', 'shop.settings'", "shop/settings.py": "STATIC_ROOT = 'x'"},
			plan: Plan{RunCmd: "python manage.py collectstatic --noinput && gunicorn shop.wsgi:application --bind 0.0.0.0:$PORT"}, never: `RUN ["sh"`,
			host: []string{" && .venv/bin/python manage.py collectstatic --noinput", ".venv/bin/gunicorn shop.wsgi:application --bind 127.0.0.1:$PORT"}},
		{name: "django without a folder for static files", files: files{"requirements.txt": "django\ngunicorn", "manage.py": "'DJANGO_SETTINGS_MODULE', 'shop.settings'", "shop/settings.py": "# STATIC_ROOT = 'x'"},
			never: "collectstatic"},

		{name: "a page beside a folder of the same name", files: files{"index.html": ""}, never: "$uri/ "},

		{name: "pipenv", files: files{"Pipfile": "[packages]\nflask = \"*\"\n[requires]\npython_version = \"3.11\"", "Pipfile.lock": "{}", "app.py": "app = Flask(__name__)"},
			want: []string{"FROM python:3.11 AS build", `COPY ["Pipfile","Pipfile.lock","./"]`,
				"RUN /usr/local/bin/python -m pip install pipenv && /usr/local/bin/pipenv requirements > /tmp/requirements.txt && python -m pip install -r /tmp/requirements.txt"},
			host: []string{".gocker-tools/bin/pipenv requirements > .gocker-tools/requirements.txt && .venv/bin/python -m pip install -r .gocker-tools/requirements.txt"},
			win:  []string{`.gocker-tools\Scripts\pipenv requirements > .gocker-tools\requirements.txt && .venv\Scripts\python -m pip install -r .gocker-tools\requirements.txt`}, note: "-"},
		{name: "a folder of requirements", files: files{"requirements/base.txt": "django", "requirements/production.txt": "-r base.txt", "requirements/dev.txt": "gunicorn", "manage.py": "'DJANGO_SETTINGS_MODULE', 'shop.settings'"},
			want: []string{"RUN python -m pip install -r requirements/production.txt", "RUN python -m pip install gunicorn"}, note: "-"},
		{name: "pyproject without a lock file", files: files{"pyproject.toml": "[project]\ndependencies = [\"fastapi\"]", "app/main.py": "app = FastAPI()", "alembic/env.py": ""},
			want: []string{`COPY ["pyproject.toml","./"]`, "RUN /usr/local/bin/python -m pip install uv && /usr/local/bin/uv pip install --python .venv -r pyproject.toml", "RUN /usr/local/bin/uv pip install --python .venv uvicorn"}, never: "pip install ."},
		{name: "poetry without a lock file", files: files{"pyproject.toml": "[tool.poetry.dependencies]\nflask = \"3\"", "app.py": "app = Flask(__name__)"},
			want: []string{`COPY ["pyproject.toml","./"]`, "RUN /usr/local/bin/python -m pip install poetry && /usr/local/bin/poetry install --only main --no-root --no-interaction"}},
		{name: "poetry keeps out of the app's packages", files: files{"pyproject.toml": "[tool.poetry.dependencies]\nflask = \"3\"", "poetry.lock": "", "app.py": "app = Flask(__name__)"},
			host: []string{"python3 -m venv .gocker-tools && .gocker-tools/bin/python -m pip install poetry && .gocker-tools/bin/poetry install"}},
		{name: "uv takes its own python along", files: files{"pyproject.toml": "[project]\nrequires-python = \"==3.12.4\"", "uv.lock": "", "main.py": "app = FastAPI()"},
			want: []string{"FROM python:3.12 AS build", "ENV PATH=/app/.venv/bin:$PATH PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1 UV_PYTHON_INSTALL_DIR=/app/.python", "RUN /usr/local/bin/uv pip install --python .venv uvicorn"}},
		{name: "uv with packages in the project", files: files{"pyproject.toml": "[project]\n[tool.uv.sources]\nlib = { workspace = true }", "uv.lock": "", "main.py": ""}, never: `COPY ["pyproject.toml"`},
		{name: "python without any list", files: files{"app.py": "app = Flask(__name__)"}, note: "no list of the packages"},
		{name: "streamlit", files: files{"requirements.txt": "streamlit", "home.py": "import streamlit as st"},
			plan: Plan{Port: 8501, RunCmd: "streamlit run home.py --server.address 0.0.0.0 --server.port $PORT --server.headless true"}},

		{name: "packages from git", files: files{"package.json": `{"dependencies":{"a":"github:user/a"},` + pkgStart + `}`}, want: []string{"FROM node:24 AS build", "FROM node:24-slim"}},
		{name: "python packages from git", files: files{"requirements.txt": "git+https://example.com/a", "main.py": ""}, want: []string{"FROM python:3.13 AS build", "FROM python:3.13-slim"}},

		{name: "rails before 7.1, with yarn", files: files{"Gemfile": "gem 'rails'\ngem 'sprockets-rails'", "config/application.rb": "", "package.json": "{}", "yarn.lock": ""},
			plan: Plan{BuildCmd: "SECRET_KEY_BASE_DUMMY=1 SECRET_KEY_BASE=unused bundle exec rails assets:precompile"},
			want: []string{"RUN npm install -g --force yarn@1", "RUN yarn install --frozen-lockfile"},
			host: []string{" && NODE_ENV= npx --yes --package=yarn@1 -- yarn install --frozen-lockfile && SECRET_KEY_BASE_DUMMY=1 SECRET_KEY_BASE=unused RAILS_ENV=production npx --yes --package=yarn@1 -- bundle exec rails assets:precompile"},
			win:  []string{` && set "SECRET_KEY_BASE_DUMMY=1" && set "SECRET_KEY_BASE=unused" && set "RAILS_ENV=production" && npx`, `set "RAILS_ENV=production" && set "RAILS_LOG_TO_STDOUT=1" && set "RAILS_SERVE_STATIC_FILES=1" && bundle exec rails server -b 127.0.0.1 -p %PORT%`}},
		{name: "jekyll", files: files{"Gemfile": "gem \"jekyll\"", "_config.yml": ""}, plan: Plan{Port: 8080, StaticDir: "_site", BuildCmd: "bundle exec jekyll build"},
			want: []string{`COPY --from=build ["/app/_site/","/usr/share/nginx/html/"]`}, host: []string{" && JEKYLL_ENV=production bundle exec jekyll build"}},

		{name: ".NET with an exact SDK", files: files{"Shop.csproj": netWeb, "global.json": `{"sdk":{"version":"10.0.100"}}`}, want: []string{"FROM mcr.microsoft.com/dotnet/sdk:10.0.100 AS build", "FROM mcr.microsoft.com/dotnet/aspnet:10.0"}},
		{name: ".NET with an older SDK that may be newer", files: files{"Shop.csproj": netWeb, "global.json": `{"sdk":{"version":"8.0.100", "rollForward": "latestMajor"}}`}, want: []string{"FROM mcr.microsoft.com/dotnet/sdk:10.0 AS build"}},
		{name: ".NET with a newer SDK", files: files{"Shop.csproj": strings.Replace(netWeb, "10.0", "8.0", 1), "global.json": `{"sdk":{"rollForward":"latestFeature","version":"9.0.200"}}`},
			want: []string{"FROM mcr.microsoft.com/dotnet/sdk:9.0 AS build", "FROM mcr.microsoft.com/dotnet/aspnet:8.0"}},

		{name: "PHP with styles", files: files{"index.php": "", "package.json": `{"scripts":{"build":"vite build"}}`, "package-lock.json": ""}, plan: Plan{BuildCmd: "npm run build"},
			want: []string{"RUN npm ci"}, host: []string{"NODE_ENV= npm ci && npm run build"}, win: []string{`(set "NODE_ENV=" & npm ci) && npm run build`}},

		{name: "next standalone listens on this machine only", files: files{"package.json": `{"scripts":{"build":"next build"},"dependencies":{"next":"16"}}`, "next.config.js": "output: 'standalone'"},
			host: []string{"HOSTNAME=127.0.0.1 node .next/standalone/server.js"}, win: []string{`set "HOSTNAME=127.0.0.1" && node .next/standalone/server.js`}},
		{name: "fastify for this machine only", files: files{"package.json": `{"dependencies":{"fastify":"5"},` + pkgStart + `}`, "server.js": "app.listen({ port: 3000 })"}, note: "127.0.0.1"},
		{name: "fastify for everybody", files: files{"package.json": `{"dependencies":{"fastify":"5"},` + pkgStart + `}`, "server.js": "app.listen({ port: 3000, host: '0.0.0.0' })"}, note: "-"},
		{name: "an old lock file of pnpm", files: files{"package.json": "{" + pkgStart + "}", "pnpm-lock.yaml": "lockfileVersion: '6.0'\n" + strings.Repeat("#", maxFile)}, want: []string{"RUN npm install -g pnpm@8"}},
		{name: "a very old lock file of pnpm", files: files{"package.json": "{" + pkgStart + "}", "pnpm-lock.yaml": "lockfileVersion: 5.4\n"}, want: []string{"RUN npm install -g pnpm@7"}},
		{name: "yarn without node_modules", files: files{"package.json": `{"packageManager":"yarn@4.9.1","main":"server.js"}`, "server.js": "", "yarn.lock": ""}, plan: Plan{RunCmd: "yarn node server.js"}},
		{name: "yarn 4 with node_modules", files: files{"package.json": `{"packageManager":"yarn@4.9.1","main":"server.js"}`, "server.js": "", "yarn.lock": "", ".yarnrc.yml": "nodeLinker: node-modules\n"}, plan: Plan{RunCmd: "node server.js"}},
		{name: "nuxt pages", files: files{"package.json": `{"scripts":{"build":"nuxt generate"},"dependencies":{"nuxt":"4"}}`}, plan: Plan{Port: 8080, StaticDir: ".output/public"}},
		{name: "angular with a server", files: files{"package.json": `{"scripts":{"build":"ng build","start":"ng serve","serve:ssr:shop":"node dist/shop/server/server.mjs"},"dependencies":{"@angular/core":"20","@angular/ssr":"20"}}`}, plan: Plan{Port: 4000, RunCmd: "npm run serve:ssr:shop"}},

		{name: "rust packages are cached", files: files{"Cargo.toml": cargo, "Cargo.lock": "", "src/main.rs": `"PORT"`}, want: []string{`COPY ["Cargo.toml","Cargo.lock","./"]`,
			"RUN mkdir -p src && echo 'fn main() {}' > src/main.rs && (cargo build --release && cargo clean --release -p shop || rm -rf target) && rm -rf src"}},
		{name: "a rust workspace is not", files: files{"Cargo.toml": cargo + "[workspace]\n", "src/main.rs": `"PORT"`}, never: "cargo clean"},
		{name: "gradle packages are cached", files: files{"build.gradle": "", "settings.gradle": "", "gradlew": "", "gradle/wrapper/gradle-wrapper.jar": ""},
			want: []string{`COPY ["gradle/","./gradle/"]`, `COPY ["build.gradle","settings.gradle","gradlew","./"]`, "ENV GRADLE_USER_HOME=/opt/gradle-home"}},
		{name: "quarkus", files: files{"pom.xml": "<groupId>io.quarkus</groupId>"}, note: "-jar target/quarkus-app/quarkus-run.jar"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := Detect(project(t, c.files))
			if err != nil {
				t.Fatal(err)
			}
			if w := c.plan; (w.Port != 0 && w.Port != p.Port) || (w.BuildCmd != "" && w.BuildCmd != p.BuildCmd) || (w.RunCmd != "" && w.RunCmd != p.RunCmd) || (w.StaticDir != "" && w.StaticDir != p.StaticDir) {
				t.Errorf("port=%d static=%q\nbuild=%s\nrun=%s", p.Port, p.StaticDir, p.BuildCmd, p.RunCmd)
			}
			text, err := p.Dockerfile(core.App{})
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range c.want {
				if !slices.Contains(strings.Split(text, "\n"), line) {
					t.Errorf("missing %q in\n%s", line, text)
				}
			}
			if c.never != "" && strings.Contains(text, c.never) {
				t.Errorf("%q must not be in\n%s", c.never, text)
			}
			for goos, parts := range map[string][]string{"linux": c.host, "windows": c.win} {
				h := p.OnHost(goos)
				for _, part := range parts {
					if !strings.Contains(h.Build+"\n"+h.Run, part) {
						t.Errorf("missing %q on %s in\n%s\n%s", part, goos, h.Build, h.Run)
					}
				}
			}
			var notes strings.Builder
			for _, n := range p.Notes {
				if n.EN == "" || n.TR == "" {
					t.Errorf("note without both languages: %+v", n)
				}
				notes.WriteString(n.EN + "\n")
			}
			if c.note == "-" {
				if strings.Contains(notes.String(), "no list of the packages") || strings.Contains(notes.String(), "127.0.0.1") {
					t.Errorf("notes: %s", notes.String())
				}
			} else if !strings.Contains(notes.String(), c.note) {
				t.Errorf("notes: %s", notes.String())
			}
		})
	}
}

func TestHugoIsExplained(t *testing.T) {
	p, err := Detect(project(t, files{"hugo.toml": "", "content/a.md": ""}))
	if err != nil || len(p.Notes) != 1 || !strings.Contains(p.Notes[0].EN, hugo) {
		t.Errorf("%+v %v", p.Notes, err)
	}
}

// The order in which nginx looks for a page: a folder without index.html must not hide blog.html.
func TestPagesOrder(t *testing.T) {
	p, err := Detect(project(t, files{"index.html": ""}))
	if err != nil {
		t.Fatal(err)
	}
	text, err := p.Dockerfile(core.App{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"location / { try_files $uri $uri.html $uri/index.html =404; }", `if (-f $request_filename/index.html) { rewrite ^(.*[^/])$ $1/ redirect; }`} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if strings.Index(text, "if (-f") > strings.Index(text, "location / {") {
		t.Error("the redirect must stand in the server block: inside a location it would switch try_files off")
	}
}

// The build of an app with NODE_ENV=production needs its development packages, and only the install may see
// a different value.
func TestInstallIgnoresNodeEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("runs the commands for Unix")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\necho \"$*=$NODE_ENV\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pkg := `{"scripts":{"build":"x"},"devDependencies":{"vite":"7"}}`
	for name, f := range map[string]files{"node": {"package.json": pkg, "package-lock.json": ""}, "php": {"index.php": "", "package.json": pkg, "package-lock.json": ""}} {
		p, err := Detect(project(t, f))
		if err != nil {
			t.Fatal(err)
		}
		c := exec.Command("/bin/sh", "-c", p.OnHost(runtime.GOOS).Build)
		c.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "NODE_ENV=production"}
		if out, err := c.CombinedOutput(); err != nil || string(out) != "ci=\nrun build=production\n" {
			t.Errorf("%s: %q %v", name, out, err)
		}
	}
}

// Every shell line this package writes must be one the shell understands.
func TestShellLines(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a Unix shell")
	}
	form := regexp.MustCompile(`(?m)^RUN ([^\[].*)$`)
	for _, c := range projects {
		p, err := Detect(project(t, c.files))
		if err != nil {
			t.Fatal(err)
		}
		text, err := p.Dockerfile(core.App{})
		if err != nil {
			t.Fatal(err)
		}
		h := p.OnHost("linux")
		script := []string{p.BuildCmd, p.RunCmd, h.Build, h.Run}
		for _, m := range form.FindAllStringSubmatch(text, -1) {
			script = append(script, m[1])
		}
		if out, err := exec.Command("/bin/sh", "-n", "-c", strings.Join(script, "\n")).CombinedOutput(); err != nil {
			t.Errorf("%s: %s", c.name, out)
		}
	}
}

func TestPHPRouter(t *testing.T) {
	php, err := exec.LookPath("php")
	if err != nil {
		t.Skip("needs PHP")
	}
	file := filepath.Join(t.TempDir(), "router.php")
	if err := os.WriteFile(file, []byte(phpRouter), 0o600); err != nil {
		t.Fatal(err)
	}
	for uri, hidden := range map[string]bool{
		"/.env": true, "/%2eenv": true, "/a/.git/config": true, `/a\.env`: true, "/.gocker-router.php": true, "/.env?x": true, "/.well-knownx": true,
		"/": false, "/index.php?x=/.a": false, "/a.b/c.css": false, "/.well-known/acme": false,
	} {
		out, err := exec.Command(php, "-r", `$_SERVER["REQUEST_URI"] = $argv[1]; echo var_export(include $argv[2], true);`, "--", uri, file).Output()
		if err != nil || string(out) != map[bool]string{true: "true", false: "false"}[hidden] {
			t.Errorf("%s: %s %v", uri, out, err)
		}
	}
}
