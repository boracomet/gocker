package core

import "net/netip"

// Notice is what visitors read while an app is closed for work, in the owner's own words. The same words take the
// place of the ready-made ones when the app is stopped or does not answer.
type Notice struct {
	On    bool // show it instead of the app
	Title string
	Text  string
	From  []netip.Prefix // while it is on, visitors from these addresses still reach the app
}

// Own tells whether the owner wrote anything.
func (n *Notice) Own() bool { return n != nil && (n.Title != "" || n.Text != "") }

// Empty tells whether there is nothing to remember.
func (n Notice) Empty() bool { return !n.On && !n.Own() && len(n.From) == 0 }
