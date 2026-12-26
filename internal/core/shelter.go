package core

import (
	"context"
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
	Count  bool // the visits are counted, and with them what one visitor may do in a minute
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

// Counter keeps the visits that servers with visitors of their own counted themselves.
type Counter interface {
	// Bounds are the upper ends, in milliseconds, of the classes answer times are counted in. One more takes the rest.
	Bounds() []int64
	// Taken is the end of the last sum of a server that is kept for good, 0 before the first one.
	Taken(ctx context.Context, server string) int64
	// Count takes a sum. One that was there already is left out.
	Count(Tally)
}

// Tally is what visitors asked of a server from one moment to another, by the clock of that server in unix seconds. It
// also comes when nobody did, so that a time without visitors differs from one nobody measured.
type Tally struct {
	Server   string
	From, To int64
	Apps     []string // whose visitors go there
	Rows     []TallyRow
}

// TallyRow is one page of an app within one minute.
type TallyRow struct {
	App, Path                        string // Path is "" when too many were asked for
	At                               int64
	Requests, Refused, Failed, Bytes int64
	Took                             int64   // milliseconds of all answers together
	Times                            []int64 // answers by class, see Counter.Bounds
}
