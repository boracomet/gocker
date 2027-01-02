package catalog

import (
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

// Categories.
const (
	categoryApp      = "app"
	categoryDatabase = "database"
)

// all is the shelf in the order people see it: databases first, then apps.
var all = known(slices.Concat(databases, several, apps, more, wishes))

// elsewhere is shown beside them, but nobody can start it here: Get does not know it.
var elsewhere = known([]Template{{
	ID: "gockpit", Name: "Gockpit", Category: categoryApp, Icon: "globe", Web: true, MemoryMB: 1024, Fields: []Field{},
	Description: core.T(
		"A free hosting panel from the maker of Gocker: websites with PHP and other languages, databases, e-mail, backups and customers on a server of your own. It is an early version, so try it on a server you can do without.",
		"Gocker'ı yapandan ücretsiz bir barındırma paneli: kendi sunucunuzda PHP ve başka dillerle web siteleri, veritabanları, e-posta, yedekler ve müşteriler. Erken bir sürümdür, bu yüzden vazgeçebileceğiniz bir sunucuda deneyin."),
	Elsewhere: &Elsewhere{
		Needs: core.T(
			"Gockpit looks after a whole server, so Gocker cannot start it as an app. Take an empty server with Debian 12 or 13, or Ubuntu 22.04 or 24.04, and at least 1 GB of memory. Do not use the machine Gocker runs on: both want the ports for websites.",
			"Gockpit bütün bir sunucuyu yönetir, bu yüzden Gocker onu uygulama olarak başlatamaz. Debian 12 ya da 13 veya Ubuntu 22.04 ya da 24.04 kurulu, en az 1 GB belleği olan boş bir sunucu alın. Gocker'ın çalıştığı makineyi kullanmayın: ikisi de web sitelerinin bağlantı noktalarını ister."),
		Commands: []string{"curl -fsSLO https://github.com/boracomet/gockpit/releases/latest/download/install.sh", "sh install.sh"},
		Guide:    "https://gockpit.com/docs/",
	},
}})

// All returns every template that comes with Gocker. The parts of a template are shared, so callers must not change them.
func All() []Template { return slices.Clone(all) }

// Get returns one of them.
func Get(id string) (Template, bool) {
	i := slices.IndexFunc(all, func(t Template) bool { return t.ID == id })
	if i < 0 {
		return Template{}, false
	}
	return all[i], true
}

func plain(key, value string) core.EnvVar { return core.EnvVar{Key: key, Value: value} }

func secret(key, value string) core.EnvVar { return core.EnvVar{Key: key, Value: value, Secret: true} }

func volume(name, path string) core.Volume { return core.Volume{Name: name, Path: path} }
