package tunnel

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// wgTool is the program to ask about the running tunnel, or "" when this process has no right to. It runs with
// full rights, so it is only taken from folders that normal accounts cannot write to: never from PATH, and not
// from Homebrew on a Mac.
func wgTool() string {
	switch {
	case runtime.GOOS == "windows" && os.Getenv("GOCKER_SERVICE") == "1":
		return os.Getenv("ProgramFiles") + `\WireGuard\wg.exe`
	case runtime.GOOS == "linux" && os.Geteuid() == 0:
		return "/usr/bin/wg"
	case runtime.GOOS == "freebsd" && os.Geteuid() == 0:
		return "/usr/local/bin/wg"
	}
	return ""
}

// liveHandshakes asks the tunnel that runs with this public key which devices it knows and when each was last
// connected (unix milliseconds, 0 = never). The two questions never show a private or preshared key.
func liveHandshakes(ctx context.Context, publicKey string) (map[string]int64, bool) {
	tool := wgTool()
	if tool == "" {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	show := func(what string) string {
		out, _ := exec.CommandContext(ctx, tool, "show", "all", what).Output() // without an answer it is simply unknown
		return string(out)
	}
	keys := show("public-key")
	if keys == "" {
		return nil, false
	}
	return parseHandshakes(keys, show("latest-handshakes"), publicKey)
}

// parseHandshakes reads "interface, public key" and "interface, device's key, unix seconds" lines.
func parseHandshakes(keys, handshakes, publicKey string) (map[string]int64, bool) {
	name := ""
	for line := range strings.Lines(keys) {
		if f := strings.Fields(line); len(f) == 2 && f[1] == publicKey {
			name = f[0]
		}
	}
	if name == "" {
		return nil, false
	}
	out := map[string]int64{}
	for line := range strings.Lines(handshakes) {
		if f := strings.Fields(line); len(f) == 3 && f[0] == name {
			seconds, err := strconv.ParseInt(f[2], 10, 64)
			if err != nil {
				return nil, false
			}
			out[f[1]] = seconds * 1000
		}
	}
	return out, true
}
