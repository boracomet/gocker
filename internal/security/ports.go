package security

import (
	"context"
	"slices"
	"strconv"
)

// Program is something that waits for connections on this machine.
type Program struct {
	Name string `json:"name"` // "" when it cannot be seen
	Port int    `json:"port"`
}

// Programs lists what other machines could reach if no firewall stood before it.
func Programs(ctx context.Context) ([]Program, error) {
	list, err := listening(ctx)
	if err != nil {
		return nil, err
	}
	out := []Program{}
	for _, l := range list {
		if p := (Program{l.process, int(l.port)}); !loopback(l.ip) && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	slices.SortFunc(out, func(a, b Program) int { return a.Port - b.Port })
	return out, nil
}

// SSHPorts returns the ports people use to get into this machine. known is false when they are only a guess.
func SSHPorts(ctx context.Context) (ports []int, known bool) {
	names, known := sshPorts(ctx, hostEnv())
	for _, n := range names {
		if p, err := strconv.Atoi(n); err == nil {
			ports = append(ports, p)
		}
	}
	return ports, known
}
