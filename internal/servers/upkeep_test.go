package servers

import (
	"errors"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
	gruntime "github.com/boracomet/gocker/internal/runtime"
)

// Somebody removed the container on the server: the sites have to come back by themselves.
func TestFrontComesBack(t *testing.T) {
	w, v, f, _ := sheltering(t)
	ctx := t.Context()
	f.state = gruntime.FrontState{Running: true, Start: "one", Made: time.Now(), Version: "v2.11.0"}
	round := func() { w.s.upkeep(ctx, v); w.s.publish(ctx, v); w.s.tell(ctx, v) }
	round()
	round()
	if len(f.configs) != 1 || v.view(0).Front.Version != "v2.11.0" {
		t.Fatalf("%d %+v", len(f.configs), v.view(0).Front)
	}
	f.state = gruntime.FrontState{}
	round()
	if len(f.configs) != 2 || len(notices(w)) != 0 {
		t.Errorf("it is put back without a word: %d %v", len(f.configs), notices(w))
	}

	f.state = gruntime.FrontState{Running: true, Start: "two", Made: time.Now()}
	round()
	f.state, f.refuse = gruntime.FrontState{}, func(string) error { return core.Conflict("ports_taken", core.T("Taken.", "Dolu.")) }
	round()
	v.retryAt = time.Time{}
	round()
	if got := notices(w); len(got) != 1 || got[0].Kind != core.EventServerDown || got[0].Body.EN != "Taken." {
		t.Fatalf("people learn it once: %+v", got)
	}
	f.refuse, v.retryAt = nil, time.Time{}
	round()
	if got := notices(w); len(got) != 2 || got[1].Kind != core.EventServerUp || !v.view(0).Front.On {
		t.Errorf("%+v", got)
	}
}

func TestRenewDue(t *testing.T) {
	day := 24 * time.Hour
	noon := time.Date(2027, 3, 10, 12, 0, 0, 0, time.Local)
	night := noon.Add(-9 * time.Hour)
	for _, x := range []struct {
		made, looked, now time.Time
		want              bool
	}{
		{night.Add(-29 * day), time.Time{}, night, false},
		{night.Add(-31 * day), time.Time{}, night, true},
		{noon.Add(-31 * day), time.Time{}, noon, false},
		{noon.Add(-38 * day), time.Time{}, noon, true},
		{night.Add(-400 * day), night.Add(-2 * day), night, false},
		{time.Time{}, time.Time{}, night, false},
	} {
		if got := renewDue(x.made, x.looked, x.now); got != x.want {
			t.Errorf("%+v: %v", x, got)
		}
	}
}

func TestRenew(t *testing.T) {
	w, v, f, _ := sheltering(t)
	ctx := t.Context()
	w.s.publish(ctx, v)
	w.s.tell(ctx, v)
	f.state = gruntime.FrontState{Running: true, Start: "one", Made: time.Now().Add(-60 * 24 * time.Hour)}
	f.renewErr = errors.New("it does not start")
	w.s.upkeep(ctx, v)
	w.s.upkeep(ctx, v)
	if f.renewals != 1 || v.view(0).Front.Stale.EN == "" || !v.view(0).Front.On || v.shelter.files != nil {
		t.Errorf("%d %+v", f.renewals, v.view(0).Front)
	}
	if next := v.renewed.Add(renewAfter); next.Before(time.Now().Add(6*24*time.Hour)) || next.After(time.Now().Add(8*24*time.Hour)) {
		t.Errorf("again in a week, not on %v", next)
	}
	f.renewErr, f.renewed, v.renewed = nil, true, time.Time{}
	w.s.upkeep(ctx, v)
	if f.renewals != 2 || v.view(0).Front.Stale.EN != "" {
		t.Errorf("%d %+v", f.renewals, v.view(0).Front)
	}
}

func notices(w *world) []core.Event {
	w.notes.mu.Lock()
	defer w.notes.mu.Unlock()
	return append([]core.Event{}, w.notes.list...)
}
