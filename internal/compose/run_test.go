package compose

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestReadRun(t *testing.T) {
	for _, c := range []struct {
		command string
		want    Run // Compose and Notes are looked at below
		notes   int
	}{
		{"docker run nginx", Run{Image: "nginx"}, 0},
		{"$ sudo docker run -d --name web --restart=always -p 8080:80 nginx:1.29", Run{Name: "web", Image: "nginx:1.29", Port: 80}, 0},
		{"docker container run -dp127.0.0.1:8080:3000/tcp -it --rm -m 1g --cpus=1.5 a/b", Run{Image: "a/b", Port: 3000, MemoryMB: 1024, CPUMilli: 1500}, 0},
		{"docker run -d \\\n  -e A=1 --env 'B=two words' -eC=\"x=y\" \\\n  -v n8n_data:/home/node/.n8n -v /var/lib/x n8nio/n8n", Run{Image: "n8nio/n8n",
			Env:     []core.EnvVar{{Key: "A", Value: "1"}, {Key: "B", Value: "two words"}, {Key: "C", Value: "x=y"}},
			Volumes: []core.Volume{{Name: "n8n-data", Path: "/home/node/.n8n"}, {Name: "x", Path: "/var/lib/x"}}}, 0},
		{`docker run -v "$PWD/data":/data -v C:\Users\me\more:/more -v $(pwd)/x y:/data2 img`, Run{}, -1}, // the space ends the volume
		{`docker run -v "$PWD/data":/data -v 'C:\me\more':/more -v ~/data:/x/data --mount type=volume,src=db,dst=/db -e KEY -e "T=$T" img`, Run{Image: "img",
			Env:     []core.EnvVar{{Key: "KEY"}, {Key: "T"}},
			Volumes: []core.Volume{{Name: "data", Path: "/data"}, {Name: "more", Path: "/more"}, {Name: "data-2", Path: "/x/data"}, {Name: "db", Path: "/db"}}}, 5},
	} {
		r, err := ReadRun(c.command)
		if c.notes < 0 {
			if err == nil && r.Image == "img" {
				t.Errorf("%s: %+v", c.command, r)
			}
			continue
		}
		if c.want.Env == nil {
			c.want.Env = []core.EnvVar{}
		}
		if c.want.Volumes == nil {
			c.want.Volumes = []core.Volume{}
		}
		notes := len(r.Notes)
		r.Notes = nil
		if err != nil || notes != c.notes || !reflect.DeepEqual(r, c.want) {
			t.Errorf("%s\ngot  %+v, %d notes, %v\nwant %+v, %d notes", c.command, r, notes, err, c.want, c.notes)
		}
	}
}

func TestReadRunVolumeNameCollisions(t *testing.T) {
	r, err := ReadRun("docker run -v data-2:/explicit -v DATA:/named -v /data -v /srv/data-4:/bind --mount src=data-3,dst=/nested,readonly --volume data:/last img")
	if err != nil {
		t.Fatal(err)
	}
	want := []core.Volume{
		{Name: "data-2", Path: "/explicit"},
		{Name: "data", Path: "/named"},
		{Name: "data-3", Path: "/data"},
		{Name: "data-3-2", Path: "/nested"},
		{Name: "data-4", Path: "/last"},
	}
	if !slices.Equal(r.Volumes, want) {
		t.Errorf("volumes = %+v, want %+v", r.Volumes, want)
	}
	if !strings.Contains(r.Compose, `volumes: ["data-2:/explicit","data:/named","data-3:/data","/srv/data-4:/bind","data-3-2:/nested:ro","data-4:/last"]`) {
		t.Errorf("unexpected compose mounts:\n%s", r.Compose)
	}
}

// What a plain image app cannot do becomes a compose file that means the same.
func TestReadRunAsCompose(t *testing.T) {
	r, err := ReadRun(`docker run -d --cap-add NET_ADMIN --cap-add=SYS_TIME -u 1000:1000 -p 80:80 -p 53:53/udp -e 'PASSWORD=a$b' -e my.key='c$d' -v /srv/x:/x:ro -v keep:/keep:ro img:1 serve --at '$HOME' "a: b"`)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{`image: "img:1"`, `command: ["serve","--at","$$HOME","a: b"]`, `cap_add: ["NET_ADMIN","SYS_TIME"]`, `user: "1000:1000"`,
		`ports: ["80:80","53:53/udp"]`, `environment: {"PASSWORD":"${PASSWORD}","my.key":"c$$d"}`, `volumes: ["/srv/x:/x:ro","keep:/keep:ro"]`, "\nvolumes:\n  keep: {}\n"} {
		if !strings.Contains(r.Compose, line) {
			t.Errorf("no %q in\n%s", line, r.Compose)
		}
	}
	for command, line := range map[string]string{
		`docker run --ulimit nofile=1:2 --ulimit=core=-1 --health-cmd 'curl -f x' img`: `ulimits: {"core":{"hard":-1,"soft":-1},"nofile":{"hard":2,"soft":1}}`,
		`docker run --entrypoint "/a b" img`:                                           `entrypoint: ["/a b"]`, `docker run --entrypoint "" img`: `entrypoint: []`,
	} {
		if r, err := ReadRun(command); err != nil || !strings.Contains(r.Compose, line) {
			t.Errorf("%s: no %q in\n%s%v", command, line, r.Compose, err)
		}
	}
	for command, port := range map[string]int{
		"docker run -p 53:53/tcp -p 53:53/udp -p 80:80 pihole": 80, "docker run -p 443:443 -p 80:80 -p 22:22 gitlab": 80, "docker run -p 443:443 img": 443,
		"docker run -p 8000:8000 -p 80:80 img": 8000, "docker run -p 51820:51820/udp -p 51821:51821 wg": 51821,
	} {
		r, err := ReadRun(command)
		if err != nil || r.Port != port {
			t.Errorf("%s: port %d %v", command, r.Port, err)
		}
		if o, err := Peek([]byte(r.Compose)); r.Compose != "" && (err != nil || o.Port != port) {
			t.Errorf("%s: port %d in the compose file, %v", command, o.Port, err)
		}
	}
	if r, err := ReadRun("docker run --sig-proxy=false --memory-swappiness=0 --pids-limit 100 -v $GITLAB_HOME/config:/etc/gitlab img"); err != nil || len(r.Notes) != 1 || r.Volumes[0].Name != "gitlab" || !strings.Contains(r.Compose, `pids_limit: "100"`) {
		t.Errorf("%+v %v", r, err)
	}
	if strings.Contains(r.Compose, "a$b") || r.Env[0].Value != "a$b" {
		t.Errorf("a value lies in the file: %+v\n%s", r.Env, r.Compose)
	}
	o, err := Peek([]byte(r.Compose))
	if err != nil || o.Service != "app" || o.Port != 80 || !slices.Equal(o.Variables, []string{"PASSWORD"}) {
		t.Errorf("%+v %v", o, err)
	}
}

func TestReadRunRefuses(t *testing.T) {
	for _, command := range []string{"", "nginx", "docker", "docker ps", "docker run", "docker run -d", "docker run -p", "docker run --made-up x img", "docker run --ulimit nofile img", "docker run <image>", "docker run $IMAGE",
		"docker run 'img", "docker run img && rm -rf /", "docker run img; ls", "docker run img | tee x", "echo a b docker run img", strings.Repeat("x", MaxText+1)} {
		if r, err := ReadRun(command); err == nil {
			t.Errorf("%.40q was taken: %+v", command, r)
		}
	}
}

func FuzzReadRun(f *testing.F) {
	f.Add("docker run -dp=80 -e A=b -v x:/y:ro -m 1g img cmd")
	f.Add("docker run -")
	f.Add("docker run -v : -p : --mount , --cpus x img")
	f.Fuzz(func(t *testing.T, command string) {
		r, err := ReadRun(command)
		if err == nil && r.Compose != "" {
			if _, err := Peek([]byte(r.Compose)); err != nil {
				t.Errorf("%q gives a file that cannot be read: %v\n%s", command, err, r.Compose)
			}
		}
	})
}
