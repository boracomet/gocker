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
var all = slices.Concat(databases, several, apps, more)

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
