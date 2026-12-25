package core

import (
	"net/netip"
	"time"
)

// Shelter knows whom the web servers of other machines have to keep away. Gocker's own proxy asks for every request;
// these get everything in advance.
type Shelter interface {
	// Shelter is what counts for these apps from now on. It changes rarely.
	Shelter(apps []string) Shut
	// Out lists who is shut out at the moment, and who is let in from every country.
	Out() Out
	// Watched is told how a request there ended.
	Watched(Watched)
}

// Shut is what stands in the configuration of such a web server.
type Shut struct {
	Always []netip.Prefix // never stopped
	Near   []netip.Prefix // nobody asks these for their country
	Nets   []netip.Prefix // whole networks that are shut out, sorted, none inside another one
	Lands  []Lands
	Watch  bool // somebody wants to know how the visitors behave
}

// Lands closes apps for some countries, or for all others.
type Lands struct {
	Apps []string
	Only bool           // open to nobody but Nets
	Nets []netip.Prefix // sorted, none inside another one
}

// Out is who is kept away, or let in, by his address alone. Homes are single IPv4 addresses and /64 networks.
type Out struct {
	Banned []Ending // the newest first
	Known  []netip.Prefix
}

// Ending is a ban that may have an end.
type Ending struct {
	Home  netip.Prefix
	Until time.Time // zero = until somebody ends it
}

// Watched is a request that another machine answered.
type Watched struct {
	AppID       string // "" when no app has this name
	Addr        netip.Addr
	Method, URI string
	Status      int
	Door, Wrong bool // see proxy.Caller
}

// Sheltered is how far a server that receives its visitors itself keeps attackers away.
type Sheltered struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	On       bool     `json:"on"`       // who is shut out gets no page there
	Problem  Text     `json:"problem"`  // why not
	Watching bool     `json:"watching"` // new attackers are noticed there
	Blind    Text     `json:"blind"`    // why not
	Left     int      `json:"left"`     // bans that did not fit
	Open     []string `json:"open"`     // apps whose countries are too many networks
}
