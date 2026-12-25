package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strconv"

	"github.com/boracomet/gocker/internal/config"
	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/proxy"
	"github.com/boracomet/gocker/internal/security"
	"github.com/boracomet/gocker/internal/shield"
)

// machine tells the firewall about this computer. tunnel is the port of the private network, or 0.
func machine(cfg config.Config, tunnel func() int) shield.Machine {
	m := shield.Machine{GOOS: runtime.GOOS, Run: shield.Run, Programs: security.Programs, SSH: security.SSHPorts, Web: []int{}, Tunnel: tunnel}
	add := func(list *[]int, port string) {
		if n, err := strconv.Atoi(port); err == nil && n > 0 && !slices.Contains(*list, n) {
			*list = append(*list, n)
		}
	}
	for _, a := range []string{cfg.HTTPAddr, cfg.HTTPSAddr} {
		if port, open := openPort(a); open {
			add(&m.Web, port)
		}
	}
	if len(m.Web) > 0 {
		add(&m.Web, cfg.HTTPSPort)
	}
	if port, open := openPort(cfg.PanelAddr); open {
		add(&m.Panel, port)
	}
	return m
}

// openPort returns the port of an address, and whether other machines could reach it.
func openPort(addr string) (string, bool) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", false
	}
	ip, err := netip.ParseAddr(host)
	return port, host != "localhost" && (err != nil || !ip.IsLoopback())
}

// firewallOff helps somebody back in whose rules shut him out.
func firewallOff(ctx context.Context, cfg config.Config) error {
	cfg, err := installed(cfg)
	if err != nil {
		return err
	}
	st, err := openStore(cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := shield.Off(ctx, st, machine(cfg, nil)); err != nil {
		return fmt.Errorf("%s: %w", say("the setting is off, but the rules are still there", "ayar kapatıldı ama kurallar hâlâ duruyor"), err)
	}
	fmt.Println(say("The firewall is off. Every port is open again.", "Güvenlik duvarı kapatıldı. Bütün portlar yeniden açık."))
	return nil
}

var errFirewall = errors.New("usage: gocker firewall off")

// gates opens ports for apps, in Gocker and in the firewall of the machine.
type gates struct {
	*proxy.Proxy
	shield *shield.Service
}

func (g gates) Open(all []core.Opening) {
	g.Proxy.Open(all)
	g.shield.Opened(all)
}

// ownPorts are those that Gocker needs itself.
func ownPorts(cfg config.Config) []int {
	var out []int
	for _, addr := range []string{cfg.PanelAddr, cfg.HTTPAddr, cfg.HTTPSAddr} {
		if _, port, err := net.SplitHostPort(addr); err == nil {
			if n, err := net.LookupPort("tcp", port); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}
