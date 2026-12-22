package catalog

import (
	"slices"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// Categories.
const (
	categoryApp      = "app"
	categoryDatabase = "database"
)

// all is the shelf in the order people see it: databases first, then apps.
var all = slices.Concat(databases, apps)

// All returns every template. The parts of a template are shared, so callers must not change them.
func All() []Template { return slices.Clone(all) }

// Get returns one template.
func Get(id string) (Template, bool) {
	i := slices.IndexFunc(all, func(t Template) bool { return t.ID == id })
	if i < 0 {
		return Template{}, false
	}
	return all[i], true
}

type module struct{}

// New returns the part of the API that lists the catalog.
func New() httpx.Module { return module{} }

func (module) Routes(_, api *gin.RouterGroup) {
	api.GET("/catalog", func(c *gin.Context) { httpx.OK(c, gin.H{"items": all}) })
}

func plain(key, value string) core.EnvVar { return core.EnvVar{Key: key, Value: value} }

func secret(key, value string) core.EnvVar { return core.EnvVar{Key: key, Value: value, Secret: true} }

func volume(name, path string) core.Volume { return core.Volume{Name: name, Path: path} }
