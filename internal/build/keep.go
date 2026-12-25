package build

import (
	"path"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// sqliteFiles are the places where a project of each language says that its database is a file.
var sqliteFiles = map[string][]string{
	"go":     {"go.mod"},
	"rust":   {"Cargo.toml"},
	"node":   {"package.json", "prisma/schema.prisma"},
	"php":    {".env.example", "config/database.php"},
	"python": {"requirements.txt", "app.py", "main.py"},
	"ruby":   {"config/database.yml"},
}

var (
	rubyLive      = lazyre.New(`(?ms)^production:.*`)
	laravelSQLite = lazyre.New(`['"]DB_CONNECTION['"]\s*,\s*['"]sqlite`)
)

func usesSQLite(s source, p Plan) bool {
	files := sqliteFiles[p.Lang]
	if project := match(pySettings, s.read("manage.py")); p.Lang == "python" && project != "" {
		dir := strings.ReplaceAll(project, ".", "/")
		files = append(slices.Clone(files), dir+"/settings.py", dir+"/settings/base.py")
	}
	return slices.ContainsFunc(files, func(name string) bool {
		text := s.read(name)
		switch name {
		case "config/database.php": // it lists every kind of database
			return laravelSQLite.MatchString(text)
		case "config/database.yml": // development nearly always uses a file
			text = rubyLive.FindString(text)
		}
		for line := range strings.Lines(text) {
			line = strings.TrimSpace(line)
			if strings.Contains(line, "sqlite") && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "//") && !strings.HasSuffix(line, "// indirect") {
				return true
			}
		}
		return false
	})
}

var workdirLine = lazyre.New(`(?im)^[ \t]*WORKDIR[ \t]+(/\S*)`)

// sqliteNote is for a project whose database would be empty again with each new version. dockerfile is the
// project's own one, "" when Gocker writes it.
func sqliteNote(p Plan, dockerfile string) core.Text {
	if p.Label == "Ruby on Rails" {
		home := path.Join("/app", p.dir)
		if m := workdirLine.FindAllStringSubmatch(dockerfile, -1); len(m) > 0 {
			home = m[len(m)-1][1]
		}
		return core.Tf(
			"This project seems to keep its database in a file (SQLite). A new version starts without it, unless its folder stays: write %s into the field “Folders that stay”. Uploads are kept there too.",
			"Bu proje veritabanını bir dosyada (SQLite) tutuyor gibi görünüyor. Klasörü saklanmazsa yeni sürüm bu dosya olmadan başlar: “Saklanacak klasörler” alanına %s yazın. Yüklenen dosyalar da orada saklanır.", path.Join(home, "storage"))
	}
	return core.T(
		"This project seems to keep its database in a file (SQLite). A new version starts without that file, unless its folder stays. Let your app keep the file in /data, and write /data into the field “Folders that stay”.",
		"Bu proje veritabanını bir dosyada (SQLite) tutuyor gibi görünüyor. Klasörü saklanmazsa yeni sürüm bu dosya olmadan başlar. Uygulamanız dosyayı /data klasöründe tutsun, “Saklanacak klasörler” alanına da /data yazın.")
}
