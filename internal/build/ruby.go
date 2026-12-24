package build

import (
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

var (
	rubyGemfile = lazyre.New(`(?m)^\s*ruby\s+["'](?:~>\s*|>=\s*|=\s*)?(\d+\.\d+(?:\.\d+)?)["']`)
	rubyFile    = lazyre.New(`^(?:ruby-)?(\d+\.\d+(?:\.\d+)?)\s*$`)
	rubyLoose   = lazyre.New(`(?m)^\s*ruby\s+["'](?:~>|>=)`)
)

// rubyVersion returns the image version. Bundler insists on the exact version a Gemfile names.
func rubyVersion(s source) string {
	gemfile := s.read("Gemfile")
	v := match(rubyFile, strings.TrimSpace(s.read(".ruby-version")))
	if v == "" {
		v = match(rubyGemfile, gemfile)
		if parts := strings.Split(v, "."); len(parts) == 3 && rubyLoose.MatchString(gemfile) {
			v = parts[0] + "." + parts[1]
		}
	}
	if v == "" || v < "2.7" {
		if strings.Contains(gemfile, "jekyll") || strings.Contains(gemfile, "github-pages") {
			return "3.3" // it uses parts of Ruby (bigdecimal and others) that 3.4 no longer brings along
		}
		return "3.4"
	}
	return v
}

func detectRuby(s source) (Plan, bool) {
	if !s.isFile("Gemfile") {
		return Plan{}, false
	}
	gems := s.read("Gemfile") + "\n" + s.read("Gemfile.lock")
	gem := func(name string) bool {
		return strings.Contains(gems, `"`+name+`"`) || strings.Contains(gems, "'"+name+"'") || strings.Contains(gems, "\n    "+name+" (")
	}
	p := Plan{Lang: "ruby", Label: "Ruby", Port: 9292}
	run := func(string, string) string { return "" }
	var env, buildEnv []string // buildEnv is only for the build command without a container
	buildCmd := ""
	switch {
	case s.isFile("config/application.rb"):
		p.Label, p.Port = "Ruby on Rails", 3000
		env = []string{"RAILS_ENV=production", "RAILS_LOG_TO_STDOUT=1", "RAILS_SERVE_STATIC_FILES=1"}
		run = func(host, port string) string { return "bundle exec rails server -b " + host + " -p " + port }
		if gem("sprockets-rails") || gem("propshaft") {
			// The real key stays out of the build. Rails before 7.1 does not know the first variable.
			dummy := []string{"SECRET_KEY_BASE_DUMMY=1", "SECRET_KEY_BASE=unused"}
			buildCmd = "bundle exec rails assets:precompile"
			buildEnv = append(dummy, "RAILS_ENV=production")
			p.BuildCmd = withEnv("linux", dummy, buildCmd)
		}
		p.Notes = append(p.Notes, core.T(
			"Rails needs RAILS_MASTER_KEY (from config/master.key) or SECRET_KEY_BASE. Add one of them to the app's variables.",
			"Rails için RAILS_MASTER_KEY (config/master.key dosyasında) ya da SECRET_KEY_BASE gerekir. Birini uygulamanın değişkenlerine ekleyin."))
		if s.isDir("db/migrate") {
			p.Notes = append(p.Notes, migrationNote("bundle exec rails db:migrate"))
		}
	case s.isFile("config.ru"):
		env = []string{"RACK_ENV=production"}
		run = func(host, port string) string {
			if gem("puma") {
				return "bundle exec puma -b tcp://" + host + ":" + port
			}
			return "bundle exec rackup -o " + host + " -p " + port
		}
	case s.isFile("_config.yml") && (gem("jekyll") || gem("github-pages")):
		p.Label, p.Port, p.StaticDir = "Ruby (Jekyll)", 8080, "_site"
		env = []string{"JEKYLL_ENV=production"}
		buildCmd, buildEnv = "bundle exec jekyll build", env
		p.BuildCmd = buildCmd
	default:
		f := s.first("app.rb", "main.rb", "server.rb")
		if f == "" {
			p.Notes = append(p.Notes, core.T(
				"We could not find the file to start. Enter the start command, for example bundle exec ruby app.rb.",
				"Başlatılacak dosyayı bulamadık. Başlatma komutunu yazın, örneğin bundle exec ruby app.rb."))
			break
		}
		if gem("sinatra") {
			p.Label, p.Port = "Ruby (Sinatra)", 4567
			env = []string{"APP_ENV=production"}
			run = func(host, port string) string { return "bundle exec ruby " + f + " -o " + host + " -p " + port }
		} else {
			run = func(string, string) string { return "bundle exec ruby " + f }
		}
	}
	p.RunCmd = run("0.0.0.0", "$PORT")
	if lock := s.read("Gemfile.lock"); lock != "" && !strings.Contains(lock, "linux") && !strings.Contains(lock, "\n  ruby\n") {
		p.Notes = append(p.Notes, core.T(
			"Gemfile.lock was made for another system only. Run bundle lock --add-platform x86_64-linux aarch64-linux and commit the file.",
			"Gemfile.lock yalnızca başka bir sistem için oluşturulmuş. bundle lock --add-platform x86_64-linux aarch64-linux komutunu çalıştırıp dosyayı depoya ekleyin."))
	}

	const install = `bundle config set --local path vendor/bundle && bundle config set --local without "development test" && bundle install`
	// The official image keeps Bundler's settings outside /app, where they would be lost between the stages.
	imageEnv := append([]string{"BUNDLE_PATH=/app/vendor/bundle", "BUNDLE_WITHOUT=development:test"}, env...)
	image := "ruby:" + rubyVersion(s) + "-slim"
	buildLibs, runLibs := []string{"build-essential", "git", "libyaml-dev", "pkg-config"}, []string{"libyaml-0-2"}
	if gem("pg") {
		buildLibs, runLibs = append(buildLibs, "libpq-dev"), append(runLibs, "libpq5")
	}
	if gem("mysql2") {
		buildLibs, runLibs = append(buildLibs, "default-libmysqlclient-dev"), append(runLibs, "libmariadb3")
	}
	p.recipe = recipe{
		base: image, baseEnv: imageEnv,
		manifests: append([]string{"Gemfile"}, s.existing("Gemfile.lock", ".ruby-version")...),
		install:   []string{"bundle install"},
		image:     image, env: imageEnv, setup: []string{aptInstall(runLibs...) + " && " + addUser},
	}
	if strings.Contains(s.read("Gemfile"), "path:") || strings.Contains(s.read("Gemfile"), "gemspec") {
		p.recipe.manifests = nil // it needs other files of the project
	}
	var node packageManager
	if s.isFile("package.json") && p.BuildCmd != "" { // the pages' styles are built with Node
		buildLibs = append(buildLibs, "nodejs", "npm")
		node = findPackageManager(s, readPackage(s))
		if node.name == "bun" { // the other recipe has an image for it
			node.setup = []string{"npm install -g bun"}
		}
		// Rails calls the package manager again by its name, so it has to stay installed.
		p.recipe.copied = append(slices.Clone(node.setup), node.install)
		p.recipe.finish = []string{"rm -rf node_modules"}
	}
	p.recipe.prepare = []string{aptInstall(buildLibs...)}
	p.host = func(goos string) (string, string) {
		steps, assets := []string{install}, buildCmd
		if node.name != "" {
			in := node.install
			if node.name == "yarn" && node.env == nil { // the old Yarn needs no installation of its own
				const yarn = "npx --yes --package=yarn@1 -- "
				in, assets = yarn+in, yarn+assets
			}
			steps = append(steps, withDevPackages(goos, in))
		}
		if assets != "" {
			steps = append(steps, withEnv(goos, buildEnv, assets))
		}
		cmd := run("127.0.0.1", portVar(goos))
		if cmd != "" {
			cmd = withEnv(goos, env, cmd)
		}
		return strings.Join(steps, " && "), cmd
	}
	return p, true
}
