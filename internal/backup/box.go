package backup

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/s3"
	"github.com/boracomet/gocker/internal/sftp"
)

// depot is where copies lie: a bucket, or a folder on another computer.
type depot interface {
	Put(ctx context.Context, key string, size int64, part func(off, n int64) io.Reader) error
	Get(ctx context.Context, key string) (io.ReadCloser, int64, error)
	Size(ctx context.Context, key string) (int64, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string, limit int) ([]s3.Object, error)
	Tidy(ctx context.Context, key string) // removes what a copy that never got there has left
}

const sftpScheme = "sftp://"

// box is a folder that is reached through SSH: a network storage at home, a rented storage box, another server. Every
// question is a connection of its own, because hours lie between them.
type box struct {
	addr, user, password string
	hostKey              string // the fingerprint that somebody has looked at
}

func (r remote) isBox() bool { return strings.HasPrefix(r.Endpoint, sftpScheme) }

// boxAddr reads sftp://host:port.
func boxAddr(endpoint string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || !strings.HasPrefix(endpoint, sftpScheme) || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return "", core.Bad("endpoint", "bad_endpoint", core.T("Type the address like this: sftp://nas.example.com. Add the port when it is not 22: sftp://nas.example.com:23.", "Adresi şöyle yazın: sftp://nas.example.com. Port 22 değilse ekleyin: sftp://nas.example.com:23."))
	}
	port := u.Port()
	if port == "" {
		port = "22"
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

// One order for everybody, so a computer with several keys always shows the same one.
var boxKeys = []string{ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}

var (
	errSeen     = errors.New("the key was seen")
	errOtherKey = core.Bad("endpoint", "storage_changed", core.T(
		"The storage identifies itself differently than when it was connected. If nobody set it up again, somebody may be in between, so nothing is sent. Otherwise open its settings and connect it again.",
		"Depolama, bağlandığı zamankinden farklı bir kimlik gösteriyor. Kimse onu yeniden kurmadıysa araya biri girmiş olabilir, bu yüzden hiçbir şey gönderilmiyor. Kurulduysa ayarlarını açıp yeniden bağlayın."))
	errBoxLogin = core.Bad("accessKey", "storage_keys", core.T(
		"The storage does not accept this user name and password.",
		"Depolama bu kullanıcı adını ve parolayı kabul etmiyor."))
	errBoxFiles = core.Bad("folder", "storage_denied", core.T(
		"This account may not write in this folder. Choose another folder, or allow it there.",
		"Bu hesap bu klasöre yazamıyor. Başka bir klasör seçin ya da orada izin verin."))
)

func (b *box) dial(ctx context.Context, check ssh.HostKeyCallback) (*ssh.Client, error) {
	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", b.addr)
	if err != nil {
		return nil, err
	}
	hello, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(hello, func() { _ = conn.Close() }) // something else than SSH may listen there
	answers := func(_, _ string, questions []string, _ []bool) ([]string, error) {
		out := make([]string, len(questions))
		for i := range out {
			out[i] = b.password
		}
		return out, nil
	}
	c, chans, reqs, err := ssh.NewClientConn(conn, b.addr, &ssh.ClientConfig{
		User: b.user, Auth: []ssh.AuthMethod{ssh.Password(b.password), ssh.KeyboardInteractive(answers)},
		HostKeyCallback: check, HostKeyAlgorithms: boxKeys, ClientVersion: "SSH-2.0-Gocker",
	})
	if !stop() && err == nil {
		err = hello.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return ssh.NewClient(c, chans, reqs), nil
}

// lookAt returns the fingerprint of the computer at an address. No password is sent.
func lookAt(ctx context.Context, addr string) (string, error) {
	var seen string
	_, err := (&box{addr: addr, user: "gocker"}).dial(ctx, func(_ string, _ net.Addr, k ssh.PublicKey) error {
		seen = ssh.FingerprintSHA256(k)
		return errSeen
	})
	if seen != "" {
		err = nil
	}
	return seen, err
}

// open signs in and begins the conversation about files, which ends with done.
func (b *box) open(ctx context.Context) (*sftp.Client, func(), error) {
	conn, err := b.dial(ctx, func(_ string, _ net.Addr, k ssh.PublicKey) error {
		if ssh.FingerprintSHA256(k) != b.hostKey {
			return errOtherKey
		}
		return nil
	})
	if err != nil {
		if strings.Contains(err.Error(), "unable to authenticate") {
			err = errBoxLogin.With(err)
		}
		return nil, nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	hangUp := func() { stop(); _ = conn.Close() }
	c, err := b.files(ctx, conn)
	if err != nil {
		hangUp()
		return nil, nil, err
	}
	return c, func() { _ = c.Close(); hangUp() }, nil
}

func (b *box) files(ctx context.Context, conn *ssh.Client) (*sftp.Client, error) {
	se, err := conn.NewSession()
	if err != nil {
		return nil, err
	}
	in, err := se.StdoutPipe()
	if err != nil {
		return nil, err
	}
	out, err := se.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := se.RequestSubsystem("sftp"); err != nil {
		return nil, core.Bad("endpoint", "storage_no_files", core.T(
			"This computer answers, but does not offer files over SFTP. Turn SFTP on there.",
			"Bu bilgisayar yanıt veriyor ama SFTP ile dosya sunmuyor. Orada SFTP'yi açın.")).With(err)
	}
	return sftp.New(ctx, in, out, func() { _ = se.Close() })
}

// told turns what the other computer says into the words of a storage.
func told(err error) error {
	var said *sftp.Error
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return &s3.Error{Status: http.StatusNotFound, Code: "NoSuchKey", Message: err.Error()}
	case errors.Is(err, fs.ErrPermission):
		return errBoxFiles.With(err)
	case errors.As(err, &said):
		return core.Unavailable("storage_failed", core.Tf("The storage refused this: %s", "Depolama bunu reddetti: %s", said.Text)).With(err)
	}
	return err
}

const unfinishedEnd = ".part"

// Put sends a file under another name first, so half a copy never looks like a whole one.
func (b *box) Put(ctx context.Context, key string, size int64, part func(off, n int64) io.Reader) error {
	c, done, err := b.open(ctx)
	if err != nil {
		return err
	}
	defer done()
	dir := ""
	for name := range strings.SplitSeq(path.Dir(key), "/") {
		if dir = path.Join(dir, name); dir == "." {
			break
		}
		if err := c.Mkdir(ctx, dir); err != nil && !errors.Is(err, fs.ErrExist) {
			return told(err)
		}
	}
	tmp := key + unfinishedEnd
	if err := c.Remove(ctx, tmp); err != nil && !errors.Is(err, fs.ErrNotExist) { // of an earlier try
		return told(err)
	}
	w, err := c.Create(ctx, tmp)
	if err != nil {
		return told(err)
	}
	_, err = io.Copy(w, part(0, size))
	if err = errors.Join(err, w.Close()); err == nil {
		err = c.Rename(ctx, tmp, key, true)
	}
	return told(err)
}

func (b *box) Tidy(ctx context.Context, key string) { _ = b.Delete(ctx, key+unfinishedEnd) }

func (b *box) Get(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	c, done, err := b.open(ctx)
	if err != nil {
		return nil, 0, err
	}
	f, err := c.Look(ctx, key, true)
	if err == nil {
		var r io.ReadCloser
		if r, err = c.Open(ctx, key); err == nil {
			return &boxFile{r, done}, f.Size, nil
		}
	}
	done()
	return nil, 0, told(err)
}

type boxFile struct {
	io.ReadCloser
	done func()
}

func (f *boxFile) Close() error {
	defer f.done()
	return f.ReadCloser.Close()
}

func (b *box) Size(ctx context.Context, key string) (int64, error) {
	c, done, err := b.open(ctx)
	if err != nil {
		return 0, err
	}
	defer done()
	f, err := c.Look(ctx, key, true)
	return f.Size, told(err)
}

func (b *box) Delete(ctx context.Context, key string) error {
	c, done, err := b.open(ctx)
	if err != nil {
		return err
	}
	defer done()
	if err := c.Remove(ctx, key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return told(err)
	}
	return nil
}

func (b *box) List(ctx context.Context, prefix string, limit int) ([]s3.Object, error) {
	c, done, err := b.open(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	dir := path.Clean(prefix) // "." when there is no folder
	all, _, err := c.List(ctx, dir, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, told(err)
	}
	var out []s3.Object
	for _, f := range all {
		if f.Kind == core.FileFile {
			out = append(out, s3.Object{Key: prefix + f.Name, Size: f.Size, Modified: time.UnixMilli(f.ChangedAt)})
		}
	}
	return out, nil
}
