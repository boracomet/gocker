package build

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// page is one address that is asked for once the app answers.
type page struct {
	path   string
	status int    // 0 = anything but 200
	text   string // part of the page, or the start of the address it leads to
}

const (
	pyPage = `
import os
from http.server import BaseHTTPRequestHandler, HTTPServer
class Page(BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(TEXT.encode())
HTTPServer(("0.0.0.0", int(os.environ["PORT"])), Page).serve_forever()
`
	nodePage = "require('http').createServer((q, r) => r.end(TEXT)).listen(process.env.PORT)\n"
	javaPage = `import com.sun.net.httpserver.HttpServer;
import java.net.InetSocketAddress;

public class App {
    public static void main(String[] args) throws Exception {
        var server = HttpServer.create(new InetSocketAddress(Integer.getInteger("server.port")), 0);
        server.createContext("/", x -> {
            byte[] text = "java works".getBytes();
            x.sendResponseHeaders(200, text.length);
            x.getResponseBody().write(text);
            x.close();
        });
        server.start();
    }
}
`
	netProgram = `var app = WebApplication.CreateBuilder(args).Build();
app.UseStaticFiles();
app.MapGet("/", (IConfiguration c) => c["Greeting"] ?? "no settings");
app.Run();
`
	msLock = "sha512-6FlzubTLZG3J2a/NVCAleEhjzq5oxgHyaCU9yYXvcLsvoVaHJq/s5xXI6/XXP6tz7R9xAOtHnSO/tXtF3WRTlA=="
)

func netProject(target string) string {
	return `<Project Sdk="Microsoft.NET.Sdk.Web"><PropertyGroup><TargetFramework>` + target + `</TargetFramework><ImplicitUsings>enable</ImplicitUsings></PropertyGroup></Project>`
}

// realProjects are as small as possible, but complete: their recipes need nothing that is not here.
var realProjects = []struct {
	name    string
	files   files
	root    string   // the app's folder
	env     []string // variables the app gets when it starts; the build never sees them
	offline []string // hosts it cannot reach while it runs
	log     string   // must not be in the output of the build
	pages   []page
}{
	{name: "go", files: files{"go.mod": "module shop\n\ngo 1.23\n", "main.go": `package main

import (
	"fmt"
	"net/http"
	"os"
)

func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "go works") })
	panic(http.ListenAndServe(":"+os.Getenv("PORT"), nil))
}
`}, pages: []page{{"/", 200, "go works"}}},

	{name: "rust", files: files{"Cargo.toml": "[package]\nname = \"shop\"\nversion = \"1.0.0\"\nedition = \"2021\"\n\n[dependencies]\nitoa = \"=1.0.14\"\n", "src/main.rs": `use std::{env, io::{Read, Write}, net::TcpListener};

fn main() {
    let port = env::var("PORT").unwrap();
    for stream in TcpListener::bind(format!("0.0.0.0:{port}")).unwrap().incoming() {
        let mut stream = stream.unwrap();
        let _ = stream.read(&mut [0; 1024]);
        let text = format!("rust works {}", itoa::Buffer::new().format(42));
        let _ = write!(stream, "HTTP/1.1 200 OK\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{text}", text.len());
    }
}
`}, pages: []page{{"/", 200, "rust works 42"}}},

	{name: "php", files: files{"index.php": `<?php echo "php works";`, ".env": "DB_PASSWORD=x", "package.json": `{"name":"shop","version":"1.0.0","scripts":{"build":"node build.js"}}`,
		"package-lock.json": `{"name":"shop","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"shop","version":"1.0.0"}}}`,
		"build.js":          "require('fs').writeFileSync('site.css', '/* built */')\n"},
		pages: []page{{"/", 200, "php works"}, {"/any/route", 200, "php works"}, {"/site.css", 200, "built"}, {"/.env", 0, ""}, {"/%2eenv", 0, ""}, {"/.gocker.Dockerfile", 0, ""}}},

	{name: "ruby", files: files{"Gemfile": "source \"https://rubygems.org\"\ngem \"rack\", \"3.1.8\"\ngem \"puma\", \"6.5.0\"\n",
		"config.ru": "run ->(env) { [200, { \"content-type\" => \"text/plain\" }, [\"ruby works\"]] }\n"}, pages: []page{{"/", 200, "ruby works"}}},

	{name: "rails 7.0 with yarn", env: []string{"SECRET_KEY_BASE=only-when-it-runs"}, files: files{
		"Gemfile":  "source \"https://rubygems.org\"\nruby \"~> 3.3.0\"\ngem \"railties\", \"7.0.8.7\"\ngem \"sprockets-rails\", \"3.5.2\"\ngem \"jsbundling-rails\", \"1.3.1\"\ngem \"concurrent-ruby\", \"1.3.4\"\ngem \"puma\", \"6.5.0\"\n",
		"Rakefile": "require_relative \"config/application\"\nRails.application.load_tasks\n", "config.ru": "require_relative \"config/environment\"\nrun Rails.application\n",
		"bin/rails":             "#!/usr/bin/env ruby\nAPP_PATH = File.expand_path(\"../config/application\", __dir__)\nrequire_relative \"../config/boot\"\nrequire \"rails/commands\"\n",
		"config/boot.rb":        "ENV[\"BUNDLE_GEMFILE\"] ||= File.expand_path(\"../Gemfile\", __dir__)\nrequire \"bundler/setup\"\n",
		"config/environment.rb": "require_relative \"application\"\nRails.application.initialize!\n",
		"config/application.rb": `require_relative "boot"
require "logger"
require "rails"
require "action_controller/railtie"
require "sprockets/railtie"
Bundler.require(*Rails.groups)
class Shop < Rails::Application
  config.load_defaults 7.0
  config.eager_load = true
  config.hosts.clear
  config.assets.compile = false
  config.public_file_server.enabled = true
end
`,
		"config/routes.rb":              "Rails.application.routes.draw { root to: ->(_) { [200, {}, [\"rails works \" + ActionController::Base.helpers.asset_path(\"application.js\")]] } }\n",
		"app/assets/config/manifest.js": "//= link_tree ../builds\n", "app/assets/builds/.keep": "", "tmp/.keep": "", "log/.keep": "",
		"package.json": `{"name":"shop","version":"1.0.0","license":"MIT","scripts":{"build":"echo 'built()' > app/assets/builds/application.js"}}`, "yarn.lock": "# yarn lockfile v1\n\n\n"},
		pages: []page{{"/", 200, "rails works /assets/application-"}}},

	{name: "jekyll", files: files{"Gemfile": "source \"https://rubygems.org\"\ngem \"jekyll\", \"4.4.1\"\n", "_config.yml": "title: Shop\n", "index.md": "---\n---\n**jekyll works**\n"},
		pages: []page{{"/", 200, "<strong>jekyll works</strong>"}}},

	{name: "python with a package from git", files: files{"requirements.txt": "itsdangerous @ git+https://github.com/pallets/itsdangerous@2.2.0\nflask==3.1.0\n",
		"app.py": "from flask import Flask\napp = Flask(__name__)\n\n@app.get(\"/\")\ndef home():\n    return \"flask works\"\n"}, pages: []page{{"/", 200, "flask works"}}},

	{name: "django", env: []string{"SECRET_KEY=only-when-it-runs"}, files: files{"requirements.txt": "Django==5.1.4\nwhitenoise==6.8.2\ngunicorn==23.0.0\n",
		"manage.py":        "import os, sys\nos.environ.setdefault(\"DJANGO_SETTINGS_MODULE\", \"shop.settings\")\nfrom django.core.management import execute_from_command_line\nexecute_from_command_line(sys.argv)\n",
		"shop/__init__.py": "", "shop/wsgi.py": "import os\nfrom django.core.wsgi import get_wsgi_application\nos.environ.setdefault(\"DJANGO_SETTINGS_MODULE\", \"shop.settings\")\napplication = get_wsgi_application()\n",
		"shop/urls.py": "from django.http import HttpResponse\nfrom django.urls import path\nurlpatterns = [path(\"\", lambda request: HttpResponse(\"django works\"))]\n",
		"shop/settings.py": `import os
from pathlib import Path
BASE_DIR = Path(__file__).resolve().parent.parent
SECRET_KEY = os.environ["SECRET_KEY"]
ALLOWED_HOSTS = ["*"]
ROOT_URLCONF = "shop.urls"
INSTALLED_APPS = ["django.contrib.staticfiles"]
MIDDLEWARE = ["whitenoise.middleware.WhiteNoiseMiddleware"]
STATIC_URL = "/static/"
STATICFILES_DIRS = [BASE_DIR / "styles"]
STATIC_ROOT = BASE_DIR / "collected"
`, "styles/site.css": "/* a style */"}, pages: []page{{"/", 200, "django works"}, {"/static/site.css", 200, "a style"}}},

	{name: "django with styles from node", env: []string{"SECRET_KEY=only-when-it-runs"}, files: files{"requirements.txt": "Django==5.1.4\nwhitenoise==6.8.2\ngunicorn==23.0.0\n",
		"manage.py":        "import os, sys\nos.environ.setdefault(\"DJANGO_SETTINGS_MODULE\", \"shop.settings\")\nfrom django.core.management import execute_from_command_line\nexecute_from_command_line(sys.argv)\n",
		"shop/__init__.py": "", "shop/wsgi.py": "import os\nfrom django.core.wsgi import get_wsgi_application\nos.environ.setdefault(\"DJANGO_SETTINGS_MODULE\", \"shop.settings\")\napplication = get_wsgi_application()\n",
		"shop/urls.py": "from django.http import HttpResponse\nfrom django.urls import path\nurlpatterns = [path(\"\", lambda request: HttpResponse(\"django works\"))]\n",
		"shop/settings.py": `import os
from pathlib import Path
BASE_DIR = Path(__file__).resolve().parent.parent
SECRET_KEY = os.environ["SECRET_KEY"]
ALLOWED_HOSTS = ["*"]
ROOT_URLCONF = "shop.urls"
INSTALLED_APPS = ["django.contrib.staticfiles"]
MIDDLEWARE = ["whitenoise.middleware.WhiteNoiseMiddleware"]
STATIC_URL = "/static/"
STATICFILES_DIRS = [BASE_DIR / "styles"]
STATIC_ROOT = BASE_DIR / "collected"
`, "styles/keep.txt": "", "package.json": `{"private":true,"scripts":{"build":"node build.js"},"dependencies":{"ms":"2.1.3"}}`, "build.js": "require('fs').writeFileSync('styles/site.css', '/* made by node ' + require('ms')('2 days') + ' */')"}, pages: []page{{"/", 200, "django works"}, {"/static/site.css", 200, "made by node 172800000"}}},
	{name: "python with uv and an exact version", files: files{"pyproject.toml": "[project]\nname = \"shop\"\nversion = \"1.0.0\"\nrequires-python = \"==3.12.4\"\ndependencies = []\n",
		"uv.lock": "version = 1\nrevision = 3\nrequires-python = \"==3.12.4\"\n\n[[package]]\nname = \"shop\"\nversion = \"1.0.0\"\nsource = { virtual = \".\" }\n",
		"main.py": "import platform\nTEXT = \"uv works \" + platform.python_version()\n" + pyPage}, pages: []page{{"/", 200, "uv works 3.12.4"}}},

	{name: "python with pyproject only", files: files{"pyproject.toml": "[project]\nname = \"shop\"\nversion = \"1.0.0\"\nrequires-python = \">=3.10\"\ndependencies = [\"fastapi==0.115.6\"]\n",
		"app/__init__.py": "", "app/main.py": "from fastapi import FastAPI\napp = FastAPI()\n\n@app.get(\"/\")\ndef home():\n    return \"fastapi works\"\n", "alembic/__init__.py": ""}, pages: []page{{"/", 200, "fastapi works"}}},

	{name: "python with poetry", files: files{"pyproject.toml": "[tool.poetry]\npackage-mode = false\n\n[tool.poetry.dependencies]\npython = \">=3.12,<4.0\"\nitsdangerous = \"2.2.0\"\n",
		"main.py": "import itsdangerous\nTEXT = \"poetry works \" + itsdangerous.Signer.__name__\n" + pyPage}, pages: []page{{"/", 200, "poetry works Signer"}}},

	{name: "python with pipenv", files: files{"Pipfile": "[[source]]\nurl = \"https://pypi.org/simple\"\nverify_ssl = true\nname = \"pypi\"\n\n[packages]\nitsdangerous = \"==2.2.0\"\n\n[requires]\npython_version = \"3.13\"\n",
		"Pipfile.lock": `{"_meta":{"hash":{"sha256":"0"},"pipfile-spec":6,"requires":{"python_version":"3.13"},"sources":[{"name":"pypi","url":"https://pypi.org/simple","verify_ssl":true}]},"default":{"itsdangerous":{"index":"pypi","version":"==2.2.0"}},"develop":{}}`,
		"main.py":      "import itsdangerous\nTEXT = \"pipenv works \" + itsdangerous.Signer.__name__\n" + pyPage}, pages: []page{{"/", 200, "pipenv works Signer"}}},

	{name: "node with a package from git", files: files{"package.json": `{"name":"shop","version":"1.0.0","engines":{"node":">=20 <23"},"scripts":{"start":"node server.js"},"dependencies":{"ms":"github:vercel/ms#2.1.3"}}`,
		"server.js": "const TEXT = 'node works ' + require('ms')(60000) + process.version\n" + nodePage}, pages: []page{{"/", 200, "node works 1mv22."}}},

	{name: "an old pnpm lock file", files: files{"package.json": `{"name":"shop","version":"1.0.0","scripts":{"start":"node server.js"},"dependencies":{"ms":"2.1.3"}}`,
		"pnpm-lock.yaml": "lockfileVersion: '6.0'\n\nsettings:\n  autoInstallPeers: true\n  excludeLinksFromLockfile: false\n\ndependencies:\n  ms:\n    specifier: 2.1.3\n    version: 2.1.3\n\npackages:\n\n  /ms@2.1.3:\n    resolution: {integrity: " + msLock + "}\n    dev: false\n",
		"server.js":      "const TEXT = 'pnpm works ' + require('ms')(60000)\n" + nodePage}, pages: []page{{"/", 200, "pnpm works 1m"}}},

	// Yarn must neither fetch itself nor the packages when the app starts.
	{name: "yarn 4 without node_modules", offline: []string{"repo.yarnpkg.com", "registry.yarnpkg.com", "registry.npmjs.org"},
		files: files{"package.json": `{"name":"shop","version":"1.0.0","packageManager":"yarn@4.9.1","scripts":{"start":"node server.js"},"dependencies":{"ms":"2.1.3"}}`,
			"server.js": "const TEXT = 'yarn works ' + require('ms')(60000)\n" + nodePage}, pages: []page{{"/", 200, "yarn works 1m"}}},

	{name: "bun", files: files{"package.json": `{"name":"shop","version":"1.0.0","packageManager":"bun@1.2.0","dependencies":{"ms":"2.1.3"}}`,
		"server.ts": "import ms from 'ms'\nBun.serve({ port: Number(process.env.PORT), hostname: '0.0.0.0', fetch: () => new Response('bun works ' + ms(60000)) })\n"}, pages: []page{{"/", 200, "bun works 1m"}}},

	{name: "an app in a workspace", root: "apps/web", files: files{"package.json": `{"name":"root","private":true,"workspaces":["apps/*","packages/*"]}`,
		"package-lock.json":        `{"name":"root","lockfileVersion":3,"requires":true,"packages":{"":{"name":"root","workspaces":["apps/*","packages/*"]},"apps/web":{"version":"1.0.0","dependencies":{"@acme/ui":"*"}},"node_modules/@acme/ui":{"resolved":"packages/ui","link":true},"node_modules/web":{"resolved":"apps/web","link":true},"packages/ui":{"name":"@acme/ui","version":"1.0.0"}}}`,
		"packages/ui/package.json": `{"name":"@acme/ui","version":"1.0.0","main":"index.js"}`, "packages/ui/index.js": "module.exports = 'shared'\n",
		"apps/web/package.json": `{"name":"web","version":"1.0.0","scripts":{"build":"node build.js","start":"node server.js"},"dependencies":{"@acme/ui":"*"}}`,
		"apps/web/build.js":     "require('fs').writeFileSync('built.txt', require('@acme/ui') + ' and built')\n",
		"apps/web/server.js":    "const TEXT = 'workspace works ' + require('fs').readFileSync('built.txt')\n" + nodePage}, pages: []page{{"/", 200, "workspace works shared and built"}}},

	{name: "deno", files: files{"deno.json": "{}", "main.ts": "export default { fetch: () => new Response('deno works') }\n"}, pages: []page{{"/", 200, "deno works"}}},

	{name: "java with maven", files: files{"src/main/java/App.java": javaPage, "pom.xml": `<project xmlns="http://maven.apache.org/POM/4.0.0">
  <modelVersion>4.0.0</modelVersion>
  <groupId>shop</groupId>
  <artifactId>shop</artifactId>
  <version>1.0</version>
  <properties>
    <maven.compiler.release>21</maven.compiler.release>
    <project.build.sourceEncoding>UTF-8</project.build.sourceEncoding>
  </properties>
  <build><plugins><plugin>
    <groupId>org.apache.maven.plugins</groupId>
    <artifactId>maven-jar-plugin</artifactId>
    <version>3.4.2</version>
    <configuration><archive><manifest><mainClass>App</mainClass></manifest></archive></configuration>
  </plugin></plugins></build>
</project>
`}, pages: []page{{"/", 200, "java works"}}},

	{name: "java with gradle", log: "What went wrong", files: files{"src/main/java/App.java": javaPage, "settings.gradle": "rootProject.name = 'shop'\n",
		"build.gradle": "plugins { id 'java' }\nrepositories { mavenCentral() }\ndependencies { implementation 'org.slf4j:slf4j-api:2.0.16' }\njar { manifest { attributes 'Main-Class': 'App' } }\n"}, pages: []page{{"/", 200, "java works"}}},

	{name: "dotnet in a folder, with an exact SDK", files: files{"Shop/Shop.csproj": netProject("net10.0"), "Shop/Program.cs": netProgram, "Shop/appsettings.json": `{"Greeting":"dotnet works"}`, "Shop/wwwroot/site.css": "/* a style */",
		"global.json": `{"sdk":{"version":"10.0.100"}}`}, pages: []page{{"/", 200, "dotnet works"}, {"/site.css", 200, "a style"}}},
	{name: "an old dotnet", files: files{"Shop.csproj": netProject("net6.0"), "Program.cs": netProgram, "appsettings.json": `{"Greeting":"dotnet 6 works"}`}, pages: []page{{"/", 200, "dotnet 6 works"}}},

	{name: "go in a folder of its own", files: files{"go.mod": "module shop\n\ngo 1.24\n", "words/words.go": "package words\n\nconst Hello = \"go in a folder works\"\n",
		"server/main.go": "package main\n\nimport (\n\t\"fmt\"\n\t\"net/http\"\n\t\"os\"\n\n\t\"shop/words\"\n)\n\nfunc main() {\n\thttp.HandleFunc(\"/\", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, words.Hello) })\n\tpanic(http.ListenAndServe(\":\"+os.Getenv(\"PORT\"), nil))\n}\n"}, pages: []page{{"/", 200, "go in a folder works"}}},
	{name: "fastapi made in a function, under src", files: files{"requirements.txt": "fastapi==0.115.6\n", "src/shop/__init__.py": "", "src/shop/words.py": "HELLO = \"fastapi under src works\"\n",
		"src/shop/main.py": "from fastapi import FastAPI\nfrom shop.words import HELLO\n\ndef create_app():\n    app = FastAPI()\n\n    @app.get(\"/\")\n    def home():\n        return HELLO\n\n    return app\n"}, pages: []page{{"/", 200, "fastapi under src works"}}},
	{name: "dotnet deep under src", files: files{"src/Company/Api/Api.csproj": netProject("net10.0"), "src/Company/Api/Program.cs": netProgram, "src/Company/Api/appsettings.json": `{"Greeting":"deep dotnet works"}`}, pages: []page{{"/", 200, "deep dotnet works"}}},
	{name: "pages beside a formatter", files: files{"index.html": "home", "package.json": `{"private":true,"devDependencies":{"prettier":"3"}}`}, pages: []page{{"/", 200, "home"}}},

	{name: "next with a handler in Go", files: files{
		"package.json":    `{"name":"shop","version":"1.0.0","private":true,"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16.5.3","react":"19.3.1","react-dom":"19.3.1"}}`,
		"next.config.mjs": "export default { experimental: { goRoutes: true } }\n",
		"app/layout.js":   "export default function Layout({ children }) { return <html><body>{children}</body></html> }\n",
		"app/page.js":     "export default function Page() { return <p>next works</p> }\n",
		"go.mod":          "module shop\n\ngo 1.24\n\nrequire github.com/google/uuid v1.6.0\n",
		"go.sum":          "github.com/google/uuid v1.6.0 h1:NIvaJDMOsjHA8n1jAhLSgzrAzy1Hgr+hNrb57e+94F0=\ngithub.com/google/uuid v1.6.0/go.mod h1:TIyPZe4MgqvfeYDBFedMoGGpEw/LqOeaOT+nhxU+yHo=\n",
		"app/api/hello/route.go": `package route

import (
	"fmt"
	"net/http"

	"github.com/google/uuid"
)

func GET(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "go in next works ", uuid.Nil) }
`}, pages: []page{{"/", 200, "next works"}, {"/api/hello", 200, "go in next works 00000000-0000"}}},

	{name: "pages", files: files{"index.html": "home", "404.html": "not here", "blog.html": "the blog", "blog/first.html": "first post", "docs/index.html": "the docs", ".env": "SECRET=x"},
		pages: []page{{"/", 200, "home"}, {"/blog", 200, "the blog"}, {"/blog/first", 200, "first post"}, {"/docs", 302, "/docs/"}, {"/docs?a=b", 302, "/docs/?a=b"}, {"/docs/", 200, "the docs"}, {"/none", 404, "not here"}, {"/.env", 0, ""}}},
}

// TestRealRecipes builds and starts one tiny project for every language. Without the variable it only checks
// that each is recognised. The images need several gigabytes and it takes long, so it is meant for CI:
//
//	GOCKER_RECIPE_TEST=1 go test -run TestRealRecipes -timeout 90m ./internal/build/
func TestRealRecipes(t *testing.T) {
	for _, c := range realProjects {
		t.Run(c.name, func(t *testing.T) {
			folder, p, err := Find(t.Context(), project(t, c.files), core.App{RootDir: c.root})
			if err != nil {
				t.Fatal(err)
			}
			text, err := p.Dockerfile(core.App{})
			if err != nil {
				t.Fatal(err)
			}
			if os.Getenv("GOCKER_RECIPE_TEST") != "1" {
				t.Skip("set GOCKER_RECIPE_TEST=1 to build and run it with the Docker of this machine")
			}
			file := filepath.Join(folder, ".gocker.Dockerfile") // the name the driver uses
			if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			image := "gocker-recipe-test:" + core.NewID("t")
			t.Cleanup(func() { _, _ = docker("image", "rm", "--force", image) })
			out, err := docker("build", "--progress=plain", "--tag", image, "--file", file, folder)
			if err != nil {
				t.Fatalf("build: %v\n%s\n%s", err, text, out)
			}
			if c.log != "" && strings.Contains(out, c.log) {
				t.Errorf("%q in the output of the build:\n%s", c.log, out)
			}
			args := []string{"run", "--detach", "--init", "--publish", "127.0.0.1::" + strconv.Itoa(p.Port)}
			for _, kv := range c.env {
				args = append(args, "--env", kv)
			}
			for _, host := range c.offline {
				args = append(args, "--add-host", host+":127.0.0.1")
			}
			out, err = docker(append(args, image)...)
			if err != nil {
				t.Fatalf("run: %v\n%s", err, out)
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			id := lines[len(lines)-1] // warnings come first
			t.Cleanup(func() { _, _ = docker("rm", "--force", "--volumes", id) })
			addr, err := docker("port", id, strconv.Itoa(p.Port)+"/tcp")
			if err != nil {
				t.Fatalf("port: %v\n%s", err, addr)
			}
			checkPages(t, "http://"+strings.TrimSpace(addr), c.pages)
			if t.Failed() {
				logs, _ := docker("logs", id)
				t.Logf("%s\noutput of the app:\n%s", text, logs)
			}
		})
	}
}

func docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, "docker", args...)
	c.Env = append(os.Environ(), "DOCKER_BUILDKIT=1")
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	return out.String(), err
}

func checkPages(t *testing.T, base string, pages []page) {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ask := func(path string) (int, string, error) {
		res, err := client.Get(base + path)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if to := res.Header.Get("Location"); to != "" {
			return res.StatusCode, to, err
		}
		return res.StatusCode, string(body), err
	}
	ready := errors.New("no time left")
	for end := time.Now().Add(90 * time.Second); ready != nil && time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		_, _, ready = ask("/")
	}
	if ready != nil {
		t.Errorf("the app never answered: %v", ready)
		return
	}
	for _, p := range pages {
		status, text, err := ask(p.path)
		if err != nil || (p.status != 0 && status != p.status) || (p.status == 0 && status == 200) || !strings.Contains(text, p.text) {
			t.Errorf("%s: %d %q %v, want %d with %q", p.path, status, text[:min(len(text), 300)], err, p.status, p.text)
		}
	}
}
