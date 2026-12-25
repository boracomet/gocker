package deploy

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

type keepingDriver struct {
	*fakeDriver
	mu   sync.Mutex
	kept []string
	gone []string
}

func (k *keepingDriver) Versions() []string { return k.kept }

func (k *keepingDriver) Discard(_ context.Context, artifact string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.gone = append(k.gone, artifact)
	return nil
}

func TestVersionsThatWereCutOffAreRemovedAtTheStart(t *testing.T) {
	b := newBench(t)
	a := b.addApp(nil, nil, nil)
	for id, d := range map[string]struct{ status, artifact string }{
		"dep_cut": {core.DeployBuilding, ""}, "dep_live": {core.DeployLive, "compose/app_1/dep_live"}, "dep_waits": {core.DeployWaiting, ""},
	} {
		_, err := b.st.DB.Exec(`INSERT INTO deployments (id, app_id, number, status, trigger, artifact, created_at) VALUES (?,?,?,?,'manual',?,1)`, id, a.ID, len(id), d.status, d.artifact)
		b.must(err)
	}
	k := &keepingDriver{fakeDriver: b.drv, kept: []string{"compose/app_1/dep_cut", "compose/app_1/dep_live", "compose/app_1/dep_waits", "compose/app_1/dep_unknown"}}
	b.o.Drivers.Set(core.DriverCompose, k)
	b.recover(context.Background())
	b.until("the clean-up", func() bool { k.mu.Lock(); defer k.mu.Unlock(); return len(k.gone) > 0 })
	b.shutdown()
	b.wg.Wait()
	if !slices.Equal(k.gone, []string{"compose/app_1/dep_cut"}) {
		t.Errorf("%q", k.gone)
	}
}
