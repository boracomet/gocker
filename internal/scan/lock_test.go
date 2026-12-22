package scan

import (
	"fmt"
	"strings"
	"testing"
)

func TestLockFiles(t *testing.T) {
	for name, c := range map[string]struct {
		file, text string
		want       string // ecosystem name version line [dev]
		loose      bool
	}{
		"go.mod": {"go.mod", `module example.com/shop

go 1.24.2

toolchain go1.25.1 // newer

require (
	github.com/gin-gonic/gin v1.9.0
	"golang.org/x/net" v0.7.0 // indirect
	github.com/old/lib v1.0.0
	github.com/own/lib v1.0.0
	github.com/bad/lib v1.2.0
	github.com/one/lib v1.0.0
	github.com/docker/docker v24.0.5+incompatible
)

require rsc.io/quote v1.5.2

exclude github.com/bad/lib v1.2.0

replace github.com/old/lib => github.com/new/lib v1.4.0

replace (
	github.com/own/lib v1.0.0 => ../lib
	github.com/one/lib v0.9.0 => ./elsewhere
)
`, `Go stdlib 1.25.1 5
Go github.com/gin-gonic/gin 1.9.0 8
Go golang.org/x/net 0.7.0 9
Go github.com/new/lib 1.4.0 10
Go github.com/one/lib 1.0.0 13
Go github.com/docker/docker 24.0.5+incompatible 14
Go rsc.io/quote 1.5.2 17`, false},
		"go.mod names only a language version": {"go.mod", "module x\ngo 1.24\n", "", false},
		"go.mod with a preview":                {"go.mod", "module x\ngo 1.25rc2\n", "Go stdlib 1.25.0-rc.2 2", false},
		"package-lock 1": {"package-lock.json", `{
  "name": "shop", "lockfileVersion": 1, "requires": true,
  "dependencies": {
    "express": {
      "version": "4.17.1",
      "requires": { "qs": "6.7.0" },
      "dependencies": {
        "qs": { "version": "6.7.0" }
      }
    },
    "jest": { "version": "26.0.0", "dev": true },
    "nice": { "version": "npm:real-name@2.0.0" },
    "own": { "version": "file:../own" },
    "fork": { "version": "git+ssh://git@github.com/a/fork.git#abc" }
  }
}`, `npm qs 6.7.0 8
npm express 4.17.1 4
npm jest 26.0.0 11 dev
npm real-name 2.0.0 12`, false},
		"package-lock 2": {"web/package-lock.json", `{
  "lockfileVersion": 2,
  "packages": {
    "": { "name": "shop", "version": "1.0.0", "license": "MIT" },
    "node_modules/@scope/a": { "version": "1.0.0", "resolved": "https://registry.npmjs.org/x.tgz", "dev": true },
    "node_modules/b": {
      "version": "2.0.0",
      "license": { "type": "MIT" }
    },
    "node_modules/b/node_modules/c": { "version": "3.0.0" },
    "node_modules/other": { "name": "real", "version": "4.0.0" },
    "node_modules/ui": { "resolved": "packages/ui", "link": true },
    "packages/ui": { "version": "9.9.9" },
    "node_modules/git": { "version": "1.1.1", "resolved": "git+ssh://git@github.com/a/b.git#1" }
  },
  "dependencies": { "b": { "version": "2.0.0" }, "twice": { "version": "1.0.0" } }
}`, `npm @scope/a 1.0.0 5 dev
npm b 2.0.0 6
npm c 3.0.0 10
npm real 4.0.0 11`, false},
		"shrinkwrap 3": {"npm-shrinkwrap.json", `{"lockfileVersion": 3, "packages": {"node_modules/b": {"version": "2.0.0"}}}`, "npm b 2.0.0 1", false},
		"pnpm 5": {"pnpm-lock.yaml", `lockfileVersion: 5.4

specifiers:
  react: ^17.0.0

packages:

  /@babel/core/7.12.3:
    resolution: {integrity: sha512-aaa}
    dependencies:
      debug: 4.3.1
    dev: true

  /react-dom/17.0.2_react@17.0.2:
    resolution: {integrity: sha512-bbb}
    dev: false
`, `npm @babel/core 7.12.3 8 dev
npm react-dom 17.0.2 14`, false},
		"pnpm 6": {"pnpm-lock.yaml", `lockfileVersion: '6.0'

packages:

  /@babel/core@7.12.3(supports-color@8.0.0):
    resolution: {integrity: sha512-aaa}
    dev: true

  /ms@2.0.0:
    resolution: {integrity: sha512-bbb}

  github.com/a/b/0123456:
    resolution: {tarball: https://codeload.github.com/a/b}
    dev: true
`, `npm @babel/core 7.12.3 5 dev
npm ms 2.0.0 9`, false},
		"pnpm 9": {"pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      '@scope/web':
        specifier: ^1.0.0
        version: 1.0.1(react@18.2.0)
      short:
        specifier: npm:long-name@^2
        version: long-name@2.0.0
      ui:
        specifier: workspace:*
        version: link:packages/ui
    devDependencies:
      vite:
        specifier: ^4.0.0
        version: 4.0.0

packages:

  '@scope/web@1.0.1':
    resolution: {integrity: sha512-aaa}
    peerDependencies:
      react: '*'

  esbuild@0.16.0:
    resolution: {integrity: sha512-bbb}

  long-name@2.0.0:
    resolution: {integrity: sha512-ccc}

  react@18.2.0:
    resolution: {integrity: sha512-ddd}

  vite@4.0.0:
    resolution: {integrity: sha512-eee}

snapshots:

  '@scope/web@1.0.1(react@18.2.0)':
    dependencies:
      react: 18.2.0

  esbuild@0.16.0: {}

  long-name@2.0.0: {}

  react@18.2.0: {}

  vite@4.0.0:
    dependencies:
      esbuild: 0.16.0
`, `npm @scope/web 1.0.1 23
npm esbuild 0.16.0 28 dev
npm long-name 2.0.0 31
npm react 18.2.0 34
npm vite 4.0.0 37 dev`, false},
		"pnpm 9 that says too little": {"pnpm-lock.yaml", `lockfileVersion: '9.0'
importers:
  .:
    dependencies:
      a:
        specifier: ^1.0.0
        version: 1.0.0
packages:
  b@1.0.0:
    resolution: {integrity: sha512-aaa}
snapshots:
  b@1.0.0: {}
`, "npm b 1.0.0 9", false},
		"yarn classic": {"yarn.lock", `# yarn lockfile v1


"@babel/code-frame@^7.0.0", "@babel/code-frame@^7.10.4":
  version "7.12.11"
  resolved "https://registry.yarnpkg.com/x.tgz#abc"
  dependencies:
    version "9.9.9"

lodash@^4.17.15:
  version "4.17.15"

"short@npm:real-name@^1.0.0":
  version "1.0.5"

"fork@https://github.com/a/fork.git":
  version "3.0.0"

"range@>= 1.0 < 2":
  version "1.5.0"
`, `npm @babel/code-frame 7.12.11 4
npm lodash 4.17.15 10
npm real-name 1.0.5 13
npm range 1.5.0 19`, false},
		"yarn berry": {"yarn.lock", `# This file is generated by running "yarn install"

__metadata:
  version: 8
  cacheKey: 10

"@babel/core@npm:^7.0.0, @babel/core@npm:^7.1.0":
  version: 7.12.3
  resolution: "@babel/core@npm:7.12.3"
  dependencies:
    debug: "npm:^4.1.0"
  checksum: 10/abc
  languageName: node
  linkType: hard

"shop@workspace:.":
  version: 0.0.0-use.local
  resolution: "shop@workspace:."

"typescript@patch:typescript@npm%3A^5.1.0#optional!builtin<compat/typescript>":
  version: 5.1.6
  resolution: "typescript@patch:typescript@npm%3A5.1.6#optional!builtin<compat/typescript>::version=5.1.6&hash=5da071"
`, `npm @babel/core 7.12.3 7
npm typescript 5.1.6 20`, false},
		"requirements": {"requirements.txt", `# web
-r base.txt
--index-url https://pypi.org/simple
Flask_Login==0.5.0
requests[security] == 2.25.0 ; python_version < "4"
urllib3===1.26.4 # why
jinja2==2.11.2 \
    --hash=sha256:aaa \
    --hash=sha256:bbb
django>=3.0
numpy
six==1.*
pkg @ https://example.com/pkg.whl
`, `PyPI flask-login 0.5.0 4
PyPI requests 2.25.0 5
PyPI urllib3 1.26.4 6
PyPI jinja2 2.11.2 7`, true},
		"requirements for development": {"requirements-dev.txt", "pytest==6.0.0\n", "PyPI pytest 6.0.0 1 dev", false},
		"requirements folder":          {"requirements/base.txt", "Django==3.0\n", "PyPI django 3.0 1", false},
		"poetry": {"poetry.lock", `# This file is automatically @generated by Poetry 2.1.0

[[package]]
name = "requests"
version = "2.25.0"
description = "version = \"9\""
optional = false
groups = ["main", "dev"]
files = [
    {file = "requests.whl", hash = "sha256:aaa"},
]

[package.dependencies]
urllib3 = ">=1.21"
version = "1"

[[package]]
name = "pytest"
version = "6.0.0"
groups = ["dev"]

[[package]]
name = "black"
version = "20.8"
category = "dev"

[[package]]
name = "fork"
version = "1.0"

[package.source]
type = "git"
url = "https://github.com/a/fork"

[metadata]
lock-version = "2.1"
version = "3"
`, `PyPI requests 2.25.0 3
PyPI pytest 6.0.0 17 dev
PyPI black 20.8 22 dev`, false},
		"uv": {"uv.lock", `version = 1
requires-python = ">=3.12"

[[package]]
name = "anyio"
version = "4.0.0"
source = { registry = "https://pypi.org/simple" }
dependencies = [
    { name = "idna" },
]
wheels = [
    { url = "https://files.pythonhosted.org/x.whl", hash = "sha256:aaa" },
]

[[package]]
name = "idna"
version = "3.4"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "pytest"
version = "8.0.0"
source = { registry = "https://pypi.org/simple" }

[[package]]
name = "shop"
version = "0.1.0"
source = { virtual = "." }
dependencies = [
    { name = "anyio", marker = "sys_platform != 'win32'" },
]

[package.dev-dependencies]
dev = [
    { name = "pytest" },
]

[package.metadata]
requires-dist = [{ name = "anyio", specifier = ">=4" }]
`, `PyPI anyio 4.0.0 4
PyPI idna 3.4 15
PyPI pytest 8.0.0 20 dev`, false},
		"cargo": {"Cargo.lock", `version = 3

[[package]]
name = "shop"
version = "0.1.0"
dependencies = [
 "time",
]

[[package]]
name = "time"
version = "0.1.43"
source = "registry+https://github.com/rust-lang/crates.io-index"
checksum = "aaa"

[[package]]
name = "fork"
version = "0.2.0"
source = "git+https://github.com/a/fork#abc"
`, "crates.io time 0.1.43 10", false},
		"composer": {"composer.lock", `{
    "_readme": ["x"],
    "packages": [
        {
            "name": "symfony/http-kernel",
            "version": "v5.4.1",
            "require": { "php": ">=7.2" }
        },
        { "name": "own/tool", "version": "dev-main" }
    ],
    "packages-dev": [
        { "name": "phpunit/phpunit", "version": "9.5.0" }
    ],
    "aliases": []
}`, `Packagist symfony/http-kernel v5.4.1 5
Packagist phpunit/phpunit 9.5.0 12 dev`, false},
		"gemfile": {"Gemfile.lock", `GIT
  remote: https://github.com/a/fork
  specs:
    fork (1.0.0)

GEM
  remote: https://rubygems.org/
  specs:
    actionpack (6.0.0)
      rack (~> 2.0)
    nokogiri (1.13.9-x86_64-linux)
    rack (2.0.8)

PLATFORMS
  x86_64-linux

DEPENDENCIES
  rack (2.0.8)
`, `RubyGems actionpack 6.0.0 9
RubyGems nokogiri 1.13.9 11
RubyGems rack 2.0.8 12`, false},
		"nuget": {"packages.lock.json", `{
  "version": 1,
  "dependencies": {
    "net8.0": {
      "Newtonsoft.Json": { "type": "Direct", "requested": "[12.0.1, )", "resolved": "12.0.1", "contentHash": "a" },
      "shop.core": { "type": "Project", "dependencies": { "x": "[1.0.0, )" } }
    },
    "net9.0": {
      "Newtonsoft.Json": { "type": "Direct", "resolved": "12.0.1" }
    }
  }
}`, "NuGet Newtonsoft.Json 12.0.1 5", false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, ends := range []string{"\n", "\r\n"} {
				r := scanFiles(t, map[string]string{c.file: strings.ReplaceAll(c.text, "\n", ends)})
				var got []string
				for _, p := range r.pkgs {
					s := fmt.Sprintf("%s %s %s %d", p.Eco, p.Name, p.Version, p.Line)
					if p.Dev {
						s += " dev"
					}
					got = append(got, s)
				}
				if g := strings.Join(got, "\n"); g != c.want {
					t.Fatalf("got:\n%s\nwant:\n%s", g, c.want)
				}
				if loose := len(r.Notes) > 0; loose != c.loose {
					t.Errorf("notes %v", r.Notes)
				}
			}
		})
	}
}

func TestBrokenLockFileIsMentioned(t *testing.T) {
	r := scanFiles(t, map[string]string{"package-lock.json": `{"packages": {"node_modules/a": {"version": "1.0.0"}, "node_modules/b": {"ver`, "composer.lock": `[]`})
	if r.Packages != 1 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0].TR, "composer.lock, package-lock.json") {
		t.Errorf("%d packages, notes %v", r.Packages, r.Notes)
	}
	deep := strings.Repeat(`{"dependencies": {"a": `, 5000)
	if r := scanFiles(t, map[string]string{"package-lock.json": deep}); len(r.Notes) != 1 {
		t.Errorf("notes %v", r.Notes)
	}
}

// Packages of examples and tests are not a part of what runs.
func TestPackagesOfExamples(t *testing.T) {
	r := scanFiles(t, map[string]string{"examples/a/requirements.txt": "flask==1.0", "requirements.txt": "flask==1.0"})
	if r.Packages != 1 || len(r.pkgs) != 2 || r.pkgs[0].Dev || !r.pkgs[1].Dev {
		t.Errorf("%+v", r.pkgs)
	}
}
