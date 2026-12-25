package build

import (
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

var (
	pyFlask    = lazyre.New(`(?m)^(\w+)\s*(?::\s*\w+\s*)?=\s*(?:flask\.)?Flask\(`)
	pyFactory  = lazyre.New(`(?m)^def (create_app|make_app)\(`)
	pyPackage  = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	pyFastAPI  = lazyre.New(`(?m)^(\w+)\s*(?::\s*\w+\s*)?=\s*(?:fastapi\.)?FastAPI\(`)
	pySettings = lazyre.New(`DJANGO_SETTINGS_MODULE["']\s*,\s*["']([A-Za-z_]\w*(?:\.\w+)*?)\.settings`)
	pyPort     = lazyre.New(`\bport\s*=\s*(\d{2,5})\b`)
	pyLocal    = lazyre.New(`\bhost\s*=\s*["'](?:127\.0\.0\.1|localhost)["']`)
	pyStatic   = lazyre.New(`(?m)^\s*STATIC_ROOT\s*=`)
	pyStream   = lazyre.New(`(?m)^\s*(?:import|from) (streamlit)\b`)
	pyMinor    = lazyre.New(`\b3\.(\d{1,2})`)
	pyPostgres = lazyre.New(`(?m)\bpsycopg2(?:[^-\w]|$)`)
	pyMySQL    = lazyre.New(`\bmysqlclient\b`)
)

const defaultPython = 13

// pythonVersion picks 3.x from .python-version, runtime.txt or the range in pyproject.toml or Pipfile.
func pythonVersion(s source) string {
	n := defaultPython
	if v, err := strconv.Atoi(match(pyMinor, s.read(".python-version")+" "+s.read("runtime.txt"))); err == nil {
		n = v
	} else {
		text := s.read("pyproject.toml")
		n = pythonMinor(tomlValue(text, "project", "requires-python") + " " + tomlValue(text, "tool.poetry.dependencies", "python") +
			" " + tomlValue(s.read("Pipfile"), "requires", "python_version"))
	}
	if n < 9 || n > 15 {
		n = defaultPython
	}
	return "3." + strconv.Itoa(n)
}

func pythonMinor(want string) int {
	for _, n := range []int{defaultPython, 14, 15, 12, 11, 10, 9} {
		if fits(want, func(c clause) bool { return pythonFits(c, n) }) {
			return n
		}
	}
	n, _ := strconv.Atoi(match(pyMinor, want)) // none of them fits: the first one it names
	return n
}

// pythonFiles are the files people usually start from, then every other file at the top.
func pythonFiles(s source) []string {
	usual := []string{"app.py", "main.py", "wsgi.py", "server.py", "app/main.py", "app/app.py", "app/__init__.py", "src/main.py", "src/app.py"}
	return append(usual, s.withSuffix(".", ".py")...)
}

// pythonApp finds "module:variable" of a web app, and the code it is in.
func pythonApp(s source, re *lazyre.Regexp) (target, code string) {
	for _, f := range pythonFiles(s) {
		text := s.read(f)
		if v := match(re, text); v != "" {
			mod := strings.ReplaceAll(strings.TrimSuffix(strings.TrimSuffix(f, ".py"), "/__init__"), "/", ".")
			return mod + ":" + v, text
		}
	}
	return "", ""
}

// fastAPIApp finds what uvicorn has to start. Many keep their program in a package of its own, also under src, and
// many make it in a function.
func fastAPIApp(s source) string {
	if target, _ := pythonApp(s, pyFastAPI); target != "" {
		return target
	}
	if target, code := pythonApp(s, pyFactory); target != "" && strings.Contains(code, "FastAPI(") {
		return "--factory " + target
	}
	for _, base := range []string{"", "src/"} {
		_, dirs := s.list(path.Join(".", base))
		for _, d := range dirs {
			if !pyPackage.MatchString(d) {
				continue
			}
			for _, name := range []string{"main", "app", "server", "api", "__init__"} {
				code := s.read(base + d + "/" + name + ".py")
				how, v := "", match(pyFastAPI, code)
				if v == "" && strings.Contains(code, "FastAPI(") {
					how, v = "--factory ", match(pyFactory, code)
				}
				if v == "" {
					continue
				}
				if base != "" {
					how = "--app-dir src " + how
				}
				return how + strings.TrimSuffix(d+"."+name, ".__init__") + ":" + v
			}
		}
	}
	return ""
}

// pyServer is the program that answers web requests for a Python app.
type pyServer struct {
	pkg string // package that provides it
	run func(host, port string) string
}

func gunicorn(target string) pyServer {
	return pyServer{"gunicorn", func(host, port string) string { return "gunicorn " + target + " --bind " + host + ":" + port }}
}

func waitress(target string) pyServer {
	return pyServer{"waitress", func(host, port string) string { return "waitress-serve --listen=" + host + ":" + port + " " + target }}
}

func uvicorn(target string) pyServer {
	return pyServer{"uvicorn", func(host, port string) string {
		return "uvicorn " + target + " --host " + host + " --port " + port
	}}
}

func streamlit(file string) pyServer {
	return pyServer{"streamlit", func(host, port string) string {
		return "streamlit run " + file + " --server.address " + host + " --server.port " + port + " --server.headless true"
	}}
}

func detectPython(s source) (Plan, bool) {
	entry := s.first("main.py", "app.py", "server.py", "run.py", "bot.py")
	if entry == "" && s.first("requirements.txt", "pyproject.toml", "Pipfile", "setup.py", "manage.py") == "" {
		return Plan{}, false
	}
	deps := pythonDeps(s)
	p := Plan{Lang: "python", Label: "Python", Port: 8000}

	var server, windows pyServer // gunicorn does not work on Windows
	collect := ""                // gathers Django's styles and scripts in one folder
	if s.isFile("manage.py") {
		p.Label = "Python (Django)"
		project := match(pySettings, s.read("manage.py"))
		if project != "" {
			server, windows = gunicorn(project+".wsgi:application"), waitress(project+".wsgi:application")
			if pyStatic.MatchString(s.read(strings.ReplaceAll(project, ".", "/") + "/settings.py")) {
				collect = "python manage.py collectstatic --noinput"
			}
		}
		p.Notes = append(p.Notes, core.T(
			"Add your domain to ALLOWED_HOSTS in Django's settings.",
			"Alan adınızı Django ayarlarındaki ALLOWED_HOSTS listesine ekleyin."), migrationNote("python manage.py migrate --noinput"))
	} else if target := fastAPIApp(s); target != "" {
		p.Label = "Python (FastAPI)"
		server = uvicorn(target)
		windows = server
	} else if target, _ := pythonApp(s, pyFlask); target != "" {
		p.Label = "Python (Flask)"
		server, windows = gunicorn(target), waitress(target)
	} else if target, _ := pythonApp(s, pyFactory); target != "" && strings.Contains(deps, "flask") {
		p.Label = "Python (Flask)"
		server, windows = gunicorn(`"`+target+`()"`), waitress("--call "+target)
	} else if file := pythonFile(s, pyStream); file != "" && strings.Contains(deps, "streamlit") {
		p.Label, p.Port = "Python (Streamlit)", 8501
		server = streamlit(file)
		windows = server
	}

	switch {
	case server.run != nil:
		p.RunCmd = server.run("0.0.0.0", "$PORT")
		if collect != "" {
			// Not while the image is built: it loads the settings, and those often need a secret, which builds
			// never get.
			p.RunCmd = collect + " && " + p.RunCmd
		}
	case entry != "":
		p.RunCmd = "python " + entry
		code := s.read(entry)
		if n := toPort(match(pyPort, code)); n != 0 {
			p.Port = n
		}
		if pyLocal.MatchString(code) {
			p.Notes = append(p.Notes, localOnlyNote)
		}
	default:
		p.Notes = append(p.Notes, core.T(
			"We could not find the file to start. Enter the start command, for example python main.py.",
			"Başlatılacak dosyayı bulamadık. Başlatma komutunu yazın, örneğin python main.py."))
	}
	installer, list := pythonInstaller(s)
	if installer == "" {
		p.Notes = append(p.Notes, core.T(
			"We found no list of the packages this project needs, so none will be installed. If it uses packages, add a requirements.txt, or commit the lock file of uv, Poetry or Pipenv.",
			"Bu projenin ihtiyaç duyduğu paketlerin listesini bulamadık, bu yüzden hiçbiri kurulmayacak. Paket kullanıyorsa bir requirements.txt ekleyin ya da uv, Poetry veya Pipenv kilit dosyasını depoya koyun."))
	}
	extra := ""
	// In a folder of lists the server may be named in one that is not used, for development.
	if server.pkg != "" && (strings.Contains(list, "/") || !strings.Contains(deps, server.pkg)) {
		extra = server.pkg
	}
	pythonRecipe(s, installer, list, deps, extra, &p)
	var node packageManager
	if pkg := readPackage(s); server.run != nil && pkg.Scripts["build"] != "" { // the pages' styles are built with Node
		node = findPackageManager(s, pkg)
		if node.name == "bun" { // the other recipe has an image for it
			node.setup = []string{"npm install -g bun"}
		}
		p.BuildCmd = node.run + "build"
		p.recipe.prepare = append([]string{aptInstall("nodejs", "npm")}, p.recipe.prepare...)
		p.recipe.copied = append(append(p.recipe.copied, node.setup...), node.install)
		p.recipe.finish = append(p.recipe.finish, "rm -rf node_modules")
	}

	entryCmd := p.RunCmd
	p.host = func(goos string) (string, string) {
		bin, python, srv, add := ".venv/bin/", "python3", server, extra
		// uv, Poetry and Pipenv get a folder of their own: inside .venv they and the app could need different
		// versions of the same package.
		at := pythonTools{tools: ".gocker-tools/bin/", venv: bin, list: ".gocker-tools/requirements.txt"}
		if goos == "windows" {
			bin, python, srv, add = `.venv\Scripts\`, "python", windows, windows.pkg
			at = pythonTools{tools: `.gocker-tools\Scripts\`, venv: bin, list: `.gocker-tools\requirements.txt`}
		}
		steps := []string{python + " -m venv .venv"}
		if slices.Contains([]string{"uv", "poetry", "pipenv", "project"}, installer) {
			steps = append(steps, python+" -m venv .gocker-tools")
		}
		if in := at.install(installer, list); in != "" {
			steps = append(steps, in)
		}
		if add != "" {
			steps = append(steps, at.add(installer, add))
		}
		if node.name != "" {
			in, assets := node.install, p.BuildCmd
			if node.name == "yarn" && node.env == nil { // the old Yarn needs no installation of its own
				const yarn = "npx --yes --package=yarn@1 -- "
				in, assets = yarn+in, yarn+assets
			}
			steps = append(steps, withDevPackages(goos, in), assets)
		}
		if collect != "" {
			steps = append(steps, bin+collect)
		}
		run := ""
		if srv.run != nil {
			run = bin + srv.run("127.0.0.1", portVar(goos))
		} else if entryCmd != "" {
			run = bin + entryCmd
		}
		return strings.Join(steps, " && "), run
	}
	return p, true
}

// pythonFile finds the file whose code matches re.
func pythonFile(s source, re *lazyre.Regexp) string {
	for _, f := range pythonFiles(s) {
		if safePath.MatchString(f) && re.MatchString(s.read(f)) {
			return f
		}
	}
	return ""
}

// pythonDeps is the text of every file that may name a package, in lower case.
func pythonDeps(s source) string {
	var b strings.Builder
	for _, f := range append([]string{"requirements.txt", "pyproject.toml", "Pipfile", "setup.py"}, s.withSuffix("requirements", ".txt")...) {
		b.WriteString(s.read(f) + "\n")
	}
	return strings.ToLower(b.String())
}

var (
	pyProject = lazyre.New(`(?m)^\s*\[project\]`)
	pyPoetry  = lazyre.New(`(?m)^\s*\[tool\.poetry\.dependencies\]`)
)

// pythonInstaller tells which tool the project keeps its package list with, and the file for pip.
func pythonInstaller(s source) (tool, list string) {
	project := s.read("pyproject.toml")
	folder := s.first("requirements/production.txt", "requirements/prod.txt", "requirements/base.txt")
	switch {
	case s.isFile("uv.lock"):
		return "uv", ""
	case s.isFile("poetry.lock"):
		return "poetry", ""
	case s.isFile("requirements.txt"):
		return "pip", "requirements.txt"
	case s.isFile("Pipfile.lock"):
		return "pipenv", ""
	case folder != "":
		return "pip", folder
	case pyProject.MatchString(project):
		return "project", ""
	case pyPoetry.MatchString(project):
		return "poetry", ""
	case s.isFile("setup.py"):
		return "setup", ""
	}
	return "", ""
}

// pythonTools says where things are; folders end in a slash or are empty.
type pythonTools struct {
	tools string // where uv, Poetry and Pipenv are installed
	venv  string // the project's own python
	list  string // a file Pipenv may write
}

// install returns the command that fills .venv.
func (t pythonTools) install(tool, list string) string {
	get := func(name string) string { return t.tools + "python -m pip install " + name + " && " + t.tools }
	switch tool {
	case "uv":
		return get("uv") + "uv sync --frozen --no-dev --no-install-project"
	case "poetry":
		return get("poetry") + "poetry install --only main --no-root --no-interaction"
	case "pipenv":
		return get("pipenv") + "pipenv requirements > " + t.list + " && " + t.venv + "python -m pip install -r " + t.list
	case "pip":
		return t.venv + "python -m pip install -r " + list
	case "project": // only the packages: making a package of the app itself fails when it has several folders
		return get("uv") + "uv pip install --python .venv -r pyproject.toml"
	case "setup":
		return t.venv + "python -m pip install ."
	}
	return ""
}

// add returns the command that installs one more package.
func (t pythonTools) add(tool, name string) string {
	if tool == "uv" || tool == "project" { // uv may have made a new .venv, and its own have no pip
		return t.tools + "uv pip install --python .venv " + name
	}
	return t.venv + "python -m pip install " + name
}

func pythonRecipe(s source, installer, list, deps, extra string, p *Plan) {
	// The full image has Git, a compiler and the libraries of databases, which some packages need while they
	// are installed.
	base := "python:" + pythonVersion(s)
	r := recipe{
		base: base, baseEnv: []string{"PATH=/app/.venv/bin:$PATH", "PIP_NO_CACHE_DIR=1", "PIP_DISABLE_PIP_VERSION_CHECK=1"},
		image: base + "-slim", env: []string{"PATH=/app/.venv/bin:$PATH", "PYTHONUNBUFFERED=1", "PYTHONDONTWRITEBYTECODE=1"},
	}
	setup := addUser
	var libs []string
	if pyPostgres.MatchString(deps) {
		libs = append(libs, "libpq5")
	}
	if pyMySQL.MatchString(deps) {
		libs = append(libs, "libmariadb3")
	}
	if len(libs) > 0 {
		setup = aptInstall(libs...) + " && " + setup
	}
	r.setup = []string{setup}
	r.prepare = append(r.prepare, "python -m venv .venv")
	at := pythonTools{tools: "/usr/local/bin/", list: "/tmp/requirements.txt"}
	if in := at.install(installer, list); in != "" {
		r.install = append(r.install, in)
	}
	if extra != "" {
		r.install = append(r.install, at.add(installer, extra))
	}
	switch installer {
	case "uv":
		// uv downloads a Python of its own when the project insists on another one; it has to travel with the app.
		r.baseEnv = append(r.baseEnv, "UV_PYTHON_INSTALL_DIR=/app/.python")
		r.manifests = []string{"pyproject.toml", "uv.lock"}
	case "poetry":
		r.manifests = s.existing("pyproject.toml", "poetry.lock")
	case "pipenv":
		r.manifests = s.existing("Pipfile", "Pipfile.lock")
	case "project":
		r.manifests = []string{"pyproject.toml"}
	case "pip":
		if list == "requirements.txt" && !pyLocalFile.MatchString(s.read(list)) {
			r.manifests = []string{list}
		}
	}
	if list == "" && pyLocalPackage.MatchString(s.read("pyproject.toml")+s.read("Pipfile")) {
		r.manifests = nil
	}
	p.recipe = r
}

var (
	// pyLocalFile finds requirements that point at other files of the project.
	pyLocalFile = lazyre.New(`(?m)^\s*(?:-r|-c|-e|--requirement|--constraint|--editable|\.|file:)`)
	// pyLocalPackage finds packages that lie in the project itself.
	pyLocalPackage = lazyre.New(`\bpath\s*=|\bworkspace\s*=|\[tool\.uv\.workspace\]|(?m:^\s*dynamic\s*=\s*\[[^\]]*dependencies)`)
)
