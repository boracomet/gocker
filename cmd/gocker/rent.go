package main

import (
	"context"
	"strings"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/rent"
)

// noMachines stands in the place of internal/servers until that implements rent.Machines. Accounts can be connected and
// offers looked at, but the very first question of an order is refused, so nothing is bought.
type noMachines struct{}

var errNoMachines = core.Unavailable("no_machines", core.T("This version of Gocker cannot open servers yet.", "Gocker'ın bu sürümü henüz sunucu açamıyor."))

func (noMachines) Free(string) error                 { return errNoMachines }
func (noMachines) Key() (string, error)              { return "", errNoMachines }
func (noMachines) FirstStart(string) (string, error) { return "", errNoMachines }
func (noMachines) Meet(context.Context, string, int, string) (string, error) {
	return "", errNoMachines
}
func (noMachines) Join(context.Context, rent.Joining) error { return errNoMachines }
func (noMachines) Prepare(context.Context, string) error    { return errNoMachines }
func (noMachines) Has(string) bool                          { return false }
func (noMachines) Leave(context.Context, string) error      { return errNoMachines }

// rentBase reads where the APIs of companies answer in a trial: "hetzner=http://127.0.0.1:9000,vultr=http://127.0.0.1:9001".
func rentBase(list string) func(company string) string {
	at := map[string]string{}
	for one := range strings.SplitSeq(list, ",") {
		if company, address, ok := strings.Cut(strings.TrimSpace(one), "="); ok {
			at[company] = strings.TrimRight(address, "/")
		}
	}
	return func(company string) string { return at[company] }
}
