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

type api struct{ drivers *core.Drivers }

// NewAPI serves GET /drivers: what this machine can run apps with. Everybody who is signed in may see it.
func NewAPI(drivers *core.Drivers) httpx.Module { return api{drivers} }

func (a api) Routes(_, api *gin.RouterGroup) { api.GET("/drivers", a.list) }

func (a api) list(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()
	items, all := []core.DriverStatus{}, a.drivers.All()
	for _, place := range slices.Sorted(maps.Keys(all)) { // docker, then process; servers have a page of their own
		if core.ServerOf(place) == "" {
			items = append(items, all[place].Status(ctx))
		}
	}
	httpx.OK(c, gin.H{"items": items})
}
