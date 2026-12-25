package build

import (
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

// Each case is a project whose image was built but did not work, or was not built at all.
func TestRecipes(t *testing.T) {
	const (
		pick   = ` | grep -v -e '-sources' -e '-javadoc' -e '-plain' -e '/original-' | head -n 1)" app.jar`
		spring = "<artifactId>spring-boot-maven-plugin</artifactId>"
		web    = `<Project Sdk="Microsoft.NET.Sdk.Web"><TargetFramework>`
	)
	for _, c := range []struct {
		name  string
		files files
		port  int      // 0 = not checked
		run   string   // "" = not checked, "-" = unknown
		host  string   // the same on Linux without a container
		cmd   string   // build command
		first []string // lines of the build stage
		last  []string // lines of the final stage
		never string   // must not be in the Dockerfile
		note  string   // part of a note, "-" = there must be none
	}{
		{name: "gems are found in the final image", files: files{"Gemfile": "gem 'rack'", "Gemfile.lock": "PLATFORMS\n  ruby\n", "config.ru": ""},
			first: []string{"ENV BUNDLE_PATH=/app/vendor/bundle BUNDLE_WITHOUT=development:test RACK_ENV=production", "RUN bundle install"},
			last:  []string{"ENV BUNDLE_PATH=/app/vendor/bundle BUNDLE_WITHOUT=development:test RACK_ENV=production PORT=9292 HOST=0.0.0.0"},
			never: "bundle config"},

		{name: "old .NET", files: files{"Shop.csproj": web + "net6.0</TargetFramework></Project>"},
			host: "cd out && DOTNET_ROLL_FORWARD=Major ASPNETCORE_URLS=http://127.0.0.1:$PORT exec dotnet Shop.dll",
			last: []string{"FROM mcr.microsoft.com/dotnet/aspnet:10.0", "ENV DOTNET_ROLL_FORWARD=Major PORT=8080 HOST=0.0.0.0"}, note: ".NET 6.0"},
		{name: "very old .NET", files: files{"Shop.csproj": web + "netcoreapp3.1</TargetFramework></Project>"},
			last: []string{"ENV DOTNET_ROLL_FORWARD=Major PORT=8080 HOST=0.0.0.0"}, note: ".NET 3.1"},
		{name: "current .NET", files: files{"Shop.csproj": web + "net10.0</TargetFramework></Project>"}, never: "ROLL_FORWARD", note: "-"},

		{name: "symfony", files: files{"composer.json": `{"require":{"symfony/framework-bundle":"7.3.*"}}`, "public/index.php": ""},
			host:  `export APP_ENV="${APP_ENV:-prod}" APP_DEBUG="${APP_DEBUG:-0}" && ` + phpServer("linux", "public"),
			first: []string{"ENV APP_ENV=prod APP_DEBUG=0"}, last: []string{"ENV APP_ENV=prod APP_DEBUG=0 PORT=8080 HOST=0.0.0.0"}},
		{name: "other PHP keeps its own settings", files: files{"index.php": ""}, never: "APP_ENV"},

		{name: "yarn 4", files: files{"package.json": `{"packageManager":"yarn@4.9.1","scripts":{"start":"node server.js"}}`, "yarn.lock": ""},
			first: []string{"ENV NEXT_TELEMETRY_DISABLED=1 YARN_ENABLE_GLOBAL_CACHE=false COREPACK_HOME=/app/.corepack"},
			last:  []string{"ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 YARN_ENABLE_GLOBAL_CACHE=false COREPACK_HOME=/app/.corepack PORT=3000 HOST=0.0.0.0"}},
		{name: "yarn 1", files: files{"package.json": `{"scripts":{"start":"node server.js"}}`, "yarn.lock": ""}, never: "COREPACK"},
		{name: "next with bun", files: files{"package.json": `{"dependencies":{"next":"16"}}`, "bun.lock": ""},
			run: "bunx next start", host: "bunx next start -H 127.0.0.1", never: "npx"},
		{name: "next with go handlers", files: files{"package.json": `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"16"}}`, "package-lock.json": "", "next.config.ts": "export default { experimental: { goRoutes: true } }",
			"go.mod": "module x\n", "app/api/hello/route.go": "package route", "tools/seed/main.go": "package main"},
			cmd: "npm run build", run: "npm run start", note: "-",
			first: []string{"FROM node:24 AS build", "COPY --from=golang:1-alpine /usr/local/go /usr/local/go", "ENV PATH=/usr/local/go/bin:$PATH", "RUN go mod download || true"}, last: []string{"FROM node:24-slim"}},
		{name: "next with go handlers but without go.mod", files: files{"package.json": `{"dependencies":{"next":"16"}}`, "next.config.mjs": "export default { experimental: { goRoutes: true } }", "app/route.go": "package route"},
			first: []string{"COPY --from=golang:1-alpine /usr/local/go /usr/local/go"}, never: "go mod download"},
		{name: "next without go", files: files{"package.json": `{"dependencies":{"next":"16"}}`, "next.config.mjs": "export default {}"}, never: "golang"},
		{name: "next with a port in the script", files: files{"package.json": `{"scripts":{"start":"next start -p 4000"},"dependencies":{"next":"16"}}`},
			port: 4000, run: "npm run start", host: "npx next start -H 127.0.0.1", last: []string{"EXPOSE 4000"}},
		{name: "port in the script of a server", files: files{"package.json": `{"scripts":{"start":"react-router-serve --port=4100 build/server.js"},"dependencies":{"@react-router/serve":"7"}}`}, port: 4100},
		{name: "a script that is not used", files: files{"package.json": `{"scripts":{"start":"nuxt preview --port 4000"},"dependencies":{"nuxt":"4"}}`}, port: 3000, run: "node .output/server/index.mjs"},

		{name: "rust with a fixed port", files: files{"Cargo.toml": "[package]\nname = \"shop\"", "src/main.rs": `TcpListener::bind("0.0.0.0:3000")`}, port: 3000, note: "-"},
		{name: "rust with a port of its own", files: files{"Cargo.toml": "[package]\nname = \"shop\"", "src/main.rs": `HttpServer::new(app).bind(("0.0.0.0", 8081))`}, port: 8081, note: "-"},
		{name: "rust for this machine only", files: files{"Cargo.toml": "[package]\nname = \"shop\"", "src/main.rs": `let addr = SocketAddr::from(([127, 0, 0, 1], 3000));`}, port: 3000, note: "127.0.0.1"},
		{name: "rust that reads PORT", files: files{"Cargo.toml": "[package]\nname = \"shop\"", "src/main.rs": `env::var("PORT").unwrap_or("0.0.0.0:3000")`}, port: 8080, note: "-"},
		{name: "rust with another server's address", files: files{"Cargo.toml": "[package]\nname = \"shop\"", "src/main.rs": `let db = "127.0.0.1:5432";`}, port: 8080, note: "PORT variable"},
		{name: "rocket", files: files{"Cargo.toml": "[package]\nname = \"shop\"\n[dependencies]\nrocket = \"0.5\"", "src/main.rs": "#[launch]"},
			port: 8080, run: "ROCKET_ADDRESS=0.0.0.0 ROCKET_PORT=$PORT ./target/release/shop", host: "ROCKET_ADDRESS=127.0.0.1 ROCKET_PORT=$PORT ./target/release/shop", note: "-"},

		{name: "go library with a program", files: files{"go.mod": "module x", "lib.go": "package x", "gen.go": "//go:build ignore\n\npackage main\n", "cmd/server/main.go": "package main"},
			cmd: "go build -o bin/app ./cmd/server"},
		{name: "go program for this system", files: files{"go.mod": "module x", "main.go": "// text\n\n//go:build linux && !windows\n\npackage main\n", "cmd/server/main.go": "package main"},
			cmd: "go build -o bin/app ."},

		{name: "maven modules", files: files{"pom.xml": "<java.version>21</java.version><modules><module>core</module><module> apps/web </module><module>../x</module></modules>",
			"core/pom.xml": "<artifactId>spring-boot-starter</artifactId>", "apps/web/pom.xml": spring},
			cmd: `mvn -B -DskipTests package && cp "$(ls apps/web/target/*.jar` + pick, run: "java -Dserver.port=$PORT -jar app.jar",
			first: []string{"RUN rm -rf src target .gradle core apps/web"}, note: "-"},
		{name: "maven modules, two programs", files: files{"pom.xml": "<modules><module>a</module><module>b</module></modules>", "a/pom.xml": spring, "b/pom.xml": spring},
			cmd: `mvn -B -DskipTests package && cp "$(ls a/target/*.jar` + pick, note: "Also found: b."},
		{name: "maven modules without a program we know", files: files{"pom.xml": "<modules><module>a</module></modules>", "a/pom.xml": "<project/>"},
			cmd: "mvn -B -DskipTests package", run: "-", host: "-", note: "several modules"},
		{name: "gradle modules", files: files{"settings.gradle.kts": "include(\n  \":lib\",\n  \":apps:web\"\n)\nincludeBuild(\"tools\")", "lib/build.gradle.kts": `implementation("org.springframework.boot:spring-boot-starter")`,
			"apps/web/build.gradle.kts": `plugins { id("org.springframework.boot") }`, "tools/build.gradle.kts": `plugins { id("org.springframework.boot") }`},
			cmd: `gradle --no-daemon :apps:web:bootJar && cp "$(ls apps/web/build/libs/*.jar` + pick, first: []string{"RUN rm -rf src build .gradle lib apps/web"}, note: "-"},
		{name: "gradle program at the top with a library", files: files{"build.gradle": `id 'org.springframework.boot'`, "settings.gradle": "include 'lib'", "lib/build.gradle": "", "src/main/java/A.java": ""},
			cmd: `gradle --no-daemon bootJar && cp "$(ls build/libs/*.jar` + pick, note: "-"},

		{name: "gradle toolchain without its own image", files: files{"build.gradle": "java { toolchain { languageVersion = JavaLanguageVersion.of(24) } }"},
			first: []string{"FROM gradle:9-jdk25 AS build", "COPY --from=eclipse-temurin:24-jdk /opt/java/openjdk /usr/lib/jvm/extra"}, last: []string{"FROM eclipse-temurin:25-jre"}},
		{name: "gradle toolchain that Gradle cannot run on", files: files{"build.gradle.kts": "kotlin { jvmToolchain(11) }", "gradlew": "", "gradle/wrapper/gradle-wrapper.jar": ""},
			first: []string{"FROM eclipse-temurin:17-jdk AS build", "COPY --from=eclipse-temurin:11-jdk /opt/java/openjdk /usr/lib/jvm/extra"}},
		{name: "gradle toolchain that is there", files: files{"build.gradle.kts": "kotlin { jvmToolchain(21) }"}, first: []string{"FROM gradle:9-jdk21 AS build"}, never: "/usr/lib/jvm"},
		{name: "gradle without a toolchain", files: files{"build.gradle": "sourceCompatibility = JavaVersion.VERSION_11"}, first: []string{"FROM gradle:9-jdk17 AS build"}, never: "/usr/lib/jvm"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := Detect(project(t, c.files))
			if err != nil {
				t.Fatal(err)
			}
			known := func(s string) string {
				if s == "" {
					return "-"
				}
				return s
			}
			_, host, _, _ := p.OnHost("linux").Commands(core.App{})
			if (c.port != 0 && p.Port != c.port) || (c.run != "" && known(p.RunCmd) != c.run) || (c.host != "" && known(host) != c.host) || (c.cmd != "" && p.BuildCmd != c.cmd) {
				t.Errorf("port %d\nrun   %s\nhost  %s\nbuild %s", p.Port, p.RunCmd, host, p.BuildCmd)
			}
			var notes []string
			for _, n := range p.Notes {
				if n.EN == "" || n.TR == "" {
					t.Errorf("note without both languages: %+v", n)
				}
				if !strings.Contains(n.EN, "lock file") {
					notes = append(notes, n.EN)
				}
			}
			if all := strings.Join(notes, "\n"); (c.note == "-" && all != "") || (c.note != "-" && !strings.Contains(all, c.note)) {
				t.Errorf("notes: %q", all)
			}
			text, err := p.Dockerfile(core.App{RunCmd: p.RunCmd + map[bool]string{true: "./start"}[p.RunCmd == ""]})
			if err != nil {
				t.Fatal(err)
			}
			i := strings.LastIndex(text, "\nFROM ") + 1
			for part, want := range map[string][]string{text[:i]: c.first, text[i:]: c.last} {
				for _, line := range want {
					if !slices.Contains(strings.Split(part, "\n"), line) {
						t.Errorf("missing %q in\n%s", line, part)
					}
				}
			}
			if c.never != "" && strings.Contains(text, c.never) {
				t.Errorf("%q must not be in\n%s", c.never, text)
			}
		})
	}
}

// Which files a visitor may fetch is decided by these lines; the rules for a whole project in the public
// folder would be wrong for a project that has a separate one.
func TestApacheHidesFiles(t *testing.T) {
	hidden, whole := `<FilesMatch "^\.(?!well-known$)">`, `composer\.(json|lock)`
	top, public := phpApache("/app", false), phpApache("/app/public", false)
	if !strings.Contains(top, hidden) || !strings.Contains(public, hidden) {
		t.Error("files such as .env are public")
	}
	if !strings.Contains(top, whole) || !strings.Contains(top, "/app/vendor") || strings.Contains(public, whole) {
		t.Errorf("wrong rules:\n%s\n%s", top, public)
	}
	for _, conf := range []string{top, public} {
		if strings.Count(conf, "'")%2 != 0 || strings.Contains(conf, "\n") {
			t.Errorf("not one shell line: %s", conf)
		}
		for _, tag := range []string{"Directory", "DirectoryMatch", "FilesMatch", "VirtualHost"} {
			if open, closed := strings.Count(conf, "<"+tag+" "), strings.Count(conf, "</"+tag+">"); open != closed {
				t.Errorf("%s: %d opened, %d closed", tag, open, closed)
			}
		}
	}
}
