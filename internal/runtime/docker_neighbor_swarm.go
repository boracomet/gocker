package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

// swarmService is a service as the engine describes it. Its spec stays as it came, because all of it has to go back.
type swarmService struct {
	ID      string
	Version struct{ Index uint64 }
	Spec    json.RawMessage
}

// swarmSpec is the part of a spec we use.
type swarmSpec struct {
	Name         string
	Labels       labels
	TaskTemplate struct {
		ContainerSpec struct {
			Image           string
			Labels          labels
			StopGracePeriod time.Duration
		}
	}
	Mode struct {
		Replicated *struct{ Replicas *int }
		Global     *struct{}
	}
}

func (s swarmService) read() (swarmSpec, error) {
	var spec swarmSpec
	err := json.Unmarshal(s.Spec, &spec)
	return spec, err
}

// replicas is how many of a service should run. The engine leaves the number out when it is one.
func (s swarmSpec) replicas() int {
	switch r := s.Mode.Replicated; {
	case r == nil: // on every machine, or a job that comes to an end by itself
		return 0
	case r.Replicas == nil:
		return 1
	default:
		return *r.Replicas
	}
}

type swarmNode struct {
	NodeID           string
	LocalNodeState   string
	ControlAvailable bool
}

func (e *engine) swarm(ctx context.Context) (swarmNode, error) {
	var info struct{ Swarm swarmNode }
	err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info)
	return info.Swarm, err
}

var apiVersion = lazyre.New(`^1\.\d{1,3}$`)

// newest speaks the newest version of the API that the engine knows. In an older one it would leave out the newer
// parts of a service, and they would be lost when the service is sent back.
func (e *engine) newest(ctx context.Context) (*engine, error) {
	var v struct{ ApiVersion string }
	if err := e.call(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		return nil, err
	}
	out := *e
	if apiVersion.MatchString(v.ApiVersion) {
		out.api = v.ApiVersion
	}
	return &out, nil
}

// NeighborServices lists the services of Docker Swarm. There are none when Swarm is off or when another machine
// manages it.
func (d *Docker) NeighborServices(ctx context.Context) ([]core.NeighborService, error) {
	e, _, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	node, err := e.swarm(ctx)
	if err != nil {
		return nil, d.engineError(err)
	}
	if node.LocalNodeState != "active" || !node.ControlAvailable {
		return nil, nil
	}
	var found []swarmService
	if err := e.call(ctx, http.MethodGet, "/services", nil, nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	out := make([]core.NeighborService, 0, len(found))
	for _, f := range found {
		spec, err := f.read()
		if err != nil {
			return nil, err
		}
		all := map[string]string{}
		maps.Copy(all, spec.TaskTemplate.ContainerSpec.Labels)
		maps.Copy(all, spec.Labels)
		out = append(out, core.NeighborService{ID: f.ID, Name: spec.Name, Labels: all, Image: askedFor(spec.TaskTemplate.ContainerSpec.Image),
			Replicas: spec.replicas(), Global: spec.Mode.Global != nil})
	}
	slices.SortFunc(out, func(a, b core.NeighborService) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// ScaleNeighbor changes how many of a service run and nothing else about it. With 0 it waits until all of them on this
// machine have ended, so that nobody writes to their data any more.
func (d *Docker) ScaleNeighbor(ctx context.Context, service string, replicas int) error {
	if !neighborRef.MatchString(service) || replicas < 0 {
		return core.ErrNotFound
	}
	e, _, err := d.connect(ctx)
	if err != nil {
		return err
	}
	if e, err = e.newest(ctx); err != nil {
		return d.engineError(err)
	}
	var s swarmService
	var spec swarmSpec
	for try := 1; ; try++ {
		err := e.call(ctx, http.MethodGet, "/services/"+service, nil, nil, &s)
		if hasStatus(err, http.StatusNotFound) {
			return core.ErrNotFound.With(err)
		}
		if err != nil {
			return d.engineError(err)
		}
		if spec, err = s.read(); err != nil {
			return err
		}
		if spec.Mode.Replicated == nil {
			return core.Conflict("service_everywhere", core.Tf(
				"“%s” is set up to run on every machine, so its number cannot be changed.",
				"“%s” her makinede çalışacak şekilde ayarlanmış, bu yüzden sayısı değiştirilemez.", spec.Name))
		}
		if spec.replicas() == replicas {
			break
		}
		next, err := withValue(s.Spec, replicas, "Mode", "Replicated", "Replicas")
		if err != nil {
			return err
		}
		err = e.call(ctx, http.MethodPost, "/services/"+s.ID+"/update", url.Values{"version": {strconv.FormatUint(s.Version.Index, 10)}}, next, nil)
		if err == nil {
			break
		}
		var a *apiError
		if try < 5 && errors.As(err, &a) && strings.Contains(a.Message, "out of sequence") { // somebody changed it meanwhile
			continue
		}
		if replicas > 0 {
			return d.orElse(err, errNeighborSleeps(spec.Name))
		}
		return d.orElse(err, errNeighborStays(spec.Name))
	}
	if replicas > 0 {
		return nil
	}
	limit := max(spec.TaskTemplate.ContainerSpec.StopGracePeriod, neighborGrace*time.Second) + 2*stopTimeout
	return d.awaitEnd(ctx, e, s.ID, spec.Name, limit)
}

// withValue changes one value deep inside of a JSON object. Everything around it stays, also what this program does
// not know.
func withValue(raw json.RawMessage, value any, keys ...string) (json.RawMessage, error) {
	if len(keys) == 0 {
		return json.Marshal(value)
	}
	all := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, err
	}
	inner, err := withValue(all[keys[0]], value, keys[1:]...)
	if err != nil {
		return nil, err
	}
	all[keys[0]] = inner
	return json.Marshal(all)
}

// awaitEnd waits until nothing of a service runs on this machine any more.
func (d *Docker) awaitEnd(ctx context.Context, e *engine, service, name string, limit time.Duration) error {
	node, err := e.swarm(ctx)
	if err != nil {
		return d.engineError(err)
	}
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for pause := 50 * time.Millisecond; ; pause = min(2*pause, 2*time.Second) {
		busy, err := e.serviceRuns(limited, service, node.NodeID)
		if err == nil && !busy {
			return nil
		}
		if err != nil && limited.Err() == nil {
			return d.orElse(err, errNeighborStays(name))
		}
		select {
		case <-time.After(pause):
		case <-limited.Done():
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			return errNeighborStays(name).With(errors.New("its tasks did not end in time"))
		}
	}
}

// serviceRuns looks at the tasks, one of which may be about to start, and at the containers, because the manager can
// hear a little late how they are.
func (e *engine) serviceRuns(ctx context.Context, service, node string) (bool, error) {
	filter := map[string][]string{"service": {service}}
	if node != "" {
		filter["node"] = []string{node}
	}
	raw, err := json.Marshal(filter)
	if err != nil {
		return false, err
	}
	var tasks []struct{ Status struct{ State string } }
	if err := e.call(ctx, http.MethodGet, "/tasks", url.Values{"filters": {string(raw)}}, nil, &tasks); err != nil {
		return false, err
	}
	for _, t := range tasks {
		switch t.Status.State {
		case "complete", "shutdown", "failed", "rejected", "remove", "orphaned":
		default:
			return true, nil
		}
	}
	var up []struct{ Labels labels }
	if err := e.call(ctx, http.MethodGet, "/containers/json", withLabels(labels{labelSwarmID: service}), nil, &up); err != nil {
		return false, err
	}
	return slices.ContainsFunc(up, func(c struct{ Labels labels }) bool { return c.Labels[labelSwarmID] == service }), nil
}
