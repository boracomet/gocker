package runtime

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

type api struct{ drivers map[string]core.Driver }

// NewAPI serves GET /drivers: what this machine can run apps with. Everybody who is signed in may see it.
func NewAPI(drivers map[string]core.Driver) httpx.Module { return api{drivers} }

func (a api) Routes(_, api *gin.RouterGroup) { api.GET("/drivers", a.list) }

func (a api) list(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	items := make([]core.DriverStatus, 0, len(a.drivers))
	for _, name := range slices.Sorted(maps.Keys(a.drivers)) { // docker, then process
		items = append(items, a.drivers[name].Status(ctx))
	}
	httpx.OK(c, gin.H{"items": items})
}
