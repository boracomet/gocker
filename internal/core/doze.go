package core

import (
	"context"
	"sync/atomic"
	"time"
)

// How long nobody has to visit an app before it may sleep, in minutes.
const (
	MinSleepAfter     = 5
	DefaultSleepAfter = 30
	MaxSleepAfter     = 7 * 24 * 60
)

// Asleep tells that the app was stopped because nobody visited it. The next visitor wakes it.
func (a App) Asleep() bool { return a.AsleepAt > 0 && a.Desired == StateRunning }

// Doze is what everybody who uses an app shares with the deployer that lets it sleep. Whoever wants to use the app
// enters first and looks then whether it sleeps; the deployer marks it as asleep first and looks then whether somebody
// has entered. So one of the two always sees the other, without a lock.
type Doze struct {
	users  atomic.Int64
	last   atomic.Int64 // when somebody used it last, unix nanoseconds
	asleep atomic.Bool
	wake   func(context.Context) error
}

// NewDoze takes the function that wakes the app and returns when it answers. asleep may be wrong as long as wake then
// clears it.
func NewDoze(asleep bool, wake func(context.Context) error) *Doze {
	d := &Doze{wake: wake}
	d.asleep.Store(asleep)
	d.last.Store(time.Now().UnixNano())
	return d
}

func (d *Doze) Enter() { d.users.Add(1) }

// Leave is called once for every Enter.
func (d *Doze) Leave() {
	d.last.Store(time.Now().UnixNano())
	d.users.Add(-1)
}

// LeaveUnseen is Leave for one of Gocker's own looks at the app, which does not count as a visit.
func (d *Doze) LeaveUnseen() { d.users.Add(-1) }

// Asleep tells whether the app has to be woken before it can be used.
func (d *Doze) Asleep() bool { return d.asleep.Load() }

func (d *Doze) SetAsleep(on bool) { d.asleep.Store(on) }

func (d *Doze) InUse() bool { return d.users.Load() > 0 }

func (d *Doze) LastUse() time.Time { return time.Unix(0, d.last.Load()) }

func (d *Doze) Wake(ctx context.Context) error { return d.wake(ctx) }

// Awake wakes an app that sleeps and keeps it awake until done is called.
type Awake func(ctx context.Context, appID string) (done func(), err error)

// Keep is the call itself. Without the function no app ever sleeps.
func (a Awake) Keep(ctx context.Context, appID string) (done func(), err error) {
	if a == nil {
		return func() {}, nil
	}
	return a(ctx, appID)
}
