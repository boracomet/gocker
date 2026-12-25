package main

import (
	"context"
	"errors"
	"slices"

	"github.com/boracomet/gocker/internal/core"
)

// keeper looks after the DNS of domains: Cloudflare, or the accounts at other companies.
type keeper interface {
	Zones() []string
	Covers(host string) bool
	Lead(ctx context.Context, host string, ips []string, replace bool) error
	Through(ctx context.Context, host string, replace bool) error
	Forget(ctx context.Context, host string) error
	Tunnel(host string) (open bool, problem core.Text)
	Prove(ctx context.Context, host, text string) (undo func(), err error)
	Wake()
}

// domains puts Cloudflare and all others together for internal/deploy and internal/proxy. A name goes to whoever has the
// longest domain it belongs to, and to Cloudflare when both have the same.
type domains struct {
	cloudflare interface {
		keeper
		Everyone() bool
	}
	others interface {
		keeper
		Everyone() []string
	}
}

func (d domains) of(host string) keeper {
	if zone := core.DomainOf(host, d.cloudflare.Zones()); zone != "" && len(zone) >= len(core.DomainOf(host, d.others.Zones())) {
		return d.cloudflare
	}
	return d.others
}

func (d domains) Zones() []string {
	all := slices.Concat(d.cloudflare.Zones(), d.others.Zones())
	slices.Sort(all)
	return slices.Compact(all)
}

func (d domains) Everyone() []string {
	first := d.cloudflare.Zones()
	all := slices.DeleteFunc(slices.Clone(d.others.Everyone()), func(z string) bool { return slices.Contains(first, z) })
	if d.cloudflare.Everyone() {
		all = append(all, first...)
	}
	slices.Sort(all)
	return all
}

// Tunnels lists the domains of Cloudflare: nobody else offers one.
func (d domains) Tunnels() []string { return d.cloudflare.Zones() }

func (d domains) Covers(host string) bool { return d.of(host).Covers(host) }

func (d domains) Lead(ctx context.Context, host string, ips []string, replace bool) error {
	return d.of(host).Lead(ctx, host, ips, replace)
}

func (d domains) Through(ctx context.Context, host string, replace bool) error {
	return d.of(host).Through(ctx, host, replace)
}

func (d domains) Tunnel(host string) (bool, core.Text) { return d.of(host).Tunnel(host) }

func (d domains) Prove(ctx context.Context, host, text string) (func(), error) {
	return d.of(host).Prove(ctx, host, text)
}

// Forget asks both: a domain may have moved from one to the other since the record was made.
func (d domains) Forget(ctx context.Context, host string) error {
	return errors.Join(d.cloudflare.Forget(ctx, host), d.others.Forget(ctx, host))
}

func (d domains) Wake() {
	d.cloudflare.Wake()
	d.others.Wake()
}
