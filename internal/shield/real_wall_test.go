package shield

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestRealWall puts the rules in force in the kernel of this machine and knocks from a second one, with Docker and ufw
// beside them. The second one is a network of its own on this machine, with addresses as on the internet. Only for a
// machine that is thrown away afterwards, as root: GOCKER_WALL_TEST=1.
func TestRealWall(t *testing.T) {
	if os.Getenv("GOCKER_WALL_TEST") == "" {
		t.Skip("set GOCKER_WALL_TEST=1, as root, on a Linux machine nobody needs")
	}
	const (
		home, home6         = "203.0.113.1", "2001:db8:7::1"
		stranger, stranger6 = "203.0.113.2", "2001:db8:7::2"
		cdn                 = "173.245.48.10" // of Cloudflare
		cloud               = "169.254.42.42" // where a cloud company would hand out keys

		ssh, web, data, docker = 2222, 18080, 9000, 18081
	)
	ctx := context.Background()
	sh := func(line string) string {
		t.Helper()
		out, err := exec.Command("sh", "-c", line).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", line, err, out)
		}
		return string(out)
	}
	works := func(line string) bool { return exec.Command("sh", "-c", line).Run() == nil }
	t.Cleanup(func() {
		for _, line := range []string{"nft delete table inet " + table, "ufw --force disable", "docker rm -f wall-web", "ip netns pids outside | xargs -r kill", "ip link delete far0", "ip netns delete outside"} {
			works(line)
		}
	})

	sh(`set -e
ip netns add outside
ip link add far0 type veth peer name near0 netns outside
sysctl -qw net.ipv6.conf.far0.disable_ipv6=0
ip addr add ` + home + `/24 dev far0
ip -6 addr add ` + home6 + `/64 dev far0 nodad
ip link set far0 up
ip -n outside addr add ` + stranger + `/24 dev near0
ip -n outside addr add ` + cdn + `/32 dev near0
ip -n outside -6 addr add ` + stranger6 + `/64 dev near0 nodad
ip -n outside link set lo up
ip -n outside link set near0 up
ip route add ` + cdn + `/32 dev far0
ip -n outside addr add ` + cloud + `/32 dev near0
ip route add ` + cloud + `/32 dev far0`)
	for _, port := range []int{ssh, web, data} {
		l, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: http.NotFoundHandler()}
		go srv.Serve(l)
		t.Cleanup(func() { srv.Close() })
	}
	sh(fmt.Sprintf("docker run -d --name wall-web --restart always -p %d:80 nginx:alpine", docker))
	for _, address := range []string{stranger, cloud} {
		far := exec.Command("ip", "netns", "exec", "outside", "python3", "-m", "http.server", "8000", "--bind", address)
		if err := far.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = far.Process.Kill(); _ = far.Wait() })
	}

	reaches := func(from string, port int) bool {
		to := home
		if strings.Contains(from, ":") {
			to = "[" + home6 + "]"
		}
		return works(fmt.Sprintf("ip netns exec outside curl -gs -o /dev/null --connect-timeout 2 --max-time 4 --interface %s http://%s:%d/", from, to, port))
	}
	soon := func(ok func() bool) bool {
		for range 20 {
			if ok() {
				return true
			}
			time.Sleep(300 * time.Millisecond)
		}
		return false
	}
	type ports = []int
	check := func(when, from string, open, closed ports) {
		t.Helper()
		for _, p := range open {
			if !soon(func() bool { return reaches(from, p) }) {
				t.Errorf("%s: %s does not reach port %d", when, from, p)
			}
		}
		for _, p := range closed {
			if reaches(from, p) {
				t.Errorf("%s: %s reaches port %d", when, from, p)
			}
		}
	}

	s, _, _ := service(t)
	s.o.Machine = Machine{GOOS: "linux", Run: Run, Web: []int{web}, SSH: func(context.Context) ([]int, bool) { return []int{ssh}, true }}
	put := func(w Wall) {
		t.Helper()
		if _, err := s.SetWall(ctx, w); err != nil {
			t.Fatal(err)
		}
		if err := s.KeepWall(ctx); err != nil {
			t.Fatal(err)
		}
	}
	list := s.presets(ctx)
	server, front, open := list[0].Wall, list[1].Wall, list[2].Wall

	check("without rules", stranger, ports{ssh, web, data, docker}, nil)
	check("without rules", stranger6, ports{ssh, web, data}, nil)

	const keys = " http://" + cloud + ":8000/"
	if !soon(func() bool { return works("docker exec wall-web wget -q -T 5 -O /dev/null" + keys) }) {
		t.Error("without rules: a container does not reach the keys, so the rest proves nothing")
	}
	put(server)
	if works("docker exec wall-web wget -q -T 3 -O /dev/null" + keys) {
		t.Error("web server: a container still reaches the keys of the machine")
	}
	if !soon(func() bool { return works("curl -s -o /dev/null --max-time 5" + keys) }) {
		t.Error("web server: the machine itself does not reach its keys any more")
	}
	check("web server", stranger, ports{ssh, web}, ports{data, docker}) // Docker opens its ports past ufw, not past this
	check("web server", stranger6, ports{ssh, web}, ports{data})
	for what, line := range map[string]string{
		"ping":                            "ip netns exec outside ping -c 1 -W 2 " + home,
		"the machine to the outside":      "curl -s -o /dev/null --max-time 5 http://" + stranger + ":8000/",
		"the machine to a container":      fmt.Sprintf("curl -s -o /dev/null --max-time 5 http://127.0.0.1:%d/", docker),
		"a container to the outside":      "docker exec wall-web wget -q -T 5 -O /dev/null http://" + stranger + ":8000/",
		"a container to its own machine":  fmt.Sprintf("docker exec wall-web nc -z -w 5 %s %d", home, data),
		"names of the internet, resolved": "getent hosts github.com",
	} {
		if !soon(func() bool { return works(line) }) {
			t.Errorf("web server: %s does not work any more", what)
		}
	}

	put(front)
	check("behind Cloudflare", stranger, ports{ssh}, ports{web, data, docker})
	check("behind Cloudflare", stranger6, ports{ssh}, ports{web, data})
	check("behind Cloudflare", cdn, ports{web}, ports{data, docker})

	put(open)
	check("only attacks", stranger, ports{ssh, web, data, docker}, nil)
	one := ban{Address: stranger, Until: s.now().Add(time.Hour).UnixMilli(), net: netip.MustParsePrefix(stranger + "/32")}
	s.bans[one.net] = &one
	s.shut(ctx, []ban{one})
	check("shut out", stranger, nil, ports{ssh, web, data, docker})
	check("shut out", cdn, ports{web, docker}, nil)
	put(server)
	check("shut out, new rules", stranger, nil, ports{ssh, web})
	delete(s.bans, one.net)
	s.applyAgain(ctx)
	check("let in again", stranger, ports{ssh, web}, ports{data})

	until, err := s.SetWall(ctx, Wall{On: true, Rest: restClosed})
	if err != nil {
		t.Fatal(err)
	}
	check("on trial", stranger, nil, ports{ssh, web})
	s.takeBack(until)
	check("taken back", stranger, ports{ssh, web}, ports{data})

	// With ufw a packet has to get through both.
	sh(fmt.Sprintf("ufw --force reset && ufw default deny incoming && ufw allow %d/tcp && ufw allow %d/tcp && ufw allow %d/tcp && ufw --force enable", ssh, web, data))
	check("ufw allows more", stranger, ports{ssh, web}, ports{data, docker})
	put(open)
	check("ufw allows the same", stranger, ports{ssh, web, data, docker}, nil)
	sh(fmt.Sprintf("ufw delete allow %d/tcp && ufw reload", data))
	check("ufw allows less", stranger, ports{ssh, web}, ports{data})
	put(server)

	sh("systemctl restart docker")
	if !s.standing(ctx) {
		t.Error("the rules are gone after a restart of Docker")
	}
	if !soon(func() bool {
		return works(fmt.Sprintf("curl -s -o /dev/null --max-time 5 http://127.0.0.1:%d/", docker))
	}) {
		t.Error("the container is not back")
	}
	check("Docker started again", stranger, ports{ssh, web}, ports{data, docker})

	sh("nft delete table inet " + table)
	check("removed by somebody", stranger, ports{docker}, nil)
	s.keepWall(ctx)
	check("repaired", stranger, ports{ssh, web}, ports{docker})

	// Somebody who tries one password after the other gets no further connections; everybody else does.
	put(server)
	sh(fmt.Sprintf("for i in $(seq 60); do ip netns exec outside curl -s -o /dev/null --connect-timeout 1 --interface %s http://%s:%d/ & done; wait", stranger, home, ssh))
	check("too many knocks", stranger, ports{web}, ports{ssh})
	check("too many knocks", cdn, ports{ssh}, nil)
	s.gather(ctx)
	for _, name := range []string{"wall.flood", "wall.closed", "wall.banned"} {
		if s.counts[name] == 0 {
			t.Errorf("%s was never counted: %v", name, s.counts)
		}
	}

	off := server
	off.On = false
	if _, err := s.SetWall(ctx, off); err != nil || s.standing(ctx) {
		t.Fatalf("off: %v, stands %v", err, s.standing(ctx))
	}
	sh("ufw --force disable")
	check("turned off", stranger, ports{ssh, web, data, docker}, nil)
}
