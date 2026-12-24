package build

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

type composerJSON struct {
	Require      map[string]string `json:"require"`
	Repositories json.RawMessage   `json:"repositories"`
}

var (
	phpEight = lazyre.New(`\b8(?:\.(\d))?`)
	phpSeven = lazyre.New(`\b7\.\d`)
)

func phpVersion(want string) string {
	if m := phpEight.FindStringSubmatch(want); m != nil {
		pinned := strings.HasPrefix(want, "~8.") && strings.Count(want, ".") == 2 || strings.HasSuffix(want, ".*")
		if m[1] == "5" || (pinned && m[1] >= "1" && m[1] <= "4") {
			return "8." + m[1]
		}
	} else if phpSeven.MatchString(want) && !strings.Contains(want, ">") {
		return "7.4"
	}
	return "8.4"
}

// phpExtensions are the ones the official image can compile: packages needed for it, and how it is switched on.
var phpExtensions = map[string]struct{ packages, configure string }{
	"bcmath": {}, "exif": {}, "pcntl": {}, "sockets": {}, "mysqli": {}, "pdo_mysql": {},
	"gd":        {"libpng-dev libjpeg62-turbo-dev libfreetype6-dev", "docker-php-ext-configure gd --with-jpeg --with-freetype"},
	"intl":      {"libicu-dev", ""},
	"zip":       {"libzip-dev", ""},
	"soap":      {"libxml2-dev", ""},
	"pgsql":     {"libpq-dev", ""},
	"pdo_pgsql": {"libpq-dev", ""},
}

// phpBuiltin are part of the image already.
var phpBuiltin = []string{"ctype", "curl", "date", "dom", "fileinfo", "filter", "hash", "iconv", "json", "libxml", "mbstring", "openssl", "pcre", "pdo", "pdo_sqlite", "phar", "posix", "readline", "session", "simplexml", "sodium", "spl", "sqlite3", "tokenizer", "xml", "xmlreader", "xmlwriter", "zlib", "opcache"}

func detectPHP(s source) (Plan, bool) {
	hasComposer := s.isFile("composer.json")
	if !hasComposer && s.first("index.php", "public/index.php") == "" {
		return Plan{}, false
	}
	var c composerJSON
	_ = json.Unmarshal([]byte(s.read("composer.json")), &c) // what could be read is used

	root := "/app"
	for _, d := range []string{"public", "web"} {
		if s.isFile(d + "/index.php") {
			root = "/app/" + d
			break
		}
	}
	p := Plan{Lang: "php", Label: "PHP", Port: 8080, RunCmd: "apache2-foreground"}
	laravel, symfony := s.isFile("artisan"), false
	if laravel {
		p.Label = "PHP (Laravel)"
		p.Notes = append(p.Notes, core.T(
			"Laravel needs APP_KEY. Create one with php artisan key:generate --show and add it to the app's variables.",
			"Laravel için APP_KEY gerekir. php artisan key:generate --show komutuyla bir anahtar oluşturup uygulamanın değişkenlerine ekleyin."))
		if s.isDir("database/migrations") {
			p.Notes = append(p.Notes, migrationNote("php artisan migrate --force"))
		}
	} else if _, ok := c.Require["symfony/framework-bundle"]; ok {
		p.Label, symfony = "PHP (Symfony)", true
	}

	ext, unknown := phpWanted(c, laravel)
	if len(unknown) > 0 {
		names := strings.Join(unknown, ", ")
		p.Notes = append(p.Notes, core.Tf(
			"This project asks for PHP extensions that Gocker does not add by itself: %s. If the app needs them, add a Dockerfile.",
			"Bu proje Gocker'ın kendiliğinden eklemediği PHP eklentileri istiyor: %s. Uygulama bunlara ihtiyaç duyuyorsa bir Dockerfile ekleyin.", names))
	}
	r := recipe{
		base:  "composer:2",
		image: "php:" + phpVersion(c.Require["php"]) + "-apache",
		setup: []string{phpExtensionLines(ext), phpApache(root, s.isFile(strings.TrimPrefix(root+"/.htaccess", "/app/"))), addUser},
	}
	if hasComposer {
		install := "composer install --no-dev --no-interaction --prefer-dist --ignore-platform-reqs --no-scripts"
		if len(c.Repositories) == 0 {
			r.manifests = append([]string{"composer.json"}, s.existing("composer.lock")...)
			r.install = []string{install + " --no-autoloader"}
		} else {
			r.install = []string{install}
		}
		r.copied = []string{"composer dump-autoload --optimize --no-dev --no-scripts"}
	}
	if symfony { // its .env file, which is part of the repository, says "dev"
		r.baseEnv = []string{"APP_ENV=prod", "APP_DEBUG=0"}
		r.env = r.baseEnv
	}
	in := ""
	if pkg := readPackage(s); s.isFile("package.json") && pkg.Scripts["build"] != "" { // styles and scripts of the pages
		r.prepare = []string{"apk add --no-cache nodejs npm"}
		in = "npm install"
		if s.first("package-lock.json") != "" {
			in = "npm ci"
		}
		r.copied = append(r.copied, in)
		p.BuildCmd = "npm run build"
		r.finish = []string{"rm -rf node_modules"}
	}
	p.recipe = r
	public := strings.TrimPrefix(strings.TrimPrefix(root, "/app"), "/")
	p.host = func(goos string) (string, string) {
		var steps []string
		if hasComposer {
			steps = append(steps, "composer install --no-dev --no-interaction --optimize-autoloader")
		}
		if in != "" {
			steps = append(steps, withDevPackages(goos, in), "npm run build")
		}
		build, run := strings.Join(steps, " && "), phpServer(goos, public)
		if symfony {
			set := `export APP_ENV="${APP_ENV:-prod}" APP_DEBUG="${APP_DEBUG:-0}" && `
			if goos == "windows" {
				set = `(if not defined APP_ENV set "APP_ENV=prod") & (if not defined APP_DEBUG set "APP_DEBUG=0") & `
			}
			build, run = set+build, set+run
		}
		return build, run
	}
	return p, true
}

// phpRouter keeps visitors away from hidden files such as .env; PHP's own server would hand them out.
const phpRouter = `<?php
if (preg_match('~[/\\\\]\.(?!well-known(/|$))~', rawurldecode(explode('?', $_SERVER['REQUEST_URI'])[0]))) {
    http_response_code(404);
    return true;
}
return false;
`

// phpServer starts PHP's own server. It is written as one command that also works with a person's own build
// command, and in Base64 because the shells of Unix and Windows disagree about quotes.
func phpServer(goos, public string) string {
	const file = ".gocker-router.php"
	if public == "" {
		public = "."
	}
	serve := "php -S 127.0.0.1:" + portVar(goos) + " -t " + public + " " + file
	if goos != "windows" { // otherwise one slow page makes everybody wait
		serve = withEnv(goos, []string{"PHP_CLI_SERVER_WORKERS=4"}, serve)
	}
	return `php -r "file_put_contents('` + file + `', base64_decode('` + base64.StdEncoding.EncodeToString([]byte(phpRouter)) + `'));" && ` + serve
}

// phpWanted returns the extensions to compile, and those the project asks for that we cannot.
func phpWanted(c composerJSON, laravel bool) (ext, unknown []string) {
	ext = []string{"mysqli", "pdo_mysql"}
	if laravel {
		ext = append(ext, "bcmath", "pdo_pgsql")
	}
	for name := range c.Require {
		name, ok := strings.CutPrefix(strings.ToLower(name), "ext-")
		if !ok || slices.Contains(phpBuiltin, name) {
			continue
		}
		if _, ok := phpExtensions[name]; ok {
			ext = append(ext, name)
		} else if safeName.MatchString(name) {
			unknown = append(unknown, name)
		}
	}
	slices.Sort(ext)
	slices.Sort(unknown)
	return slices.Compact(ext), unknown
}

func phpExtensionLines(ext []string) string {
	var packages, steps []string
	for _, e := range ext {
		x := phpExtensions[e]
		packages = append(packages, strings.Fields(x.packages)...)
		if x.configure != "" {
			steps = append(steps, x.configure)
		}
	}
	slices.Sort(packages)
	steps = append(steps, "docker-php-ext-install "+strings.Join(ext, " "))
	if packages = slices.Compact(packages); len(packages) > 0 {
		steps = append([]string{aptInstall(packages...)}, steps...)
	}
	return strings.Join(steps, " && ")
}

// phpApache makes Apache listen on PORT and serve root. Apache fills in ${PORT} when it starts.
func phpApache(root string, htaccess bool) string {
	dir := []string{"AllowOverride All", "Require all granted"}
	if !htaccess {
		dir = append(dir, "FallbackResource /index.php") // frameworks answer every address from one file
	}
	conf := []string{"<VirtualHost *:${PORT}>", "DocumentRoot " + root, "<Directory " + root + ">"}
	conf = append(append(conf, dir...), "</Directory>",
		// Hidden files such as .env hold secrets. These sections win over the ones above and over .htaccess.
		`<DirectoryMatch "/\.(?!well-known(/|$))">`, "Require all denied", "</DirectoryMatch>",
		`<FilesMatch "^\.(?!well-known$)">`, "Require all denied", "</FilesMatch>")
	if root == "/app" { // the whole project is inside the public folder, not only its pages
		conf = append(conf,
			`<FilesMatch "^composer\.(json|lock)$|\.(?i:sql|ya?ml|ini|log)$">`, "Require all denied", "</FilesMatch>",
			// Styles and pictures of packages may be used by the pages; their programs are only for PHP itself.
			`<DirectoryMatch "^/app/vendor(/|$)">`, `<FilesMatch "\.(?i:php\d?|phtml|phar)$">`, "Require all denied", "</FilesMatch>", "</DirectoryMatch>")
	}
	conf = append(conf, "</VirtualHost>")
	return `a2enmod rewrite && printf '%s\n' 'ServerName localhost' 'Listen ${PORT}' > /etc/apache2/ports.conf && printf '%s\n' '` +
		strings.Join(conf, `' '`) + `' > /etc/apache2/sites-available/000-default.conf`
}
