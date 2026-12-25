package servers

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// sshd is an SSH server with a home folder of its own. Scripts really run there, in a shell of this machine.
type sshd struct {
	addr     string
	host     string
	port     int
	home     string
	password string
	key      ssh.PublicKey
	forbid   bool // forwarding
	noFiles  bool
	tools    string // a folder with programs that come before those of this machine
	engine   string // where a socket leads to, whichever was asked for
	seen     string // SSH_CONNECTION, "" for a server that does not tell

	mu    sync.Mutex
	conns []net.Conn
	sizes []string // of terminals
}

func newSSHD(t *testing.T) *sshd {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no shell here")
	}
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &sshd{addr: l.Addr().String(), home: t.TempDir(), password: "correct horse", key: signer.PublicKey()}
	host, port, _ := net.SplitHostPort(d.addr)
	d.host = host
	d.port, _ = strconv.Atoi(port)
	conf := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if d.password == "" || string(p) != d.password {
				return nil, errors.New("no")
			}
			return nil, nil
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			raw, _ := os.ReadFile(d.keys())
			for len(raw) > 0 {
				known, _, options, rest, err := ssh.ParseAuthorizedKey(raw)
				if err != nil {
					break
				}
				if string(known.Marshal()) == string(k.Marshal()) { // the first one counts, as in OpenSSH
					forced := slices.ContainsFunc(options, func(o string) bool { return strings.HasPrefix(o, "command=") })
					return &ssh.Permissions{Extensions: map[string]string{"forced": strconv.FormatBool(forced)}}, nil
				}
				raw = rest
			}
			return nil, errors.New("no")
		},
	}
	conf.AddHostKey(signer)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			d.mu.Lock()
			d.conns = append(d.conns, c)
			d.mu.Unlock()
			go d.serve(c, conf)
		}
	}()
	t.Cleanup(func() { _ = l.Close(); d.drop() })
	return d
}

func (d *sshd) path() string {
	return strings.TrimPrefix(d.tools+string(os.PathListSeparator)+os.Getenv("PATH"), string(os.PathListSeparator))
}

func (d *sshd) keys() string { return filepath.Join(d.home, ".ssh", "authorized_keys") }

// drop ends every connection, like a network that goes away.
func (d *sshd) drop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.conns {
		_ = c.Close()
	}
	d.conns = nil
}

func (d *sshd) serve(c net.Conn, conf *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		_ = c.Close()
		return
	}
	go d.listen(conn, reqs)
	for n := range chans {
		switch n.ChannelType() {
		case "session":
			go d.session(n, conn.Permissions != nil && conn.Permissions.Extensions["forced"] == "true")
		case "direct-tcpip", "direct-streamlocal@openssh.com":
			go d.forward(n)
		default:
			_ = n.Reject(ssh.UnknownChannelType, "")
		}
	}
}

// listen opens sockets here whose visitors go to the other end.
func (d *sshd) listen(conn *ssh.ServerConn, reqs <-chan *ssh.Request) {
	open := map[string]net.Listener{}
	for r := range reqs {
		switch r.Type {
		case "streamlocal-forward@openssh.com":
			at, _ := text(r.Payload)
			var l net.Listener
			err := errors.New("forbidden")
			if !d.forbid {
				l, err = net.Listen("unix", at)
			}
			_ = r.Reply(err == nil, nil)
			if err != nil {
				continue
			}
			open[at] = l
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					go func() {
						defer c.Close()
						ch, reqs, err := conn.OpenChannel("forwarded-streamlocal@openssh.com", ssh.Marshal(struct{ Path, Reserved string }{at, ""}))
						if err != nil {
							return
						}
						go ssh.DiscardRequests(reqs)
						go func() { _, _ = io.Copy(ch, c); _ = ch.CloseWrite() }()
						_, _ = io.Copy(c, ch)
					}()
				}
			}()
		case "cancel-streamlocal-forward@openssh.com":
			at, _ := text(r.Payload)
			if l := open[at]; l != nil {
				_ = l.Close()
			}
			_ = r.Reply(true, nil)
		default:
			_ = r.Reply(false, nil)
		}
	}
	for _, l := range open {
		_ = l.Close()
	}
}

func text(raw []byte) (string, []byte) {
	n := binary.BigEndian.Uint32(raw)
	return string(raw[4 : 4+n]), raw[4+n:]
}

func (d *sshd) forward(n ssh.NewChannel) {
	if d.forbid {
		_ = n.Reject(ssh.Prohibited, "administratively prohibited")
		return
	}
	network, addr := "unix", ""
	host, rest := text(n.ExtraData())
	if addr = host; n.ChannelType() == "direct-tcpip" {
		network, addr = "tcp", net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint32(rest))))
	}
	if network == "unix" && d.engine != "" {
		addr = d.engine
	}
	to, err := net.Dial(network, addr)
	if err != nil {
		_ = n.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := n.Accept()
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() { _, _ = io.Copy(to, ch); _ = to.(interface{ CloseWrite() error }).CloseWrite() }()
	_, _ = io.Copy(ch, to)
	_ = ch.Close()
	_ = to.Close()
}

func (d *sshd) session(n ssh.NewChannel, forced bool) {
	ch, reqs, err := n.Accept()
	if err != nil {
		return
	}
	end := func(code int) {
		_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, uint32(code)))
		_ = ch.Close()
	}
	size := func(raw []byte) string {
		return strconv.Itoa(int(binary.BigEndian.Uint32(raw[4:]))) + "x" + strconv.Itoa(int(binary.BigEndian.Uint32(raw)))
	}
	for r := range reqs {
		kind, line := r.Type, ""
		if kind == "exec" {
			if line, _ = text(r.Payload); line == quietShell {
				kind = "shell"
			}
		}
		switch kind {
		case "exec":
			_ = r.Reply(true, nil)
			if forced {
				line = "echo 'Please login as another user'; exit 142"
			}
			cmd := exec.Command("sh", "-c", line)
			cmd.Env = []string{"HOME=" + d.home, "PATH=" + d.path(), "TMPDIR=" + d.home, "SSH_CONNECTION=" + d.seen}
			cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
			go func() {
				var bad *exec.ExitError
				if err := cmd.Run(); errors.As(err, &bad) {
					end(bad.ExitCode())
				} else {
					end(0)
				}
			}()
		case "subsystem":
			program := ""
			for _, p := range []string{"/usr/libexec/sftp-server", "/usr/lib/openssh/sftp-server", "/usr/lib/ssh/sftp-server"} {
				if _, err := os.Stat(p); err == nil && !d.noFiles {
					program = p
				}
			}
			_ = r.Reply(program != "", nil)
			if program == "" {
				end(1)
				continue
			}
			cmd := exec.Command(program)
			cmd.Dir, cmd.Env, cmd.Stdin, cmd.Stdout = d.home, []string{"HOME=" + d.home}, ch, ch
			go func() { _ = cmd.Run(); end(0) }()
		case "pty-req":
			term, rest := text(r.Payload)
			d.mu.Lock()
			d.sizes = append(d.sizes, term+" "+size(rest))
			d.mu.Unlock()
			_ = r.Reply(true, nil)
		case "window-change":
			d.mu.Lock()
			d.sizes = append(d.sizes, size(r.Payload))
			d.mu.Unlock()
		case "shell": // answers every line in capitals and ends with "exit"
			_ = r.Reply(true, nil)
			go func() {
				var line strings.Builder
				one := make([]byte, 1)
				for {
					if _, err := ch.Read(one); err != nil {
						end(0)
						return
					}
					if one[0] != '\r' {
						line.WriteByte(one[0])
						continue
					}
					if line.String() == "exit" {
						end(3)
						return
					}
					_, _ = io.WriteString(ch, strings.ToUpper(line.String())+"\r\n")
					line.Reset()
				}
			}()
		default:
			_ = r.Reply(false, nil)
		}
	}
}
