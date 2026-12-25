package build

import (
	"strings"
	"testing"
)

func TestProjectsWhoseDatabaseIsAFile(t *testing.T) {
	const manage = "os.environ.setdefault('DJANGO_SETTINGS_MODULE', 'shop.settings')"
	rails := func(yml string) files {
		return files{"Gemfile": "gem 'rails'", "config/application.rb": "", "config/database.yml": yml}
	}
	for name, c := range map[string]struct {
		files files
		want  string
	}{
		"django":               {files{"manage.py": manage, "requirements.txt": "django", "shop/settings.py": "DATABASES = {\n  'ENGINE': 'django.db.backends.sqlite3',\n}"}, "/data"},
		"django with a server": {files{"manage.py": manage, "requirements.txt": "django", "shop/settings.py": "# not sqlite3\n'ENGINE': 'django.db.backends.postgresql',"}, ""},
		"flask":                {files{"app.py": "from flask import Flask\napp = Flask(__name__)\nuri = 'sqlite:///x.db'", "requirements.txt": "flask"}, "/data"},
		"laravel":              {files{"composer.json": "{}", "artisan": "", "public/index.php": "", "config/database.php": "'default' => env('DB_CONNECTION', 'sqlite'),"}, "/data"},
		"laravel with mysql":   {files{"composer.json": "{}", "artisan": "", "public/index.php": "", "config/database.php": "'default' => env('DB_CONNECTION', 'mysql'), 'connections' => ['sqlite' => []]"}, ""},
		"prisma":               {files{"package.json": `{"scripts":{"start":"node x"}}`, "prisma/schema.prisma": "datasource db {\n  provider = \"sqlite\"\n}"}, "/data"},
		"node":                 {files{"package.json": `{"scripts":{"start":"node x"},"dependencies":{"better-sqlite3":"12"}}`}, "/data"},
		"node without":         {files{"package.json": `{"scripts":{"start":"node x"},"dependencies":{"pg":"8"}}`}, ""},
		"rails":                {rails("development:\n  adapter: sqlite3\nproduction:\n  database: storage/production.sqlite3\n"), "/app/storage"},
		"rails with a server":  {rails("development:\n  adapter: sqlite3\nproduction:\n  adapter: postgresql\n"), ""},
		"rails in its own way": {files{"Gemfile": "gem 'rails'", "config/application.rb": "", "Dockerfile": "FROM ruby\nWORKDIR /rails\n", "config/database.yml": "production:\n  adapter: sqlite3\n"}, "/rails/storage"},
		"go":                   {files{"go.mod": "module x\nrequire modernc.org/sqlite v1.40.0\n", "main.go": "package main"}, "/data"},
		"go by the way":        {files{"go.mod": "module x\nrequire (\n\tmodernc.org/sqlite v1.40.0 // indirect\n)\n", "main.go": "package main"}, ""},
	} {
		p, err := Detect(project(t, c.files))
		if err != nil {
			t.Fatal(name, err)
		}
		got := ""
		for _, n := range p.Notes {
			if strings.Contains(n.EN, "SQLite") {
				got += n.EN
				if !strings.Contains(n.TR, c.want) {
					t.Errorf("%s: %s", name, n.TR)
				}
			}
		}
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
}
