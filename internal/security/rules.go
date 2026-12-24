package security

import (
	"context"
	"strings"

	"github.com/boracomet/gocker/internal/lazyre"
)

// chain is one list of firewall rules. Only rules without a condition decide about a packet nobody thought of,
// so only those are kept: "drop", "accept", "return", "jump x" or "goto x".
type chain struct {
	input  bool   // packets for this machine start here
	policy string // what happens at the end; "" goes back to the chain that jumped here
	always []string
}

type chains map[string]*chain

func (all chains) get(name string) *chain {
	if all[name] == nil {
		all[name] = &chain{}
	}
	return all[name]
}

// verdict is what happens to a packet that no rule with a condition matches.
func (all chains) verdict(name string, depth int) string {
	c := all[name]
	if c == nil || depth > 16 { // the kernel allows no deeper jumps
		return ""
	}
	for _, rule := range c.always {
		verb, to, _ := strings.Cut(rule, " ")
		switch verb {
		case "drop", "accept":
			return verb
		case "return":
			return c.policy
		}
		if v := all.verdict(to, depth+1); v != "" {
			return v
		}
		if verb == "goto" {
			break
		}
	}
	return c.policy
}

// closed reports whether a chain for incoming packets throws away what nobody allowed.
// One such chain is enough: a packet must pass all of them.
func (all chains) closed() bool {
	for name, c := range all {
		if c.input && all.verdict(name, 0) == "drop" {
			return true
		}
	}
	return false
}

var (
	nftHook   = lazyre.New(`^type filter hook input .*?;(?: policy (\w+);)?`)
	nftAlways = lazyre.New(`^(?:(?:counter(?: packets \d+ bytes \d+| name \S+)?|log(?: (?:prefix "[^"]*"|level \S+|group \d+|snaplen \d+|queue-threshold \d+|flags (?:tcp |ip )?\S+))*) )*(drop|reject|accept|return|jump \S+|goto \S+)(?: |$)`)
	iptAlways = lazyre.New(`^-A (\S+) (?:-m comment --comment (?:"[^"]*"|\S+) )?-([jg]) (\S+)`)
)

// readNFT reads the output of "nft list ruleset".
func readNFT(out string) chains {
	all := chains{}
	table := ""
	var c *chain
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "table "); ok {
			table, c = rest, nil
			continue
		}
		if rest, ok := strings.CutPrefix(line, "chain "); ok {
			c = all.get(table + strings.TrimSuffix(rest, " {"))
			continue
		}
		if line == "}" {
			c = nil
		}
		if c == nil {
			continue
		}
		if m := nftHook.FindStringSubmatch(line); m != nil {
			c.input, c.policy = true, "accept"
			if m[1] != "" {
				c.policy = m[1]
			}
		} else if m := nftAlways.FindStringSubmatch(line); m != nil {
			verb, to, jump := strings.Cut(m[1], " ")
			switch {
			case jump:
				c.always = append(c.always, verb+" "+table+to) // names count only inside their table
			case verb == "reject":
				c.always = append(c.always, "drop")
			default:
				c.always = append(c.always, verb)
			}
		}
	}
	return all
}

// readIPTables reads the output of "iptables -S".
func readIPTables(out string) chains {
	all := chains{}
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if policy, ok := strings.CutPrefix(line, "-P INPUT "); ok {
			c := all.get("INPUT")
			c.input, c.policy = true, strings.ToLower(policy)
			continue
		}
		m := iptAlways.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		c := all.get(m[1])
		switch m[3] {
		case "DROP", "REJECT":
			c.always = append(c.always, "drop")
		case "ACCEPT", "RETURN":
			c.always = append(c.always, strings.ToLower(m[3]))
		default: // another chain, or a target such as LOG that decides nothing
			c.always = append(c.always, map[string]string{"j": "jump ", "g": "goto "}[m[2]]+m[3])
		}
	}
	return all
}

// closedBy names the rules that close this machine, "" when there are none. seen is false when they could not be read.
func closedBy(ctx context.Context, e *env) (name string, seen bool) {
	if out, code, err := e.run(ctx, "nft", "list", "ruleset"); err == nil && code == 0 {
		if readNFT(out).closed() {
			return "nftables", true
		}
		if len(out) >= maxOutput {
			return "", false // the rest was cut off
		}
		seen = true
	}
	if out, code, err := e.run(ctx, "iptables", "-S"); err == nil && code == 0 {
		if readIPTables(out).closed() {
			return "iptables", true
		}
		seen = true
	}
	return "", seen
}
