package build

import (
	"encoding/json"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

const defaultNode = 24 // long-term support

type packageJSON struct {
	Name            string            `json:"name"`
	Main            string            `json:"main"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	Engines         map[string]string `json:"engines"`
	PackageManager  string            `json:"packageManager"`
	Workspaces      json.RawMessage   `json:"workspaces"`
}

func (p packageJSON) has(names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		_, a := p.Dependencies[n]
		_, b := p.DevDependencies[n]
		return a || b
	})
}

var scriptName = lazyre.New(`^[A-Za-z0-9:_.@/-]{1,100}$`)

// script returns the first script whose name starts with prefix, or "".
func (p packageJSON) script(prefix string) string {
	for _, name := range slices.Sorted(maps.Keys(p.Scripts)) {
		if strings.HasPrefix(name, prefix) && scriptName.MatchString(name) {
			return name
		}
	}
	return ""
}

func readPackage(s source) packageJSON { return packageAt(s, ".") }

func packageAt(s source, dir string) packageJSON {
	var p packageJSON
	// A field of an unexpected type must not hide the others, so errors are ignored: what was read is used.
	_ = json.Unmarshal([]byte(s.read(path.Join(dir, "package.json"))), &p)
	return p
}

// packageManager is npm, pnpm, yarn or bun, chosen by the project's lock file.
type packageManager struct {
	name    string
	lock    string
	setup   []string // shell lines that make it available in the image
	install string
	run     string // prefix that runs a script of package.json
	exec    string // prefix that runs a program of an installed package
	node    string // prefix that runs a file, when that is not simply Node
	env     []string
}

var (
	pnpmLock   = lazyre.New(`(?m)^lockfileVersion:\s*['"]?(\d+)`)
	yarnFolder = lazyre.New(`(?m)^nodeLinker:\s*["']?(?:node-modules|pnpm)\b`)
)

// pnpmVersion picks the version that made the lock file; newer ones do not read older files.
func pnpmVersion(s source) string {
	switch match(pnpmLock, s.head("pnpm-lock.yaml")) {
	case "5":
		return "7"
	case "6":
		return "8"
	}
	return "10"
}

var pmVersion = lazyre.New(`^(npm|pnpm|yarn|bun)@(\d{1,3}(?:\.\d{1,3}){0,2})`)

func findPackageManager(s source, p packageJSON) packageManager {
	m := pmVersion.FindStringSubmatch(p.PackageManager)
	name, version := "", ""
	if m != nil {
		name, version = m[1], m[2]
	}
	lock := s.first("bun.lock", "bun.lockb", "pnpm-lock.yaml", "yarn.lock", "package-lock.json", "npm-shrinkwrap.json")
	if name == "" {
		name = map[string]string{"bun.lock": "bun", "bun.lockb": "bun", "pnpm-lock.yaml": "pnpm", "yarn.lock": "yarn"}[lock]
	}
	switch name {
	case "bun":
		pm := packageManager{name: "bun", lock: s.first("bun.lock", "bun.lockb"), install: "bun install", run: "bun run ", exec: "bunx ", node: "bun "}
		if pm.lock != "" {
			pm.install += " --frozen-lockfile"
		}
		return pm
	case "pnpm":
		if version == "" {
			version = pnpmVersion(s)
		}
		pm := packageManager{name: "pnpm", lock: s.first("pnpm-lock.yaml"), setup: []string{"npm install -g pnpm@" + version}, install: "pnpm install", run: "pnpm run ", exec: "npx "}
		if pm.lock != "" {
			pm.install += " --frozen-lockfile"
		}
		return pm
	case "yarn":
		pm := packageManager{name: "yarn", lock: s.first("yarn.lock"), run: "yarn run ", exec: "yarn run "}
		if s.isFile(".yarnrc.yml") || (version != "" && !strings.HasPrefix(version, "1")) {
			// Newer Yarn versions are fetched by Corepack, which recent Node images no longer include.
			pm.setup = []string{"npm install -g --force corepack && corepack enable yarn"}
			pm.install = "yarn install --immutable"
			// Both keep their downloads in the home folder by default, which the final image does not get.
			pm.env = []string{"YARN_ENABLE_GLOBAL_CACHE=false", "COREPACK_HOME=/app/.corepack"}
			if !yarnFolder.MatchString(s.read(".yarnrc.yml")) { // packages stay in archives that only Yarn can open
				pm.node = "yarn node "
			}
		} else {
			pm.setup = []string{"npm install -g --force yarn@1"}
			pm.install = "yarn install --frozen-lockfile"
		}
		if pm.lock == "" {
			pm.install = "yarn install"
		}
		return pm
	}
	pm := packageManager{name: "npm", lock: s.first("package-lock.json", "npm-shrinkwrap.json"), install: "npm install", run: "npm run ", exec: "npx "}
	if pm.lock != "" {
		pm.install = "npm ci"
	}
	return pm
}

var firstNumber = lazyre.New(`(\d{1,3})`)

// nodeVersion turns "20.11.1", "^20", ">=18 <23" or "v22" into the major version of an image that exists.
func nodeVersion(want string) int {
	for _, n := range []int{defaultNode, 26, 22, 20, 18} {
		if fits(want, func(c clause) bool { return nodeFits(c, n) }) {
			return n
		}
	}
	// None of them fits: the closest one to the first version it names.
	n, _ := strconv.Atoi(match(firstNumber, want))
	if n%2 == 1 {
		n++ // odd versions lose support after half a year
	}
	if n < 18 || n > 26 {
		return defaultNode
	}
	return n
}

// framework says how a known tool is served once it is built.
type framework struct {
	label  string
	static string // folder with finished pages
	run    string // start command; "" = the project's start script
	port   int
	after  string // added to the build command
	host   string // start command without a container, when it must be told to listen on this machine only
	spa    bool   // one page that handles every address itself
	env    string // KEY=value for the image
	local  string // the same without a container
}

var (
	viteOutDir   = lazyre.New(`outDir\s*:\s*["'\x60]([^"'\x60]+)["'\x60]`)
	nextOutput   = lazyre.New(`output\s*:\s*["'\x60](export|standalone)["'\x60]`)
	portFlag     = lazyre.New(`(?:^|\s)(?:-p|--port)[\s=]\s*(\d{2,5})\b`)
	nextStart    = lazyre.New(`^next start(?:\s+(?:-p|--port)[\s=]\s*\d+)?$`)
	devServer    = lazyre.New(`^(?:[A-Z_]+=\S+\s+)*(?:npx\s+)?(?:vite|react-scripts|vue-cli-service|ng|gatsby|docusaurus|astro|serve|http-server|live-server|parcel|webpack(?:-dev-server)?|eleventy)\b`)
	nodeListen   = lazyre.New(`\.listen\(\s*\{?\s*(?:port\s*:\s*)?(\d{2,5})\b`)
	nodePort     = lazyre.New(`process\.env\.PORT\s*(?:\|\||\?\?)\s*["']?(\d{2,5})`)
	nodeConst    = lazyre.New(`(?i)\bport\s*=\s*(\d{2,5})\b`)
	nodeLocal    = lazyre.New(`\.listen\([^)]*["'](?:127\.0\.0\.1|localhost)["']`)
	fastifyHost  = lazyre.New(`(?i)\bhost\b|["'](?:0\.0\.0\.0|::)["']`)
	scriptFile   = lazyre.New(`\bnode\s+(?:--\S+\s+)*([A-Za-z0-9_./-]+)`)
	nuxtPages    = lazyre.New(`\bnux[ti] generate\b`)
	angularPages = lazyre.New(`"outputMode"\s*:\s*"static"`)
	configSuffix = []string{".ts", ".js", ".mjs", ".mts", ".cjs"}
)

func (s source) config(base string) string {
	for _, x := range configSuffix {
		if t := s.read(base + x); t != "" {
			return t
		}
	}
	return ""
}

func folder(name, fallback string) string {
	name = path.Clean(strings.TrimPrefix(name, "./"))
	if !safePath.MatchString(name) || strings.Contains(name, "..") {
		return fallback
	}
	return name
}

func findFramework(s source, p packageJSON, pm packageManager) (framework, bool) {
	start := strings.TrimSpace(p.Scripts["start"])
	pagesOnly := start == "" || devServer.MatchString(start)
	switch {
	case p.has("next"):
		f := framework{label: "Next.js", port: 3000}
		output := match(nextOutput, s.config("next.config"))
		if output == "standalone" && s.above != nil {
			output = "" // that server lies in a folder that depends on the workspace; the usual one works too
		}
		switch output {
		case "export":
			f.static = "out"
		case "standalone":
			f.run = "node .next/standalone/server.js"
			f.after = " && cp -r .next/static .next/standalone/.next/ && if [ -d public ]; then cp -r public .next/standalone/; fi"
			f.env = "HOSTNAME=0.0.0.0" // Docker sets HOSTNAME to the container's name, and this server listens there
			f.local = "HOSTNAME=127.0.0.1"
		default:
			if start == "" {
				f.run = pm.exec + "next start"
			}
			if start == "" || nextStart.MatchString(start) {
				f.host = pm.exec + "next start -H 127.0.0.1"
			}
		}
		return f, true
	case p.has("nuxt") && nuxtPages.MatchString(p.Scripts["build"]):
		return framework{label: "Nuxt", static: ".output/public"}, true
	case p.has("nuxt"):
		return framework{label: "Nuxt", port: 3000, run: "node .output/server/index.mjs"}, true
	case p.has("@sveltejs/kit"):
		if p.has("@sveltejs/adapter-static") {
			return framework{label: "SvelteKit", static: "build"}, true
		}
		return framework{label: "SvelteKit", port: 3000, run: "node build"}, true
	case p.has("astro"):
		if p.has("@astrojs/node") {
			return framework{label: "Astro", port: 4321, run: "node ./dist/server/entry.mjs"}, true
		}
		return framework{label: "Astro", static: "dist"}, true
	case p.has("@remix-run/serve", "@react-router/serve"):
		return framework{label: "React Router", port: 3000}, start != ""
	case p.has("@angular/ssr") && p.script("serve:ssr") != "" && !angularPages.MatchString(s.read("angular.json")):
		return framework{label: "Angular", port: 4000, run: pm.run + p.script("serve:ssr")}, true
	case p.has("@angular/core") && pagesOnly:
		return framework{label: "Angular", static: angularOutput(s), spa: true}, true
	case p.has("react-scripts") && pagesOnly:
		return framework{label: "React", static: "build", spa: true}, true
	case p.has("@vue/cli-service") && pagesOnly:
		return framework{label: "Vue", static: "dist", spa: true}, true
	case p.has("gatsby") && pagesOnly:
		return framework{label: "Gatsby", static: "public"}, true
	case p.has("@docusaurus/core") && pagesOnly:
		return framework{label: "Docusaurus", static: "build"}, true
	case p.has("@11ty/eleventy") && pagesOnly:
		return framework{label: "Eleventy", static: "_site"}, true
	case p.has("vite") && pagesOnly:
		out := "dist"
		if d := match(viteOutDir, s.config("vite.config")); d != "" {
			out = folder(d, out)
		}
		return framework{label: "Vite", static: out, spa: true}, true
	}
	return framework{}, false
}

// hasGoRoutes tells whether a Next.js project says that it has handlers written in Go (route.go, proxy.go).
func hasGoRoutes(s source) bool {
	return strings.Contains(s.config("next.config"), "goRoutes")
}

func angularOutput(s source) string {
	var cfg struct {
		Projects map[string]struct {
			Architect map[string]struct {
				Builder string `json:"builder"`
				Options struct {
					OutputPath json.RawMessage `json:"outputPath"`
				} `json:"options"`
			} `json:"architect"`
		} `json:"projects"`
	}
	_ = json.Unmarshal([]byte(s.read("angular.json")), &cfg)
	names := make([]string, 0, len(cfg.Projects))
	for n := range cfg.Projects {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		b, ok := cfg.Projects[n].Architect["build"]
		if !ok {
			continue
		}
		out := "dist/" + n
		_ = json.Unmarshal(b.Options.OutputPath, &out) // an object or nothing keeps the default
		// The current builders put the pages into a folder of their own.
		if !strings.HasSuffix(b.Builder, ":browser") {
			out += "/browser"
		}
		return folder(out, "dist")
	}
	return "dist"
}

func detectNode(s source) (Plan, bool) {
	if !s.isFile("package.json") {
		return Plan{}, false
	}
	pkg := readPackage(s)
	top, topPkg := s, pkg // where the lock file is
	if s.above != nil {
		top, topPkg = *s.above, readPackage(*s.above)
	}
	pm := findPackageManager(top, topPkg)
	p := Plan{Lang: "node", Label: "Node.js", Port: 3000}

	fw, known := findFramework(s, pkg, pm)
	if known {
		p.Label = "Node.js (" + fw.label + ")"
		p.StaticDir, p.RunCmd = fw.static, fw.run
		if fw.port != 0 {
			p.Port = fw.port
		}
	}
	if !known && s.above == nil && pkg.Scripts["build"] == "" && s.isFile("index.html") && nodeStart(s, pkg, pm) == "" {
		return Plan{}, false // pages that are ready, with a package.json for a formatter or a linter
	}
	if pkg.Scripts["build"] != "" {
		p.BuildCmd = pm.run + "build" + fw.after
	} else if p.StaticDir != "" {
		p.Notes = append(p.Notes, core.T(
			"package.json has no build script. Enter the command that creates your pages as the build command.",
			"package.json dosyasında build betiği yok. Sayfalarınızı oluşturan komutu derleme komutu olarak yazın."))
	}
	if p.StaticDir != "" {
		p.Port = 8080
	} else if p.RunCmd == "" {
		p.RunCmd = nodeStart(s, pkg, pm)
	}
	if file, ok := strings.CutPrefix(p.RunCmd, "node "); ok && pm.node == "yarn node " {
		p.RunCmd = pm.node + file
	}
	if p.StaticDir == "" && !known {
		readNodeServer(s, pkg, &p)
	}
	if p.RunCmd == pm.run+"start" { // a port written into the script wins over PORT
		if n := toPort(match(portFlag, pkg.Scripts["start"])); n != 0 {
			p.Port = n
		}
	}
	if fw.label == "SvelteKit" && fw.static == "" && !pkg.has("@sveltejs/adapter-node") {
		p.Notes = append(p.Notes, core.T(
			"SvelteKit needs @sveltejs/adapter-node to run on your own server. Add it to the project and to svelte.config.js.",
			"SvelteKit'in kendi sunucunuzda çalışması için @sveltejs/adapter-node gerekir. Onu projeye ve svelte.config.js dosyasına ekleyin."))
	}
	if note, ok := workspaceNote(s); ok && p.RunCmd == "" && p.StaticDir == "" {
		p.Notes = append(p.Notes, note)
	} else if p.RunCmd == "" && p.StaticDir == "" {
		p.Notes = append(p.Notes, core.T(
			"package.json has no start script. Enter the command that starts your app, for example node server.js.",
			"package.json dosyasında start betiği yok. Uygulamanızı başlatan komutu yazın, örneğin node server.js."))
	}
	if pm.lock == "" {
		p.Notes = append(p.Notes, core.T(
			"There is no lock file, so every build may get different package versions. Commit package-lock.json to keep builds the same.",
			"Kilit dosyası yok, bu yüzden her derleme farklı paket sürümleri alabilir. Derlemeler aynı kalsın diye package-lock.json dosyasını depoya ekleyin."))
	}
	if s.above != nil {
		p.Notes = append(p.Notes, core.T(
			"This app belongs to a workspace, so the packages of the whole workspace are installed. If shared packages must be built before the app, enter a build command that does both, for example npx turbo run build.",
			"Bu uygulama bir çalışma alanının parçası, bu yüzden tüm çalışma alanının paketleri kurulur. Ortak paketlerin uygulamadan önce derlenmesi gerekiyorsa ikisini de yapan bir derleme komutu yazın, örneğin npx turbo run build."))
	}
	if p.StaticDir == "" && pkg.has("prisma") && s.isDir("prisma/migrations") {
		p.Notes = append(p.Notes, migrationNote(pm.exec+"prisma migrate deploy"))
	}
	nodeRecipe(s, pkg, pm, &p)
	p.recipe.spa = fw.spa
	if fw.env != "" {
		p.recipe.env = append(p.recipe.env, fw.env)
	}

	run := p.RunCmd
	if fw.host != "" {
		run = fw.host
	}
	p.host = func(goos string) (string, string) {
		enter, run := enterFolder(goos, s.sub), run
		build := withDevPackages(goos, pm.install)
		if pkg.Scripts["build"] != "" {
			build += " && " + enter
			if nextNeedsGo(s, pkg) && s.isFile("go.mod") {
				build += "go mod download && "
			}
			build += pm.run + "build"
			if fw.after != "" && goos == "windows" {
				build += ` && xcopy /E /I /Y .next\static .next\standalone\.next\static && if exist public xcopy /E /I /Y public .next\standalone\public`
			} else {
				build += fw.after
			}
		}
		if run == "" {
			return build, ""
		}
		if fw.local != "" {
			run = withEnv(goos, []string{fw.local}, run)
		}
		return build, enter + run
	}
	return p, true
}

func nodeStart(s source, pkg packageJSON, pm packageManager) string {
	if pkg.Scripts["start"] != "" {
		return pm.run + "start"
	}
	program := "node "
	if pm.node != "" {
		program = pm.node
	}
	if m := folder(pkg.Main, ""); pkg.Main != "" && m != "" && s.isFile(m) {
		return program + m
	}
	if f := s.first("server.js", "index.js", "app.js", "main.js", "server.mjs", "index.mjs"); f != "" {
		return program + f
	}
	if pm.name == "bun" {
		if f := s.first("server.ts", "index.ts", "app.ts", "main.ts"); f != "" {
			return program + f
		}
	}
	return ""
}

// readNodeServer looks for the port in the file the server starts from.
func readNodeServer(s source, pkg packageJSON, p *Plan) {
	entry := match(scriptFile, pkg.Scripts["start"])
	files := []string{folder(entry, ""), folder(pkg.Main, ""), "server.js", "index.js", "app.js", "src/index.ts", "src/server.ts", "src/index.js", "src/server.js", "src/app.js", "src/main.ts"}
	for _, f := range files {
		if f == "" || !s.isFile(f) {
			continue
		}
		code := s.read(f)
		if !strings.Contains(code, ".listen(") {
			continue
		}
		for _, re := range []*lazyre.Regexp{nodePort, nodeListen, nodeConst} {
			if n := toPort(match(re, code)); n != 0 {
				p.Port = n
				break
			}
		}
		// Fastify listens on localhost unless it is told otherwise.
		if nodeLocal.MatchString(code) || (pkg.has("fastify", "@nestjs/platform-fastify") && !fastifyHost.MatchString(code)) {
			p.Notes = append(p.Notes, localOnlyNote)
		}
		return
	}
}

func nodeRecipe(s source, pkg packageJSON, pm packageManager, p *Plan) {
	wants := []string{s.read(".nvmrc"), s.read(".node-version"), pkg.Engines["node"]}
	if s.above != nil {
		wants = append(wants, s.above.read(".nvmrc"), s.above.read(".node-version"), readPackage(*s.above).Engines["node"])
	}
	want := ""
	for _, w := range wants {
		if want == "" {
			want = strings.TrimSpace(w)
		}
	}
	// The full image has Git and a compiler, which some packages need while they are installed.
	base := "node:" + strconv.Itoa(nodeVersion(want))
	image := base + "-slim"
	if pm.name == "bun" {
		base, image = "oven/bun:1", "oven/bun:1"
	}
	user := addUser
	r := recipe{
		base: base, baseEnv: append([]string{"NEXT_TELEMETRY_DISABLED=1"}, pm.env...),
		prepare: slices.Clone(pm.setup), install: []string{pm.install},
		image: image, env: append([]string{"NODE_ENV=production", "NEXT_TELEMETRY_DISABLED=1"}, pm.env...),
	}
	if pkg.has("prisma", "@prisma/client") || s.above != nil { // a shared package may use it too
		if base == image {
			r.prepare = append([]string{aptInstall("openssl", "ca-certificates")}, r.prepare...)
		}
		user = aptInstall("openssl", "ca-certificates") + " && " + user
	}
	if len(pm.setup) > 0 {
		user = pm.setup[0] + " && " + user
	}
	r.setup = []string{user}
	if installsAlone(s, pkg) {
		r.manifests = append([]string{"package.json"}, s.existing(".npmrc", ".yarnrc", ".yarnrc.yml", "pnpm-workspace.yaml")...)
		if pm.lock != "" {
			r.manifests = append(r.manifests, pm.lock)
		}
	}
	if nextNeedsGo(s, pkg) {
		r.golang = golangImage
		if s.isFile("go.mod") {
			// Next.js does not download Go packages. It also repairs a go.mod that names the place of an earlier
			// version of Next.js, which Go would refuse here, so the build decides whether something is missing.
			r.copied = append(r.copied, enterFolder("linux", s.sub)+"go mod download || true")
		}
	}
	p.recipe = r
}

// nextNeedsGo tells whether "next build" compiles Go. Such an app needs Go only while it is built.
func nextNeedsGo(s source, pkg packageJSON) bool {
	return pkg.has("next") && (hasGoRoutes(s) || s.isFile("go.mod"))
}

// installsAlone tells whether packages can be installed before the rest of the source is there.
func installsAlone(s source, pkg packageJSON) bool {
	for _, script := range []string{"preinstall", "install", "postinstall", "prepare"} {
		if pkg.Scripts[script] != "" {
			return false
		}
	}
	for _, deps := range []map[string]string{pkg.Dependencies, pkg.DevDependencies} {
		for _, v := range deps {
			if strings.HasPrefix(v, "file:") || strings.HasPrefix(v, "link:") || strings.HasPrefix(v, "workspace:") || strings.HasPrefix(v, "patch:") {
				return false
			}
		}
	}
	return s.above == nil && len(pkg.Workspaces) == 0 && !pkg.has("prisma", "@prisma/client") && !s.isDir("patches") && !s.isDir(".yarn")
}

var (
	denoServes = lazyre.New(`export\s+default\s*\{`)
	denoStart  = lazyre.New(`"start"\s*:`)
	denoBuild  = lazyre.New(`"build"\s*:`)
)

func detectDeno(s source) (Plan, bool) {
	cfg := s.first("deno.json", "deno.jsonc")
	if cfg == "" && !s.isFile("deno.lock") {
		return Plan{}, false
	}
	p := Plan{Lang: "deno", Label: "Deno", Port: 8000}
	entry := s.first("main.ts", "server.ts", "mod.ts", "index.ts", "main.tsx", "main.js", "src/main.ts", "src/server.ts")
	text := s.read(cfg)
	if pkg := readPackage(s); pkg.Scripts["start"] != "" && !denoStart.MatchString(text) {
		return Plan{}, false // a Node project that uses Deno for its editor or its checks
	}
	serves := entry != "" && denoServes.MatchString(s.read(entry))
	on := func(host, port string) string {
		switch {
		case denoStart.MatchString(text):
			return "deno task start"
		case serves:
			return "deno serve -A --host " + host + " --port " + port + " " + entry
		case entry != "":
			return "deno run -A " + entry
		}
		return ""
	}
	p.RunCmd = on("0.0.0.0", "$PORT")
	if denoBuild.MatchString(text) {
		p.BuildCmd = "deno task build"
	} else if entry != "" {
		p.BuildCmd = "deno cache " + entry
	}
	if p.RunCmd == "" {
		p.Notes = append(p.Notes, core.T(
			"We could not find the file to start. Add a start task to deno.json, or enter the start command.",
			"Başlatılacak dosyayı bulamadık. deno.json dosyasına start görevi ekleyin ya da başlatma komutunu yazın."))
	}
	const image = "denoland/deno:2.9.10"
	p.recipe = recipe{
		base: image, baseEnv: []string{"DENO_DIR=/app/.deno"},
		image: image, env: []string{"DENO_DIR=/app/.deno"}, setup: []string{addUser},
	}
	build := p.BuildCmd
	p.host = func(goos string) (string, string) { return build, on("127.0.0.1", portVar(goos)) }
	return p, true
}

// detectStatic recognises plain web pages: no build step, only files.
func detectStatic(s source) (Plan, bool) {
	dir := ""
	for _, d := range []string{".", "public", "dist", "site", "www", "docs"} {
		if (d == "." && s.isFile("index.html")) || (d != "." && s.isFile(d+"/index.html")) {
			dir = d
			break
		}
	}
	if dir == "" {
		return Plan{}, false
	}
	return Plan{
		Lang: "static", Label: "HTML", Port: 8080, StaticDir: dir,
		recipe: recipe{image: nginxImage},
		host:   both("", ""),
	}, true
}
