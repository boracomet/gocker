package compose

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestRealRun shows the real Docker Compose what ReadRun writes. Nothing is started. It runs in CI only:
//
//	GOCKER_DOCKER_TEST=1 go test -run TestRealRun ./internal/compose/
func TestRealRun(t *testing.T) {
	if os.Getenv("GOCKER_DOCKER_TEST") != "1" {
		t.Skip("set GOCKER_DOCKER_TEST=1 to use the docker command of this machine")
	}
	for _, c := range []struct {
		command string
		want    []string // parts of what Compose understood, as JSON
	}{
		{`docker run -d --name vpn --cap-add NET_ADMIN --cap-add=SYS_MODULE --sysctl net.ipv4.ip_forward=1 -e PASSWORD='a$b"c' -p 51820:51820/udp -p 51821:51821 -v /etc/wg:/etc/wg --restart unless-stopped img:1`,
			[]string{`"NET_ADMIN"`, `"SYS_MODULE"`, `"net.ipv4.ip_forward":"1"`, `"PASSWORD":"a$$b\"c"`, `"protocol":"udp"`, `"source":"/etc/wg"`}},
		{`docker run -u 1000:1000 -w "/my app" --entrypoint "/bin/my sh" -p 80:80 -v data:/data:ro img:1 -c 'echo "$HOME" && sleep 5'`,
			[]string{`"user":"1000:1000"`, `"working_dir":"/my app"`, `"entrypoint":["/bin/my sh"]`, `echo \"$$HOME\" \u0026\u0026 sleep 5`, `"read_only":true`}},
		{`docker run --privileged --network host --shm-size 1g --ulimit nofile=1024:2048 --ulimit nproc=65 --device /dev/dri --tmpfs /tmp --hostname box --add-host a:10.0.0.1 --dns 1.1.1.1 --read-only --pids-limit 100 --memory-reservation 100m -m 512m --cpus 1.5 img:1`,
			[]string{`"privileged":true`, `"network_mode":"host"`, `"shm_size":"1073741824"`, `"soft":1024`, `"hard":2048`, `"nproc":`, `"pids_limit":100`, `"mem_reservation":"104857600"`, `/dev/dri`, `"/tmp"`, `10.0.0.1`, `"1.1.1.1"`, `"read_only":true`}},
	} {
		r, err := ReadRun(c.command)
		if err != nil {
			t.Errorf("%s: %v", c.command, err)
			continue
		}
		if r.Compose == "" {
			t.Errorf("%s: no compose file", c.command)
			continue
		}
		cmd := exec.Command("docker", "compose", "-p", "gocker-test", "-f", "-", "config", "--format", "json")
		cmd.Dir, cmd.Env, cmd.Stdin = t.TempDir(), os.Environ(), strings.NewReader(r.Compose)
		for _, v := range r.Env {
			cmd.Env = append(cmd.Env, v.Key+"="+v.Value)
		}
		var problem strings.Builder
		cmd.Stderr = &problem
		out, err := cmd.Output()
		if err != nil {
			t.Errorf("%s: %v\n%s\n%s", c.command, err, problem.String(), r.Compose)
			continue
		}
		var all any
		if err := json.Unmarshal(out, &all); err != nil {
			t.Fatal(err)
		}
		flat, _ := json.Marshal(all)
		for _, part := range c.want {
			if !strings.Contains(string(flat), part) {
				t.Errorf("%s: no %s in\n%s\nfrom\n%s", c.command, part, flat, r.Compose)
			}
		}
	}
}
