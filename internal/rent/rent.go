// Package rent opens servers at companies that rent them out, through the account a person has there, and deletes them
// again. A server costs money from the moment it exists. So only a person who saw the price opens one, every order is
// written down before the company hears of it, and it stays in the list until the company says that the server is gone.
package rent

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// kind is a company as it stands in its own file. Every company has one file, one kind and one type that implements
// company, or book, or one of each; everything else in this package knows nothing about any of them.
type kind struct {
	ID     string                                                    // "hetzner"
	Name   string                                                    // as the company writes itself
	Fields []Field                                                   // what its key consists of
	Make   string                                                    // the page there on which people make the key
	Steps  []core.Text                                               // how to make one that may do this and as little else as possible
	Note   core.Text                                                 // what people should know before, none = nothing
	Net    bool                                                      // the prices come without tax
	Base   string                                                    // address of the API, without a slash at the end
	open   func(k key, base string, c *http.Client) (company, error) // nil when it rents out no servers
	names  func(k key, base string, c *http.Client) (book, error)    // nil when it keeps no DNS
	NBase  string                                                    // address of the API for names, "" = Base

	// A company that does both gives out keys for servers, for names or for both. Then Steps and Note are about servers,
	// and these about names. A step that both need stands in both lists.
	NSteps []core.Text // nil = Steps
	NNote  core.Text
	Rights [2]string // for servers and for names, where the address of the page Make can carry them
}

// uses of a key.
const (
	forServers = "servers"
	forNames   = "names"
)

// step is one of the steps to a key. Only tells for which use it is, "" = for every key.
type step struct {
	Text core.Text `json:"text"`
	Only string    `json:"only"`
}

// steps puts the way to a key for servers and the one for names into one list, in which nothing stands twice. Between two
// steps for every key those for servers come first.
func (k *kind) steps() []step {
	names := k.NSteps
	if names == nil {
		names = k.Steps
	}
	out, own, rest := []step{}, []step{}, k.Steps
	flush := func(servers []core.Text) {
		for _, t := range servers {
			out = append(out, step{t, forServers})
		}
		out, own = append(out, own...), nil
	}
	for _, n := range names {
		i := slices.IndexFunc(rest, func(t core.Text) bool { return t.EN == n.EN })
		if i < 0 {
			own = append(own, step{n, forNames})
			continue
		}
		flush(rest[:i])
		out, rest = append(out, step{Text: n}), rest[i+1:]
	}
	flush(rest)
	return out
}

// Field is one part of a key, such as the token.
type Field struct {
	ID      string    `json:"id"`
	Label   core.Text `json:"label"`
	Help    core.Text `json:"help"`
	Secret  bool      `json:"secret"`  // shown as dots while somebody types
	Long    bool      `json:"long"`    // several lines, such as a file
	Example string    `json:"example"` // of what is no secret
	Only    string    `json:"only"`    // forServers: a key for names does without it. "" = every key needs it
}

// key holds what people typed, by the ID of the field.
type key map[string]string

// company speaks with one company in the name of one account. It keeps nothing: whatever has to survive a restart is in
// the order.
type company interface {
	// check tells whether the key works and may open servers. It does nothing that costs money.
	check(ctx context.Context) error
	// offers lists what can be opened right now, with the prices for this account.
	offers(ctx context.Context) (Offers, error)
	// create orders a server and does not wait until it runs. Visitors reach it from everywhere at the ports 22, 80 and
	// 443; where a company closes them, create opens these three and no others. When it returns an error, the server may
	// exist all the same, because an answer can get lost: the caller then asks find. What create needed besides the
	// server, such as an address, carries the mark too, so that remove finds it.
	create(ctx context.Context, w wish) (machine, error)
	// find returns the servers that carry the mark create left on them.
	find(ctx context.Context, mark string) ([]machine, error)
	// look asks about one server, and returns errGone when there is none any more.
	look(ctx context.Context, id string) (machine, error)
	// remove deletes a server and what its order made for it, such as its system disk, its address or its security group,
	// and nothing else. What a person made or attached at the company by hand is never deleted: snapshots, images, more
	// disks, reserved addresses. It may hold the only copy of their data. It stays there and goes on costing money, which
	// the page says before it asks. When the company would delete such a thing together with the server, remove detaches
	// it where that is safe; otherwise it deletes nothing and returns an error that says what is in the way and what to
	// do. Only backups that the company makes by itself and keeps for no server that is gone may go with it.
	// It waits until the company says that the server is gone. When it returns nil, nothing that the order made costs
	// anything any more; that is also the answer for a server that was gone already.
	remove(ctx context.Context, id string) error
}

// errGone says that the company knows no such server.
var errGone = errors.New("rent: there is no such server")

// wish is what somebody ordered.
type wish struct {
	Mark   string // belongs to this order alone: a-z, 0-9 and "-", at most 40 characters. create leaves it on the server
	Name   string // a host name no other order has: a-z, 0-9 and "-", at most 50 characters
	Place  string // these three are IDs from offers
	Size   string
	System string
	Key    string // the line for authorized_keys. It is there from the first start, so that no password is made or mailed
	Script string // a shell script that has to run once, as root, at the first start. It begins with #!
}

// machine is a server at a company.
type machine struct {
	ID      string // as look and remove want it; it may hold more than the company's own ID, such as the region
	Address string // public IPv4 address, "" as long as there is none
	Port    int    // of SSH, 0 = 22
	Running bool   // it was started; its system may still need a minute
}

// Offers is what a company has at the moment.
type Offers struct {
	Currency string   `json:"currency"` // "EUR"
	Places   []Place  `json:"places"`
	Sizes    []Size   `json:"sizes"`
	Systems  []System `json:"systems"`
}

// Place is where servers of a company stand.
type Place struct {
	ID      string `json:"id"`
	Name    string `json:"name"`    // "Falkenstein"
	Country string `json:"country"` // two capital letters, "" = unknown
}

// Size is a kind of server.
type Size struct {
	ID     string           `json:"id"`
	Name   string           `json:"name"`
	Cores  int              `json:"cores"`
	Memory int64            `json:"memory"` // bytes
	Disk   int64            `json:"disk"`   // bytes
	Arch   string           `json:"arch"`   // amd64 or arm64, as Go calls them
	Own    bool             `json:"own"`    // its cores are not shared with others
	Prices map[string]Price `json:"prices"` // by place. Where it cannot be had right now there is none
}

// Price is what a server costs, as decimal numbers with a point.
type Price struct {
	Month string `json:"month"` // for a whole month, with everything the server needs, such as its address
	Hour  string `json:"hour"`  // "" = the company does not say
}

// System is what a server starts with.
type System struct {
	ID   string `json:"id"`   // see systemID
	Name string `json:"name"` // "Ubuntu 24.04"
}

const gb = 1 << 30

// systemID is how every company's system is called here: "ubuntu-24.04" or "debian-13". It is "" for what we do not
// offer: only systems that get repairs for years, on which Docker's own installer works.
func systemID(name, version string) string {
	name = strings.ToLower(name)
	main, rest, _ := strings.Cut(version, ".")
	n, err := strconv.Atoi(main)
	switch {
	case err != nil:
	case name == "ubuntu" && n >= 22 && n%2 == 0 && (rest == "04" || strings.HasPrefix(rest, "04.")):
		return "ubuntu-" + main + ".04"
	case name == "debian" && n >= 12:
		return "debian-" + main
	}
	return ""
}

func systemName(id string) string {
	name, version, _ := strings.Cut(id, "-")
	if name == "ubuntu" {
		return "Ubuntu " + version
	}
	return "Debian " + version
}

// tidy takes out what no app could run on, and puts the rest in the order in which people see it: the cheapest size
// first, the newest Ubuntu first.
func (o *Offers) tidy() {
	o.Sizes = slices.DeleteFunc(o.Sizes, func(s Size) bool { return len(s.Prices) == 0 || s.Memory < 900<<20 || s.Disk < 9*gb })
	slices.SortStableFunc(o.Sizes, func(a, b Size) int { return compare(a.cheapest(), b.cheapest()) })
	used := map[string]bool{}
	for _, s := range o.Sizes {
		for p := range s.Prices {
			used[p] = true
		}
	}
	o.Places = slices.DeleteFunc(o.Places, func(p Place) bool { return !used[p.ID] })
	slices.SortStableFunc(o.Places, func(a, b Place) int { return strings.Compare(a.Country+a.Name, b.Country+b.Name) })
	slices.SortStableFunc(o.Systems, func(a, b System) int {
		if x, y := strings.HasPrefix(a.ID, "ubuntu"), strings.HasPrefix(b.ID, "ubuntu"); x != y {
			if x {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	o.Systems = slices.CompactFunc(o.Systems, func(a, b System) bool { return a.ID == b.ID })
}

func (s Size) cheapest() (out float64) {
	out = -1
	for _, p := range s.Prices {
		if n, err := strconv.ParseFloat(p.Month, 64); err == nil && (out < 0 || n < out) {
			out = n
		}
	}
	return out
}

func compare(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Machines is what this package needs of internal/servers, which holds the list of servers and reaches them.
type Machines interface {
	// Key is the line that lets the panel in.
	Key() (string, error)
	// FirstStart is the script for the first start of a server nobody has seen yet. It lets the panel in as root and
	// makes the server able to prove with the secret that it is the one we ordered.
	FirstStart(secret string) (script string, err error)
	// Meet waits until that server answers and has proven itself, and returns the key by which it is known from then
	// on. It tries until ctx ends, except when somebody else answers in its place.
	Meet(ctx context.Context, host string, port int, secret string) (hostKey string, err error)
	// Free says why a name cannot be given to a server, nil when it can.
	Free(name string) error
	// Join puts the server into the list, under an ID that was chosen before. Doing it twice changes nothing.
	Join(ctx context.Context, j Joining) error
	// Prepare installs Docker there and returns when it runs.
	Prepare(ctx context.Context, id string) error
	// Has tells whether the list holds a server.
	Has(id string) bool
	// Known finds a server that is not in the list under its own ID, by its host key or else its address: added again by
	// hand, or "" when the panel itself runs there by now.
	Known(hostKey, address string) (id string, yes bool)
	// Leave takes it out of the list. It refuses as long as an app runs there.
	Leave(ctx context.Context, id string) error
}

// Joining is a new server for the list.
type Joining struct {
	ID, Name, Host string
	Port           int
	HostKey        string
	Direct         bool // visitors come to the server itself
}
