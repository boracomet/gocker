package runtime

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// FrontState is how the front of a server is doing.
type FrontState struct {
	Running bool
	Start   string    // of this run; it changes when the container starts again or is another one
	Made    time.Time // when the container was made
	Version string    // of the web server, "" when its image does not say
}

// front finds the container; ok is false when there is none of this panel.
func (d *Docker) front(ctx context.Context) (c container, ok bool, err error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return c, false, err
	}
	c, err = e.inspect(ctx, frontName(panel))
	if hasStatus(err, http.StatusNotFound) {
		return c, false, nil
	}
	if err != nil {
		return c, false, d.engineError(err)
	}
	return c, c.isFront(panel), nil
}

// FrontState looks at the front. Without one it is not running.
func (d *Docker) FrontState(ctx context.Context) (FrontState, error) {
	c, ok, err := d.front(ctx)
	if err != nil || !ok {
		return FrontState{}, err
	}
	return FrontState{Running: c.State.Running, Start: c.ID + " " + c.State.StartedAt.UTC().Format(time.RFC3339Nano), Made: c.Created,
		Version: c.Config.Labels["org.opencontainers.image.version"]}, nil
}

// InFront runs a command in the front.
func (d *Docker) InFront(ctx context.Context, s core.ExecSpec) (int, error) {
	c, ok, err := d.front(ctx)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, errNotRunning
	}
	return d.Exec(ctx, c.ID, s)
}

const (
	frontAside = "-before" // behind the name of a front whose successor has to prove itself
	// frontReady waits until the web server runs with the configuration it had before.
	frontReady = `n=0; until wget -q -O /dev/null http://127.0.0.1:2019/config/apps/http/servers/plain; do n=$((n+1)); [ $n = 60 ] && exit 1; sleep 0.25; done`
	proveTime  = 45 * time.Second
)

func (c container) isFront(panel string) bool {
	return c.Config.Labels.ours(panel) && c.Config.Labels[labelFront] != ""
}

// holdFront lets one at a time change the front: a server can be removed while its front is being renewed.
func (d *Docker) holdFront(ctx context.Context) (release func(), err error) {
	select {
	case d.fronts <- struct{}{}:
		return func() { <-d.fronts }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// settleFront clears up when a change to a newer front was cut off in the middle: one that runs stays, otherwise the
// one from before comes back.
func settleFront(ctx context.Context, e *engine, panel string) error {
	name := frontName(panel)
	old, err := e.inspect(ctx, name+frontAside)
	if hasStatus(err, http.StatusNotFound) || err == nil && !old.isFront(panel) {
		return nil
	}
	if err != nil {
		return err
	}
	c, err := e.inspect(ctx, name)
	switch {
	case err == nil && !c.isFront(panel):
		return nil
	case err == nil && c.State.Running && !c.State.Restarting:
		return e.remove(ctx, old.ID)
	case err == nil:
		if err := e.remove(ctx, c.ID); err != nil {
			return err
		}
	case !hasStatus(err, http.StatusNotFound):
		return err
	}
	return e.rename(ctx, old.ID, name)
}

func (e *engine) rename(ctx context.Context, id, name string) error {
	return e.call(ctx, http.MethodPost, "/containers/"+id+"/rename", url.Values{"name": {name}}, nil, nil)
}

// RenewFront downloads the web server and changes to it when it is a newer one. Certificates and configuration lie in
// volumes, which stay. Visitors wait a few seconds; when the new one does not start, the old one goes on.
func (d *Docker) RenewFront(ctx context.Context) (changed bool, err error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return false, err
	}
	c, ok, err := d.front(ctx)
	if err != nil || !ok || !c.State.Running {
		return false, err
	}
	if err := d.pullImage(ctx, e, frontImage, nil); err != nil {
		return false, err
	}
	i, err := e.image(ctx, frontImage)
	if err != nil {
		return false, d.engineError(err)
	}
	if i.ID == "" || i.ID == c.Image {
		return false, nil
	}
	release, err := d.holdFront(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	if c, ok, err = d.front(ctx); err != nil || !ok || !c.State.Running { // somebody took it away meanwhile
		return false, err
	}
	if err := settleFront(ctx, e, panel); err != nil {
		return false, d.engineError(err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute) // never stop in the middle
	defer cancel()
	name := frontName(panel)
	if err := e.rename(ctx, c.ID, name+frontAside); err != nil {
		return false, d.engineError(err)
	}
	err = e.callWithin(ctx, 2*stopTimeout, http.MethodPost, "/containers/"+c.ID+"/stop", url.Values{"t": {"10"}}, nil, nil)
	if err == nil {
		err = d.proveFront(ctx, e, panel, name)
	}
	if err == nil {
		err = d.engineError(e.remove(ctx, c.ID))
		if old, gone := e.image(ctx, c.Image); gone == nil && len(old.RepoTags) == 0 { // Docker keeps it when somebody else uses it
			_ = e.call(ctx, http.MethodDelete, "/images/"+c.Image, nil, nil, nil)
		}
		return true, err
	}
	// The way back.
	if now, ok, _ := d.front(ctx); ok && now.ID != c.ID {
		_ = e.remove(ctx, now.ID)
	}
	back := errors.Join(e.rename(ctx, c.ID, name), e.call(ctx, http.MethodPost, "/containers/"+c.ID+"/start", nil, nil, nil))
	return false, errFront.With(errors.Join(err, back))
}

func (d *Docker) proveFront(ctx context.Context, e *engine, panel, name string) error {
	c, err := d.startFront(ctx, e, panel, name)
	if err != nil {
		return err
	}
	if err := letFrontEverywhere(ctx, e, panel, c); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, proveTime)
	defer cancel()
	code, err := d.Exec(ctx, c.ID, core.ExecSpec{Cmd: []string{"sh", "-c", frontReady}})
	if err == nil && code != 0 {
		err = errors.New("the newer web server does not answer")
	}
	return err
}
