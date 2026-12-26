package deploy

import (
	"context"
	"log/slog"

	"github.com/boracomet/gocker/internal/core"
)

// dataKeeper is a driver whose artifacts can keep data outside the app's storage, as database images do.
type dataKeeper interface {
	KeepsData(ctx context.Context, artifact string, volumes []core.Volume) (bool, error)
	RemoveData(ctx context.Context, appID string) error
}

// keepsData reports whether two copies of a version must never run at the same time. When nobody can tell, the
// careful answer is yes.
func (s *Service) keepsData(ctx context.Context, drv core.Driver, appID, artifact string, vols []core.Volume) bool {
	if folders, err := s.st.HostFolders(ctx, appID); err != nil || writes(folders) {
		return true
	}
	k, ok := drv.(dataKeeper)
	if len(vols) > 0 || !ok || artifact == "" {
		return len(vols) > 0
	}
	ctx, cancel := context.WithTimeout(ctx, s.tm.ask)
	defer cancel()
	keeps, err := k.KeepsData(ctx, artifact, vols)
	if err != nil {
		slog.Warn("could not find out whether a version keeps data", "err", err)
	}
	return keeps || err != nil
}
