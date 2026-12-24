package gitsrc

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/store/storetest"
)

// theirKey is a key as another panel keeps it, in the older PEM form, with the line of its public half.
func theirKey(t *testing.T) (private, public string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})), hostKeyLine(pub)
}

func (b *bench) adopt(address, branch, key string) (repoRow, core.Text) {
	b.t.Helper()
	id, note, err := b.s.Adopt(b.t.Context(), b.user, address, branch, key)
	if err != nil {
		b.t.Fatalf("%s: %v", address, err)
	}
	r, err := b.s.repo(b.t.Context(), id)
	if err != nil {
		b.t.Fatal(err)
	}
	return r, note
}

func TestAdoptWithTheKeyOfTheOldPanel(t *testing.T) {
	b := newBench(t)
	g, public, root, commits, _ := gitServer(t)
	b.s.git = g
	d := newSSHGit(t)
	private, line := theirKey(t)
	d.allow(line)
	at := "ssh://git@127.0.0.1:" + d.port + filepath.Join(root, "acme", "blog.git")

	r, note := b.adopt(at, "main", strings.ReplaceAll(private, "\n", "\r\n"))
	if !note.IsZero() || r.CloneURL != at || r.publicKey != line || r.hostKey != hostKeyLine(d.host.PublicKey()) || !r.problem.IsZero() || !r.Private || r.DefaultBranch != "main" {
		t.Fatalf("%+v, note %q", r, note.EN)
	}
	heads, err := b.s.remoteHeads(t.Context(), r.Repo, []string{"main"}, b.s.state(r.ID))
	if err != nil || heads["main"] != commits[2] {
		t.Fatalf("%v %v", heads, err)
	}
	var stored, audit string
	b.scan(&stored, `SELECT key_enc FROM repos WHERE id=?`, r.ID)
	all := `group_concat(detail)`
	if storetest.Postgres() {
		all = `string_agg(detail, ',')`
	}
	b.scan(&audit, `SELECT `+all+` FROM audit_log`)
	if stored == "" || strings.Contains(stored+audit, "PRIVATE KEY") {
		t.Errorf("the key is not kept secret: %q %q", stored, audit)
	}
	if again, note := b.adopt(at, "main", ""); again.ID != r.ID || !note.IsZero() {
		t.Errorf("a second app got %+v, %q", again, note.EN)
	}

	// Everybody may read this one, so its key is not needed and not kept.
	if r, note := b.adopt(public, "main", private); !note.IsZero() || r.CloneURL != public || r.publicKey != "" || r.Private {
		t.Errorf("%+v, note %q", r, note.EN)
	}
}

func TestAdoptWithoutAccess(t *testing.T) {
	b := newBench(t)
	g, _, root, _, _ := gitServer(t)
	b.s.git = g
	d := newSSHGit(t)
	private, line := theirKey(t)
	at := "ssh://git@127.0.0.1:" + d.port + filepath.Join(root, "acme", "blog.git")
	for name, key := range map[string]string{"refused": private, "none": "", "unusable": "-----BEGIN NOTHING-----"} {
		r, note := b.adopt(at, "work", key)
		if note.EN == "" || note.TR == "" || r.publicKey == "" || r.publicKey == line || r.hostKey != "" || r.problem.EN != errKeyWaits.Message.EN || r.DefaultBranch != "work" {
			t.Errorf("%s: %+v, note %q", name, r, note.EN)
		}
		if again, note := b.adopt(at, "work", ""); again.ID != r.ID || note.IsZero() {
			t.Errorf("%s: a second app is told nothing", name)
		}
		if name == "refused" { // the new key can be added like any other
			d.allow(r.publicKey)
			if c := b.call("POST", "/repos/"+r.ID+"/key/check", `{}`, nil); c != 200 {
				t.Errorf("%d", c)
			}
			if _, note := b.adopt(at, "main", ""); !note.IsZero() {
				t.Errorf("still told %q", note.EN)
			}
		}
		if err := b.s.removeRepo(t.Context(), r.ID); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAdoptOnGitHub(t *testing.T) {
	b := newBench(t)
	b.s.git = newGitHost(roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	}), false, nil)

	r, note := b.adopt("https://github.com/acme/blog", "main", "")
	if note.IsZero() || r.Provider != providerGitHub || r.CloneURL != "https://github.com/acme/blog.git" || r.problem.IsZero() || r.AccountID != "" {
		t.Fatalf("%+v, note %q", r, note.EN)
	}
	id := b.connect() // with an account, as the page says
	if id != r.ID {
		t.Fatalf("connected twice: %s and %s", id, r.ID)
	}
	for _, address := range []string{"https://github.com/Acme/blog.git", "git@github.com:acme/blog.git", "ssh://git@github.com/acme/blog"} {
		if r, note := b.adopt(address, "main", ""); r.ID != id || !note.IsZero() {
			t.Errorf("%s: %s, note %q", address, r.ID, note.EN)
		}
	}
	b.exec(`DELETE FROM repos`)
	if r, note := b.adopt("git@github.com:acme/blog.git", "main", ""); r.AccountID == "" || !r.Private || !note.IsZero() {
		t.Errorf("the connected account was not asked: %+v, note %q", r, note.EN)
	}

	// Who may not see it learns only that it is there, and who may not connect repositories connects none.
	b.user = &core.Principal{UserID: "u", RoleID: "role_x"}
	if _, _, err := b.s.Adopt(t.Context(), b.user, "github.com/acme/blog", "main", ""); code(err) != "repo_exists" {
		t.Errorf("%v", err)
	}
	if _, _, err := b.s.Adopt(t.Context(), b.user, "github.com/acme/shop", "main", ""); code(err) != "forbidden" {
		t.Errorf("%v", err)
	}
}

func TestAdoptRefusesOtherAddresses(t *testing.T) {
	b := newBench(t)
	d := newSSHGit(t)
	private, line := theirKey(t)
	d.allow(line)
	b.s.git = newGitHost(guardedTransport(false), false, nil)
	for address, want := range map[string]string{
		"":                                       "url_missing",
		"http://git.example.com/a/b":             "url_not_https",
		"https://ada:secret@git.example.com/a/b": "url_has_password",
		"file:///etc/passwd":                     "url_not_https",
		"--upload-pack=x":                        "url_invalid",
		"https://127.0.0.1/a/b":                  "private_address",
		"ssh://git@127.0.0.1:" + d.port + "/a/b": "private_address",
	} {
		if id, _, err := b.s.Adopt(t.Context(), owner, address, "main", private); code(err) != want || id != "" {
			t.Errorf("%q: %q, %v, want %s", address, id, err, want)
		}
	}
	var n int
	if b.scan(&n, `SELECT COUNT(*) FROM repos`); n != 0 {
		t.Errorf("%d repositories were connected", n)
	}
}

func TestSamePlace(t *testing.T) {
	const a = "https://git.example.com/acme/blog.git"
	for b, want := range map[string]bool{
		"https://git.example.com/Acme/Blog":            true,
		"git@git.example.com:acme/blog.git":            true,
		"ssh://git@git.example.com:2222/acme/blog.git": true,
		"https://git.example.com:3000/acme/blog.git":   false,
		"https://git.example.com/acme/blog2.git":       false,
		"git@example.com:acme/blog.git":                false,
	} {
		if got := samePlace(a, b); got != want {
			t.Errorf("%s: %v", b, got)
		}
	}
	if samePlace("ssh://git@h:22/a/b", "ssh://git@h:2222/a/b") {
		t.Error("two servers on one machine are the same")
	}
}
