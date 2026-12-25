package security

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const (
	farFor     = time.Hour // looking for updates costs a server a few seconds of work
	farAtOnce  = 4
	serverMark = "@" // between a check and its server
)

// Far is another server whose apps this panel looks after.
type Far struct {
	ID, Name string
	// Run gives a script to its shell. nil while the server is away.
	Run func(ctx context.Context, script string, out io.Writer) error
}

// farChecks are those that need nothing but reading.
func farChecks() []check {
	all := slices.Concat(networkChecks(), machineChecks(""))
	return slices.DeleteFunc(all, func(c check) bool {
		return !slices.Contains([]string{"network.ssh-password", "network.ssh-root", "network.ports", "network.cloud-keys", "machine.updates", "machine.autoupdates"}, c.id)
	})
}

// gather says everything those checks want to know, in one go. Lines of files and programs begin with a tab, so that
// nothing in them can be taken for one of ours. Like all of this it only reads and never uses sudo. What sshd includes is
// read line by line, because "for" would put the names of the files in the place of the pattern.
const gather = `export LC_ALL=C LANG=C; PATH=$PATH:/usr/local/sbin:/usr/sbin:/sbin
say() { printf '%s\n' "$*"; }
body() { head -c 262144 | sed 's/^/	/'; echo; }
file() { if [ -f "$1" ] && [ -r "$1" ]; then say "file $1"; body <"$1"; elif [ -e "$1" ]; then say "locked $1"; fi; }
files() { say "glob $1"; for f in $1; do file "$f"; done; }
dates() { say "glob $1"; stat -c 'time %Y %n' $1 2>/dev/null | head -n 2000; }
short=; command -v timeout >/dev/null 2>&1 && short='timeout 12'
ask() { command -v "$1" >/dev/null 2>&1 || return 0; out=$($short "$@" 2>&1); say "ran $? $*"; printf '%s\n' "$out" | body; }
say "kernel $(uname -s)"; say "uid $(id -u)"; say "home $HOME"
for p in apt-get dnf zypper apk pacman systemctl ufw firewall-cmd docker podman; do command -v $p >/dev/null 2>&1 && say "has $p"; done
for f in /etc/os-release /etc/ufw/ufw.conf /etc/dnf/automatic.conf; do file $f; done
files '/etc/apt/apt.conf.d/*'
for c in /etc/ssh/sshd_config /usr/etc/ssh/sshd_config; do
  file $c
  [ -r $c ] && tr -d '"' <$c | sed -n 's/^[[:space:]]*[Ii][Nn][Cc][Ll][Uu][Dd][Ee][[:space:]=]*//p' | tr -s ' \t' '\n\n' | while read -r p; do
    case $p in /*) ;; *) p=/etc/ssh/$p ;; esac
    files "$p"
  done
done
for p in /var/lib/apt/periodic/update-success-stamp /var/lib/apt/lists/partial /var/lib/apt/lists /usr/bin/unattended-upgrade /etc/NIXOS /var/lib/pacman/sync \
  "$HOME/.cache/libdnf5/*/repodata/*" '/var/tmp/dnf-*/*/repodata/*' '/var/cache/libdnf5/*/repodata/*' '/var/cache/dnf/*/repodata/*' \
  '/var/cache/zypp/raw/*/repodata/repomd.xml' '/var/cache/zypp/raw/*/content' '/var/cache/zypp/raw/*/cookie' '/var/cache/apk/APKINDEX.*' '/etc/apk/cache/APKINDEX.*'; do dates "$p"; done
for u in ssh sshd ssh.socket sshd.socket firewalld firewall nftables netfilter-persistent iptables ` + keysUnit + `; do ask systemctl is-active $u; done
for u in dnf-automatic-install.timer dnf-automatic.timer dnf5-automatic.timer; do ask systemctl is-enabled $u; done
[ "$(id -u)" = 0 ] && ask nft list ruleset && ask iptables -S
ask ` + farListens + `
if command -v curl >/dev/null 2>&1; then curl -s -m 2 --noproxy '*' -o /dev/null http://` + keysAt + `/ && say cloud
elif command -v wget >/dev/null 2>&1; then http_proxy= wget -q -T 2 -t 1 -O /dev/null http://` + keysAt + `/; case $? in 0|8) say cloud ;; esac; fi
if command -v apt-get >/dev/null 2>&1; then ask apt-get -s -o Debug::NoLocking=true --with-new-pkgs upgrade
elif command -v dnf >/dev/null 2>&1; then ask dnf -q --cacheonly check-update
elif command -v zypper >/dev/null 2>&1; then ask zypper --non-interactive --no-refresh list-updates
elif command -v apk >/dev/null 2>&1; then ask apk version -l '<'
else ask pacman -Qu; fi
say end`

const farListens = "ss -H -tlnp"

// farEnv turns what a server said into something the checks can ask. ok is false when it did not say everything.
func farEnv(said string, now time.Time) (e *env, ok bool) {
	type ran struct {
		out  strings.Builder
		code int
	}
	var (
		facts      = map[string]string{}
		has, globs []string
		files      = map[string]*strings.Builder{}
		locked     = map[string]bool{}
		times      = map[string]time.Time{}
		runs       = map[string]*ran{}
		seen       = map[string]bool{} // every file that is there
		into       *strings.Builder
	)
	for line := range strings.Lines(said) {
		if text, inside := strings.CutPrefix(line, "\t"); inside {
			if into != nil {
				into.WriteString(text)
			}
			continue
		}
		key, rest, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		switch key {
		case "": // the end of a file
			continue
		case "has":
			has = append(has, rest)
		case "glob":
			globs = append(globs, rest)
		case "locked":
			locked[rest], seen[rest] = true, true
		case "file":
			into = &strings.Builder{}
			files[rest], seen[rest] = into, true
			continue
		case "time":
			at, name, _ := strings.Cut(rest, " ")
			if n, err := strconv.ParseInt(at, 10, 64); err == nil {
				times[name], seen[name] = time.Unix(n, 0), true
			}
		case "ran":
			code, name, _ := strings.Cut(rest, " ")
			n, err := strconv.Atoi(code)
			if err != nil {
				break
			}
			r := &ran{code: n}
			runs[name], into = r, &r.out
			continue
		default:
			facts[key] = rest
		}
		into = nil
	}
	_, ended := facts["end"]
	_, cloud := facts["cloud"]
	run := func(_ context.Context, name string, args ...string) (string, int, error) {
		if r := runs[strings.Join(append([]string{name}, args...), " ")]; r != nil {
			return r.out.String(), r.code, nil
		}
		return "", -1, exec.ErrNotFound
	}
	return &env{
		goos: strings.ToLower(facts["kernel"]), admin: facts["uid"] == "0", far: true, run: run,
		has: func(name string) bool { return slices.Contains(has, name) },
		read: func(name string) (string, error) {
			switch f := files[name]; {
			case f != nil:
				return f.String(), nil
			case locked[name]:
				return "", fs.ErrPermission
			}
			return "", fs.ErrNotExist
		},
		glob: func(pattern string) []string {
			if !slices.Contains(globs, pattern) {
				return []string{pattern} // nobody looked there. It cannot be read, so the answer is not taken for complete.
			}
			var out []string
			for n := range seen {
				if fits, _ := path.Match(pattern, n); fits {
					out = append(out, n)
				}
			}
			slices.Sort(out)
			return out
		},
		stat: func(name string) (fs.FileInfo, error) {
			if at, there := times[name]; there {
				return dated{at: at}, nil
			}
			return nil, fs.ErrNotExist
		},
		listeners: func(ctx context.Context) ([]listener, error) {
			out, code, err := run(ctx, farListens)
			if err != nil || code != 0 {
				return nil, errors.New("the open ports are not known")
			}
			return parseSS(out), nil
		},
		getenv: func(name string) string {
			if name == "HOME" {
				return facts["home"]
			}
			return ""
		},
		now:      func() time.Time { return now },
		private:  func(context.Context) (private, bool) { return private{}, true },
		cloud:    func(context.Context) bool { return cloud },
		keysKept: func() bool { return false },
	}, ended
}

type dated struct {
	fs.FileInfo
	at time.Time
}

func (d dated) ModTime() time.Time { return d.at }

// parseSS reads lines like: LISTEN 0 128 0.0.0.0:22 0.0.0.0:* users:(("sshd",pid=1,fd=3))
func parseSS(out string) (list []listener) {
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) < 5 || f[0] != "LISTEN" {
			continue
		}
		i := strings.LastIndex(f[3], ":")
		port, err := strconv.ParseUint(f[3][i+1:], 10, 16)
		if i < 0 || err != nil {
			continue
		}
		ip, _, _ := strings.Cut(strings.Trim(f[3][:i], "[]"), "%")
		l := listener{ip: ip, port: uint32(port)}
		if _, name, ok := strings.Cut(line, `users:(("`); ok {
			l.process, _, _ = strings.Cut(name, `"`)
		}
		list = append(list, l)
	}
	return list
}

// farServer is what the page says about one server.
type farServer struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CheckedAt int64     `json:"checkedAt"` // 0 = not checked
	Why       core.Text `json:"why"`       // why not

	items []Check
	at    time.Time // of the last try
}

var (
	farAway   = core.T("The server does not answer right now.", "Sunucu şu an yanıt vermiyor.")
	farSystem = core.T("This check only knows Linux.", "Bu kontrol yalnızca Linux'u tanır.")
	farBroken = core.T("The server did not answer all questions in time. Check again later.", "Sunucu bütün soruları zamanında yanıtlamadı. Daha sonra yeniden kontrol edin.")
)

// farResults checks the other servers, those that nobody asked for an hour or, when somebody wants it, all of them.
func (s *Service) farResults(ctx context.Context, again bool) []farServer {
	if s.o.Servers == nil {
		return []farServer{}
	}
	asked := s.now()
	s.farRun.Lock()
	defer s.farRun.Unlock()
	list := s.o.Servers()
	out := make([]farServer, len(list))
	slots := make(chan struct{}, farAtOnce)
	var all sync.WaitGroup
	for i, f := range list {
		last, there := s.farLast[f.ID]
		keep := farFor
		if last.CheckedAt == 0 {
			keep = cacheFor
		}
		switch {
		case f.Run == nil:
			out[i] = farServer{Why: farAway}
		case there && (last.at.After(asked) || !again && s.now().Sub(last.at) < keep):
			out[i] = last
		default:
			all.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				out[i] = s.look(context.WithoutCancel(ctx), f)
			})
		}
	}
	all.Wait()
	s.farLast = map[string]farServer{}
	for i, f := range list {
		out[i].ID, out[i].Name = f.ID, f.Name
		if f.Run != nil {
			s.farLast[f.ID] = out[i]
		}
	}
	return out
}

func (s *Service) look(ctx context.Context, f Far) farServer {
	ctx, cancel := context.WithTimeout(ctx, runLimit)
	defer cancel()
	var said bytes.Buffer
	err := f.Run(ctx, gather, &said)
	now := s.now()
	e, ended := farEnv(said.String(), now)
	var known *core.Error
	switch {
	case errors.As(err, &known):
		return farServer{Why: known.Message, at: now}
	case err != nil || !ended:
		return farServer{Why: farBroken, at: now}
	case e.goos != "linux":
		return farServer{Why: farSystem, at: now}
	}
	r := farServer{CheckedAt: now.UnixMilli(), at: now, items: runChecks(ctx, e, farChecks())}
	for i := range r.items {
		r.items[i].ID += serverMark + f.ID
		r.items[i].Group = f.ID
	}
	return r
}

func (s *Service) knownFar(id string) bool {
	id, server, far := strings.Cut(id, serverMark)
	return far && s.o.Servers != nil && slices.ContainsFunc(farChecks(), func(c check) bool { return c.id == id }) &&
		slices.ContainsFunc(s.o.Servers(), func(f Far) bool { return f.ID == server })
}
