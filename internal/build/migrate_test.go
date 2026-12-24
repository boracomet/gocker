package build

import (
	"strings"
	"testing"
)

func TestProjectsThatChangeTheirDatabase(t *testing.T) {
	const django = "os.environ.setdefault('DJANGO_SETTINGS_MODULE', 'shop.settings')"
	for name, c := range map[string]struct {
		files files
		want  string
	}{
		"django":                   {files{"manage.py": django, "requirements.txt": "django"}, "python manage.py migrate --noinput"},
		"rails":                    {files{"Gemfile": "gem 'rails'", "config/application.rb": "", "db/migrate/1_a.rb": ""}, "bundle exec rails db:migrate"},
		"laravel":                  {files{"composer.json": "{}", "artisan": "", "public/index.php": "", "database/migrations/1.php": ""}, "php artisan migrate --force"},
		"prisma":                   {files{"package.json": `{"scripts":{"start":"node x"},"devDependencies":{"prisma":"6"}}`, "prisma/migrations/1/migration.sql": ""}, "npx prisma migrate deploy"},
		"prisma without a history": {files{"package.json": `{"scripts":{"start":"node x"},"dependencies":{"prisma":"6"}}`, "prisma/schema.prisma": ""}, ""},
		"rails without a database": {files{"Gemfile": "gem 'rails'", "config/application.rb": ""}, ""},
	} {
		p, err := Detect(project(t, c.files))
		if err != nil {
			t.Fatal(name, err)
		}
		got := ""
		for _, n := range p.Notes {
			if strings.Contains(n.EN, "before every new version") {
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
