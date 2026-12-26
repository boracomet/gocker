package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// A bridge is a small container in the network of the apps. It answers to the short name of an app that runs on another
// machine, and nginx (https://nginx.org) in it passes every connection on to a door that the panel holds open there: a
// socket in a folder, or a port of the computer where a folder cannot carry a socket.

const (
	bridgeImage = "docker.io/library/nginx:stable-alpine-slim"
	bridgeStart = `printf '%s' "$CONF" >/tmp/bridge.conf && exec nginx -c /tmp/bridge.conf`
	// bridgeReady waits until something listens on the port $1, given as the kernel writes it.
	bridgeReady = `i=0; while [ $i -lt 100 ]; do grep -q ":$1 00000000:0000 0A" /proc/net/tcp && exit 0; i=$((i+1)); sleep 0.1; done; exit 1`

	labelBridge = "dev.gocker.bridge" // the short name it answers to
	labelMade   = "dev.gocker.made"   // from what it was made
)

var errBridge = core.Unavailable("bridge_failed", core.T(
	"The way to an app on another machine could not be made.", "Başka makinedeki bir uygulamaya giden yol kurulamadı."))

// Bridge leads to an app on another machine.
type Bridge struct {
	Name   string // the short name of that app
	Room   string // in which it is known, "" = the network all apps share
	Port   int
	Folder string // on the engine's computer, holds the socket
	Door   string // the name of the socket in Folder, or without one a port of the engine's computer
}

func (b Bridge) config(podman bool) string {
	to := "unix:/bridge/" + b.Door
	if b.Folder == "" {
		host := "host.docker.internal"
		if podman {
			host = "host.containers.internal"
		}
		to = host + ":" + b.Door
	}
	// The workers stay root: the socket belongs to whoever the panel signs in as.
	return "user root;\nworker_processes 1;\ndaemon off;\npid /tmp/bridge.pid;\nerror_log stderr crit;\nevents { worker_connections 2048; }\n" +
		"stream {\n  server {\n    listen " + strconv.Itoa(b.Port) + " so_keepalive=on;\n    proxy_pass " + to + ";\n" +
		"    proxy_connect_timeout 15s;\n    proxy_timeout 7d;\n  }\n}\n"
}

func bridgeName(panel, name string) string { return "gocker-bridge-" + panel + "-" + name }

// SocketsReach tells whether a container can use a socket in a folder of this computer. In Docker Desktop and the like
// the containers run in a small computer of their own.
func (d *Docker) SocketsReach(ctx context.Context) (bool, error) {
	e, _, err := d.connect(ctx)
	if err != nil {
		return false, err
	}
	return goruntime.GOOS == "linux" && !e.desktop, nil
}

// Lead makes sure that a bridge stands, and waits until it can be used.
func (d *Docker) Lead(ctx context.Context, b Bridge) error {
	if !slugPattern.MatchString(b.Name) || b.Port < 1 || b.Port > 65535 || b.Door == "" {
		return errBridge.With(fmt.Errorf("not a bridge: %+v", b))
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	name, conf := bridgeName(panel, b.Name), b.config(e.podman)
	from := bridgeImage + "\n" + bridgeStart + "\n" + b.Folder + "\n" + conf
	if b.Room != "" {
		from += "\n" + b.Room
	}
	sum := sha256.Sum256([]byte(from))
	made := hex.EncodeToString(sum[:8])
	c, err := e.inspect(ctx, name)
	switch {
	case hasStatus(err, http.StatusNotFound):
	case err != nil:
		return d.engineError(err)
	case !c.Config.Labels.ours(panel) || c.Config.Labels[labelBridge] == "":
		return errBridge.With(errors.New("a container of that name does not belong to this panel"))
	case c.Config.Labels[labelMade] == made && c.State.Running && !c.State.Restarting:
		return nil
	default:
		if err := e.remove(ctx, c.ID); err != nil {
			return d.engineError(err)
		}
	}
	if err := d.ensureNetwork(ctx, e, panel, networkIn(panel, b.Room)); err != nil {
		return d.engineError(err)
	}
	id, err := d.buildBridge(ctx, e, panel, name, made, conf, b)
	if err != nil {
		return errBridge.With(err)
	}
	code, err := d.Exec(ctx, id, core.ExecSpec{Cmd: []string{"sh", "-c", bridgeReady, "sh", fmt.Sprintf("%04X", b.Port)}, Stdout: io.Discard, Stderr: io.Discard})
	if err == nil && code != 0 {
		err = errors.New("nothing listens in the bridge")
	}
	if err != nil {
		_ = e.remove(context.WithoutCancel(ctx), id)
		return errBridge.With(err)
	}
	return nil
}

func (d *Docker) buildBridge(ctx context.Context, e *engine, panel, name, made, conf string, b Bridge) (string, error) {
	network := networkIn(panel, b.Room)
	r := createRequest{
		Image: bridgeImage, Entrypoint: []string{"sh", "-c"}, Cmd: []string{bridgeStart}, Env: []string{"CONF=" + conf},
		Labels: panelLabels(panel, labels{labelBridge: b.Name, labelMade: made}),
		HostConfig: hostConfig{
			NetworkMode: network, PidsLimit: 32, Memory: 128 << 20, MemorySwap: 128 << 20,
			CapDrop: []string{"ALL"}, CapAdd: []string{"NET_BIND_SERVICE", "DAC_OVERRIDE", "SETGID", "SETUID"},
			SecurityOpt: []string{"no-new-privileges"}, RestartPolicy: &struct{ Name string }{"unless-stopped"},
			LogConfig: &logConfig{Type: "json-file", Config: map[string]string{"max-size": "1m"}},
		},
		NetworkingConfig: &struct{ EndpointsConfig map[string]endpoint }{map[string]endpoint{network: {Aliases: []string{b.Name}}}},
	}
	if b.Folder != "" {
		r.HostConfig.Mounts = []mount{{Type: "bind", Source: b.Folder, Target: "/bridge", ReadOnly: true}}
		r.HostConfig.SecurityOpt = append(r.HostConfig.SecurityOpt, "label=disable") // SELinux keeps containers from the sockets of a computer
		var info struct{ SecurityOptions []string }
		if err := e.call(ctx, http.MethodGet, "/info", nil, nil, &info); err != nil {
			return "", err
		}
		if slices.ContainsFunc(info.SecurityOptions, func(s string) bool { return strings.HasPrefix(s, "name=userns") }) {
			r.HostConfig.UsernsMode = "host"
		}
	}
	id, err := e.create(ctx, name, r)
	if hasStatus(err, http.StatusNotFound) {
		if err := d.pullImage(ctx, e, bridgeImage, nil); err != nil {
			return "", err
		}
		id, err = e.create(ctx, name, r)
	}
	if err != nil {
		return "", err
	}
	if err := e.call(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil); err != nil {
		_ = e.remove(context.WithoutCancel(ctx), id)
		return "", err
	}
	return id, nil
}

// Bridges lists the short names to which bridges on this engine answer.
func (d *Docker) Bridges(ctx context.Context) ([]string, error) {
	e, panel, err := d.connect(ctx)
	if err != nil {
		return nil, err
	}
	var found []struct{ Labels labels }
	q := url.Values{"all": {"1"}, "filters": {`{"label":["` + labelManaged + `=true","` + labelPanel + `=` + panel + `","` + labelBridge + `"]}`}}
	if err := e.call(ctx, http.MethodGet, "/containers/json", q, nil, &found); err != nil {
		return nil, d.engineError(err)
	}
	var out []string
	for _, f := range found {
		if name := f.Labels[labelBridge]; f.Labels.ours(panel) && name != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out, nil
}

// EndBridge takes a bridge away.
func (d *Docker) EndBridge(ctx context.Context, name string) error {
	if !slugPattern.MatchString(name) {
		return core.ErrNotFound
	}
	e, panel, err := d.connect(ctx)
	if err != nil {
		return err
	}
	c, err := e.inspect(ctx, bridgeName(panel, name))
	switch {
	case hasStatus(err, http.StatusNotFound):
		return nil
	case err != nil:
		return d.engineError(err)
	case !c.Config.Labels.ours(panel) || c.Config.Labels[labelBridge] == "":
		return nil
	}
	return d.engineError(e.remove(ctx, c.ID))
}
