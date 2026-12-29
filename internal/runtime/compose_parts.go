package runtime

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// Marks that compose itself puts on everything.
const (
	labelProject  = "com.docker.compose.project"
	labelKey      = "com.docker.compose.volume"
	labelNeeds    = "com.docker.compose.depends_on" // "db:service_healthy:false,…"
	labelOneOff   = "com.docker.compose.oneoff"
	labelFolder   = "com.docker.compose.project.working_dir"
	labelConfigs  = "com.docker.compose.project.config_files"
	labelTheirApp = "com.docker.compose.service"
)

// composePart is one container of a project.
type composePart struct{ container }

func (x composePart) service() string { return x.Config.Labels[labelService] }

func (x composePart) up() bool { return x.State.Running && !x.State.Restarting }

// needs lists the services this one waits for.
func (x composePart) needs() []string {
	var out []string
	for _, s := range strings.Split(x.Config.Labels[labelNeeds], ",") {
		if name, _, _ := strings.Cut(s, ":"); name != "" {
			out = append(out, name)
		}
	}
	return out
}

// carrier is the container whose network x uses, mostly its own. Without one it has no network, or the machine's.
func (x composePart) carrier(all []composePart) (composePart, bool) {
	m := x.HostConfig.NetworkMode
	if m == "host" || m == "none" {
		return x, false
	}
	id, shared := strings.CutPrefix(m, "container:")
	if !shared {
		return x, true
	}
	i := slices.IndexFunc(all, func(y composePart) bool { return y.ID == id })
	if i < 0 {
		return x, false
	}
	return all[i], true
}

// address is where this machine reaches a port of x.
func (x composePart) address(all []composePart, port int) string {
	if x.HostConfig.NetworkMode == "host" {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	at, ok := x.carrier(all)
	if !ok {
		return ""
	}
	best := ""
	for _, b := range at.NetworkSettings.Ports[strconv.Itoa(port)+"/tcp"] {
		if b.HostPort == "" || b.HostPort == "0" {
			continue
		}
		switch b.HostIp {
		case "127.0.0.1":
			return net.JoinHostPort("127.0.0.1", b.HostPort)
		case "", "0.0.0.0":
			best = net.JoinHostPort("127.0.0.1", b.HostPort)
		}
	}
	return best
}

// find returns an app and its containers. The ID may name one service of it.
func (c *Compose) find(ctx context.Context, id string) (app core.App, service string, all []composePart, err error) {
	appID, service := splitID(id)
	if !idPattern.MatchString(appID) {
		return app, service, nil, core.ErrNotFound
	}
	if app, err = c.o.Store.App(ctx, appID); err != nil {
		return app, service, nil, err
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return app, service, nil, err
	}
	all, err = c.parts(ctx, e, panel, appID)
	return app, service, all, err
}

// parts lists the containers of one app.
func (c *Compose) parts(ctx context.Context, e *engine, panel, appID string) ([]composePart, error) {
	all, err := c.partsOf(ctx, e, panel, labels{labelApp: appID})
	return all[appID], err
}

// partsOf lists containers by app.
func (c *Compose) partsOf(ctx context.Context, e *engine, panel string, more labels) (map[string][]composePart, error) {
	var found []listed
	q := withLabels(panelLabels(panel, more))
	q.Set("all", "1")
	if err := e.call(ctx, http.MethodGet, "/containers/json", q, nil, &found); err != nil {
		return nil, c.d.engineError(err)
	}
	var ours []listed
	for _, f := range found {
		if f.Labels.ours(panel) && f.Labels[labelService] != "" && f.Labels[labelHelper] == "" && !strings.EqualFold(f.Labels[labelOneOff], "true") && containerID.MatchString(f.Id) {
			ours = append(ours, f)
		}
	}
	got, err := e.look(ctx, ours, more != nil) // for one app every detail counts
	if err != nil {
		return nil, c.d.engineError(err)
	}
	out := map[string][]composePart{}
	for _, x := range got {
		app := x.Config.Labels[labelApp]
		out[app] = append(out[app], composePart{x})
	}
	for _, all := range out {
		slices.SortFunc(all, func(a, b composePart) int {
			return cmp.Or(strings.Compare(a.service(), b.service()), a.Created.Compare(b.Created), strings.Compare(a.ID, b.ID))
		})
	}
	return out, nil
}

// each runs do for 0…n-1, a few at a time.
func each(n int, do func(i int)) {
	var wg sync.WaitGroup
	hands := make(chan struct{}, 8)
	for i := range n {
		hands <- struct{}{}
		wg.Go(func() { defer func() { <-hands }(); do(i) })
	}
	wg.Wait()
}

// held lists what running containers may change on the disk of the machine.
func held(all []composePart) []string {
	var out []string
	for _, x := range all {
		for _, m := range x.Mounts {
			if m.Type == "bind" && m.RW && x.State.Running {
				out = append(out, m.Source)
			}
		}
	}
	return out
}

// instance sums up all containers of an app.
func (c *Compose) instance(app core.App, all []composePart, serve map[string][]int) core.Instance {
	in := core.Instance{ID: app.ID, AppID: app.ID, DeploymentID: app.CurrentID, Running: len(all) > 0, Ports: map[string]string{}}
	main := app.Compose.Service
	mainUp := main == ""
	for _, x := range all {
		if x.RestartCount < 0 || in.Restarts < 0 { // not known this time
			in.Restarts = -1
		} else {
			in.Restarts += x.RestartCount
		}
		mine := x.service() == main
		if x.up() {
			mainUp = mainUp || mine
			if at := x.State.StartedAt.UnixMilli(); at > 0 && (mine || (main == "" && at > in.StartedAt)) {
				in.StartedAt = at
			}
			for _, port := range serve[x.service()] {
				addr := x.address(all, port)
				if addr == "" {
					continue
				}
				if c.d.opts.Forward != nil {
					addr = c.d.opts.Forward(addr)
				}
				key := x.service() + ":" + strconv.Itoa(port)
				if in.Ports[key] == "" {
					in.Ports[key] = addr
				}
				if mine && port == app.Port && in.Addr == "" {
					in.Addr = addr
				}
			}
			continue
		}
		if mine || x.State.Restarting || x.State.ExitCode != 0 || (x.State.StartedAt.Year() <= 1 && x.RestartCount >= 0) {
			in.Running = false
			in.ExitCode = cmp.Or(in.ExitCode, x.State.ExitCode)
		}
	}
	if !slices.ContainsFunc(all, composePart.up) { // jobs that are done are not an app that runs
		in.Running = false
	}
	in.Running = in.Running && mainUp
	return in
}

// List returns one instance for every app that has containers here.
func (c *Compose) List(ctx context.Context) ([]core.Instance, error) {
	e, panel, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	found, err := c.partsOf(ctx, e, panel, nil)
	if err != nil {
		return nil, err
	}
	out := make([]core.Instance, 0, len(found))
	for _, id := range slices.Sorted(maps.Keys(found)) {
		app, err := c.o.Store.App(ctx, id)
		if errors.Is(err, core.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		serve, err := c.serve(ctx, app)
		if err != nil {
			return nil, err
		}
		in := c.instance(app, found[id], serve)
		for _, x := range found[id] {
			in.Rooms = append(in.Rooms, x.rooms(panel)...)
		}
		slices.Sort(in.Rooms)
		in.Rooms = slices.Compact(in.Rooms)
		out = append(out, in)
	}
	return out, nil
}

// PartStatus is one container for the pages.
type PartStatus struct {
	Service   string `json:"service"`
	Image     string `json:"image"`
	State     string `json:"state"` // running, restarting, done, stopped
	ExitCode  int    `json:"exitCode"`
	Restarts  int    `json:"restarts"`
	StartedAt int64  `json:"startedAt"`
	Ports     []int  `json:"ports"` // it answers on, inside
}

// Parts describes the containers of an app.
func (c *Compose) Parts(ctx context.Context, appID string) ([]PartStatus, error) {
	_, _, all, err := c.find(ctx, appID)
	if err != nil {
		return nil, err
	}
	out := make([]PartStatus, 0, len(all))
	for _, x := range all {
		p := PartStatus{Service: x.service(), Image: x.Config.Image, ExitCode: x.State.ExitCode, Restarts: x.RestartCount, Ports: []int{}}
		switch {
		case x.State.Restarting:
			p.State = "restarting"
		case x.State.Running:
			p.State, p.ExitCode = "running", 0
		case x.State.ExitCode == 0 && x.State.StartedAt.Year() > 1:
			p.State = "done"
		default:
			p.State = "stopped"
		}
		if x.State.StartedAt.Year() > 1 {
			p.StartedAt = x.State.StartedAt.UnixMilli()
		}
		for key := range x.NetworkSettings.Ports {
			if n, ok := strings.CutSuffix(key, "/tcp"); ok {
				if n, err := strconv.Atoi(n); err == nil {
					p.Ports = append(p.Ports, n)
				}
			}
		}
		slices.Sort(p.Ports)
		out = append(out, p)
	}
	return out, nil
}

// logLine is a line of one container with its time.
type stampedLine struct {
	at   time.Time
	text string
}

// readStamped takes lines apart. One without a time belongs to the line before it.
func readStamped(r io.Reader, emit func(stampedLine) bool) {
	in := bufio.NewScanner(r)
	in.Buffer(nil, maxLine+1) // the runtime record plus its newline
	var last time.Time
	for in.Scan() {
		line := in.Text()
		if stamp, rest, _ := strings.Cut(line, " "); len(stamp) >= 20 {
			if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
				last, line = at, rest
			}
		}
		if !emit(stampedLine{last, line}) {
			return
		}
	}
}

// Logs shows what one service writes, or all of them in the order in which they wrote it.
func (c *Compose) Logs(ctx context.Context, id string, o core.LogOptions) (io.ReadCloser, error) {
	_, service, all, err := c.find(ctx, id)
	if err != nil {
		return nil, err
	}
	e, panel, err := c.connect(ctx)
	if err != nil {
		return nil, err
	}
	appID, _ := splitID(id)
	mine := func(all []composePart) []composePart {
		return slices.DeleteFunc(all, func(x composePart) bool { return service != "" && x.service() != service })
	}
	if all = mine(all); len(all) == 0 {
		return nil, core.ErrNotFound
	}
	tail := tailOf(o)
	q := logQuery(o)
	q.Set("tail", strconv.Itoa(max(1, tail))) // the last line tells where to go on
	lines, ends, errs := make([][]stampedLine, len(all)), make([]time.Time, len(all)), make([]error, len(all))
	each(len(all), func(i int) {
		r, err := c.d.openLogs(ctx, e, all[i].container, false, true, maps.Clone(q))
		if err != nil {
			errs[i] = err
			return
		}
		defer r.Close()
		readStamped(r, func(l stampedLine) bool { lines[i], ends[i] = append(lines[i], l), l.at; return true })
	})
	if err := errors.Join(errs...); err != nil && !slices.ContainsFunc(errs, func(err error) bool { return err == nil }) {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	out := &joinedLogs{PipeReader: pr, cancel: cancel}
	width := 0
	for _, x := range all {
		width = max(width, len(x.service()))
	}
	say := func(name string, l stampedLine) error {
		text := l.text
		if service == "" {
			text = fmt.Sprintf("%-*s | %s", width, name, text)
		}
		if o.Stamped && !l.at.IsZero() {
			text = l.at.Format(time.RFC3339Nano) + " " + text
		}
		_, err := io.WriteString(pw, text+"\n")
		return err
	}
	go func() {
		defer cancel()
		type named struct {
			stampedLine
			name string
		}
		var old []named
		for i, l := range lines {
			for _, x := range l {
				old = append(old, named{x, all[i].service()})
			}
		}
		slices.SortStableFunc(old, func(a, b named) int { return a.at.Compare(b.at) })
		for _, l := range old[max(0, len(old)-tail):] {
			if say(l.name, l.stampedLine) != nil {
				return
			}
		}
		if !o.Follow {
			pw.Close()
			return
		}
		var mu sync.Mutex // one line at a time
		var wg sync.WaitGroup
		following := map[string]bool{}
		follow := func(x composePart, since time.Time) {
			following[x.ID] = true
			wg.Go(func() {
				q := url.Values{}
				if !since.IsZero() {
					q.Set("since", unixTime(since))
				}
				r, err := c.d.openLogs(ctx, e, x.container, true, true, q)
				if err != nil {
					return
				}
				defer r.Close()
				readStamped(r, func(l stampedLine) bool {
					if !l.at.After(since) { // we have this one
						return true
					}
					mu.Lock()
					defer mu.Unlock()
					return say(x.service(), l) == nil
				})
			})
		}
		for i, x := range all {
			follow(x, ends[i])
		}
		look := time.NewTicker(c.logLook)
		defer look.Stop()
		for ctx.Err() == nil { // an update may replace a container by a new one
			select {
			case <-ctx.Done():
			case <-look.C:
				now, err := c.parts(ctx, e, panel, appID)
				if err != nil {
					continue
				}
				if now = mine(now); len(now) == 0 {
					cancel()
				}
				for _, x := range now {
					if !following[x.ID] {
						follow(x, time.Time{})
					}
				}
			}
		}
		wg.Wait()
		pw.Close()
	}()
	return out, nil
}

type joinedLogs struct {
	*io.PipeReader
	cancel context.CancelFunc
}

func (l *joinedLogs) Close() error { l.cancel(); return l.PipeReader.Close() }
