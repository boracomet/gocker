package gitsrc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// TestMain lets git call the test program in place of ssh, as it calls the real one.
func TestMain(m *testing.M) {
	if code, called := SSHHelper(); called {
		os.Exit(code)
	}
	os.Exit(m.Run())
}

// site is a GitLab or Gitea with one private repository, served by the real git.
type site struct {
	mu    sync.Mutex
	kind  string
	url   string
	token string
	hooks map[string]map[string]any
	calls []string
	more  map[string]any // answers to further questions, by path
}

func newSite(t *testing.T, b *bench, kind string) *site {
	t.Helper()
	g, base, _, _, _ := gitServer(t)
	to, _ := url.Parse(strings.TrimSuffix(base, "/acme/blog.git"))
	proxy := httputil.NewSingleHostReverseProxy(to)
	proxy.Transport = g.client.Transport
	s := &site{kind: kind, token: "tok-1", hooks: map[string]map[string]any{}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/api/") {
			s.api(w, r)
			return
		}
		user, pass, _ := r.BasicAuth()
		if want := (source{provider: kind, login: "ada"}).gitUser(); user != want || pass != s.token {
			w.WriteHeader(401)
			return
		}
		r.Header.Del("Authorization")
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	s.url, b.s.git = srv.URL, g
	return s
}

func (s *site) api(w http.ResponseWriter, r *http.Request) {
	path, ok := strings.CutPrefix(r.URL.EscapedPath(), forges[s.kind].api)
	s.calls = append(s.calls, r.Method+" "+path)
	reply := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
	if r.Header.Get("Authorization") != "Bearer "+s.token {
		reply(401, map[string]any{"message": "401 Unauthorized"})
		return
	}
	repo := map[string]any{"id": 7, "full_name": "acme/blog", "private": true, "default_branch": "main", "updated_at": "2026-05-01T10:00:00Z", "clone_url": "http://wrong.example/acme/blog.git"}
	user := map[string]any{"login": "ada", "full_name": "Ada"}
	hooks := "/repos/acme/blog/hooks"
	if s.kind == providerGitLab {
		repo = map[string]any{"id": 7, "path_with_namespace": "acme/blog", "visibility": "private", "default_branch": "main", "last_activity_at": "2026-05-01T10:00:00.000Z", "description": nil}
		user = map[string]any{"username": "ada", "name": "Ada"}
		hooks = "/projects/7/hooks"
	}
	switch {
	case !ok:
		reply(404, nil)
	case s.more[path] != nil:
		reply(200, s.more[path])
	case path == "/user":
		reply(200, user)
	case path == "/projects" || path == "/user/repos":
		if r.URL.Query().Get("page") == "2" {
			reply(200, []any{map[string]any{"id": 8, "path_with_namespace": "acme/empty", "full_name": "acme/empty", "visibility": "public"}})
			return
		}
		w.Header().Set("Link", `<x?page=2>; rel="next"`)
		reply(200, []any{repo})
	case path == "/projects/acme%2Fblog" || path == "/repos/acme/blog":
		reply(200, repo)
	case r.Method == http.MethodPost && path == hooks:
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		s.hooks["31"] = in
		reply(201, map[string]any{"id": 31})
	case r.Method == http.MethodDelete && path == hooks+"/31" && s.hooks["31"] != nil:
		delete(s.hooks, "31")
		w.WriteHeader(204)
	default:
		reply(404, nil)
	}
}

func TestAccountsOnOtherServers(t *testing.T) {
	for _, kind := range []string{providerGitLab, providerGitea, providerGHE} {
		t.Run(kind, func(t *testing.T) {
			b := newBench(t)
			s := newSite(t, b, kind)
			body := func(token, more string) string {
				return fmt.Sprintf(`{"provider":%q,"baseUrl":%q,"token":%q%s}`, kind, s.url+"/", token, more)
			}
			b.wantFail("POST", "/git/accounts", body("wrong", ""), 400, "token_rejected")
			b.wantFail("POST", "/git/accounts", strings.Replace(body("tok-1", ""), "https:", "http:", 1), 400, "url_not_https")
			var acc struct{ Item account }
			if c := b.call("POST", "/git/accounts", body("tok-1", ""), &acc); c != 200 || acc.Item.Login != "ada" || acc.Item.Name != "Ada" || acc.Item.BaseURL != s.url {
				t.Fatalf("%d %+v", c, acc)
			}
			var list struct {
				Items    []remoteRepo
				NextPage int
			}
			if b.call("GET", "/git/accounts/"+acc.Item.ID+"/repos", "", &list); len(list.Items) != 1 || list.NextPage != 2 || !list.Items[0].Private || list.Items[0].PushedAt == 0 {
				t.Fatalf("%+v", list)
			}
			var many struct {
				Added  int
				Failed []notAdded
			}
			if c := b.call("POST", "/repos/many", `{"accountId":"`+acc.Item.ID+`","all":true}`, &many); c != 200 || many.Added != 2 || len(many.Failed) > 0 {
				t.Fatalf("%d %+v", c, many)
			}
			var repos struct{ Items []repoView }
			b.call("GET", "/repos", "", &repos)
			r := repos.Items[0]
			if r.CloneURL != s.url+"/acme/blog.git" || r.Provider != kind || !r.Private || !r.Ready || r.DefaultBranch != "main" {
				t.Fatalf("%+v", r)
			}
			b.wantFail("POST", "/repos", `{"accountId":"`+acc.Item.ID+`","fullName":"acme/blog"}`, 409, "repo_exists")
			var branches struct{ Items []branchView }
			if c := b.call("GET", "/repos/"+r.ID+"/branches", "", &branches); c != 200 || len(branches.Items) != 1 {
				t.Fatalf("%d %+v", c, branches)
			}
			dir := t.TempDir()
			c, _, err := b.s.download(t.Context(), r.Repo, "main", "", dir, fullTree, func(string) {})
			if got, _ := os.ReadFile(filepath.Join(dir, "file.txt")); err != nil || string(got) != "three" || c.Message != "version three" {
				t.Fatalf("%q %+v %v", got, c, err)
			}

			// Webhook.
			if c := b.call("POST", "/repos/"+r.ID+"/webhook", "", nil); c != 200 {
				t.Fatalf("webhook: %d", c)
			}
			h := s.hooks["31"]
			conf, _ := h["config"].(map[string]any)
			target, _ := h["url"].(string)
			secret, _ := h["token"].(string)
			if kind != providerGitLab {
				target, _ = conf["url"].(string)
				secret, _ = conf["secret"].(string)
			}
			if target != "https://hooks.example.com/hooks/git/"+r.ID || len(secret) < 32 {
				t.Fatalf("%+v", h)
			}
			msg := push("refs/heads/main", shaA, shaB)
			send := func(secret string) int {
				q := httptest.NewRequest("POST", "/hooks/git/"+r.ID, strings.NewReader(msg))
				if kind == providerGitLab {
					q.Header.Set("X-Gitlab-Event", "Push Hook")
					q.Header.Set("X-Gitlab-Token", secret)
				} else {
					q.Header.Set("X-Gitea-Signature", fmt.Sprintf("%x", sign(secret, []byte(msg))))
				}
				w := httptest.NewRecorder()
				b.h.ServeHTTP(w, q)
				return w.Code
			}
			if send("wrong") != 404 || len(b.s.jobs) != 0 || send(secret) != 200 || len(b.s.jobs) != 1 {
				t.Fatal("webhook messages are not told apart")
			}
			if c := b.call("DELETE", "/repos/"+r.ID+"/webhook", "", nil); c != 200 || len(s.hooks) != 0 {
				t.Fatalf("%d %v", c, s.hooks)
			}

			// The token stops working, and a new one repairs everything.
			s.mu.Lock()
			s.token = "tok-2"
			s.mu.Unlock()
			b.wantFail("GET", "/repos/"+r.ID+"/branches", "", 409, "git_token_rejected")
			var accounts struct{ Items []account }
			if b.call("GET", "/git/accounts", "", &accounts); accounts.Items[0].LastError == "" {
				t.Fatal("the account looks fine")
			}
			if c := b.call("POST", "/git/accounts", body("tok-2", `,"accountId":"`+acc.Item.ID+`"`), nil); c != 200 {
				t.Fatalf("renew: %d", c)
			}
			if c := b.call("GET", "/repos/"+r.ID+"/branches", "", nil); c != 200 {
				t.Fatalf("after the renewal: %d", c)
			}
			if b.call("GET", "/git/accounts", "", &accounts); len(accounts.Items) != 1 || accounts.Items[0].LastError != "" {
				t.Fatalf("%+v", accounts)
			}
		})
	}
}

func TestPrivateRepositoryWithPassword(t *testing.T) {
	b := newBench(t)
	s := newSite(t, b, providerGit)
	at := s.url + "/acme/blog.git"
	b.wantFail("POST", "/repos", `{"cloneUrl":"`+at+`"}`, 400, "repo_not_public")
	b.wantFail("POST", "/repos", `{"cloneUrl":"`+at+`","username":"ada","token":"nope"}`, 409, "git_token_rejected")
	b.wantFail("POST", "/repos", `{"cloneUrl":"https://github.com/a/b","token":"x"}`, 400, "use_github")
	var one struct{ Item repoView }
	if c := b.call("POST", "/repos", `{"cloneUrl":"`+at+`","username":"ada","token":"tok-1"}`, &one); c != 200 || !one.Item.Private || one.Item.AccountID == "" {
		t.Fatalf("%d %+v", c, one)
	}
	b.wantFail("GET", "/git/accounts/"+one.Item.AccountID+"/repos", "", 409, "git_no_list")
	b.wantFail("POST", "/git/accounts", `{"provider":"git","accountId":"`+one.Item.AccountID+`","token":"bad"}`, 409, "git_token_rejected")

	// The account is known now: the address alone is enough.
	if c := b.call("DELETE", "/repos/"+one.Item.ID, "", nil); c != 200 {
		t.Fatal(c)
	}
	was := one.Item.AccountID
	if c := b.call("POST", "/repos", `{"cloneUrl":"`+at+`"}`, &one); c != 200 || one.Item.AccountID != was {
		t.Fatalf("%d %+v", c, one)
	}

	// Nobody can set up the webhook for us here. The person gets what they need for it.
	b.wantFail("POST", "/repos/"+one.Item.ID+"/webhook", "", 409, "webhook_not_possible")
	var hand struct{ URL, Secret string }
	if c := b.call("POST", "/repos/"+one.Item.ID+"/webhook", `{"byHand":true}`, &hand); c != 200 || !strings.HasSuffix(hand.URL, one.Item.ID) {
		t.Fatalf("%d %+v", c, hand)
	}
	if c, _ := b.hook(one.Item.ID, "", hand.Secret, `{"push":{"changes":[]}}`); c != 200 || !b.s.state(one.Item.ID).again {
		t.Errorf("a message in other words was not understood as a reason to look: %d", c)
	}

	// Whatever happens to the address in the database, the token stays with its server.
	b.exec(`UPDATE repos SET clone_url='https://evil.example/acme/blog.git'`)
	b.wantFail("GET", "/repos/"+one.Item.ID+"/branches", "", 409, "git_other_host")
}

func TestTokenDoesNotFollowRedirects(t *testing.T) {
	hits := 0
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer other.Close()
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path+"?"+r.URL.RawQuery, http.StatusFound)
	}))
	defer first.Close()
	g := newGitHost(first.Client().Transport, true, nil)
	if _, err := g.as(access{user: "ada", secret: "x"}).refs(t.Context(), first.URL+"/a/b"); err == nil || hits != 0 {
		t.Fatalf("%v, %d requests to the other server", err, hits)
	}
	if _, _ = g.refs(t.Context(), first.URL+"/a/b"); hits == 0 {
		t.Error("a public address may move")
	}
}

// sshGit is an SSH server that runs git for whoever has one of its keys.
type sshGit struct {
	mu   sync.Mutex
	host ssh.Signer
	keys []string
	ran  []string
	port string
	old  bool // refuses GIT_PROTOCOL, like servers that know only the first way to talk
}

func newSSHGit(t *testing.T) *sshGit {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	d := &sshGit{}
	d.newHost(t)
	_, d.port, _ = net.SplitHostPort(l.Addr().String())
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go d.serve(c)
		}
	}()
	return d
}

func (d *sshGit) newHost(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	s, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	d.mu.Lock()
	d.host = s
	d.mu.Unlock()
}

func (d *sshGit) allow(line string) { d.mu.Lock(); d.keys = []string{line}; d.mu.Unlock() }

func (d *sshGit) serve(c net.Conn) {
	d.mu.Lock()
	conf := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		d.mu.Lock()
		defer d.mu.Unlock()
		if slices.ContainsFunc(d.keys, func(l string) bool { return strings.HasPrefix(l, hostKeyLine(k)) }) {
			return nil, nil
		}
		return nil, errors.New("no")
	}}
	conf.AddHostKey(d.host)
	d.mu.Unlock()
	_, chans, reqs, err := ssh.NewServerConn(c, conf)
	if err != nil {
		_ = c.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for n := range chans {
		ch, reqs, err := n.Accept()
		if err != nil {
			return
		}
		go func() {
			env := []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
			for r := range reqs {
				var one struct{ A string }
				var two struct{ A, B string }
				switch {
				case r.Type == "env" && !d.old && ssh.Unmarshal(r.Payload, &two) == nil:
					env = append(env, two.A+"="+two.B)
					_ = r.Reply(true, nil)
				case r.Type == "exec" && ssh.Unmarshal(r.Payload, &one) == nil:
					_ = r.Reply(true, nil)
					d.mu.Lock()
					d.ran = append(d.ran, one.A)
					d.mu.Unlock()
					cmd := exec.Command("sh", "-c", one.A)
					cmd.Env, cmd.Stdout, cmd.Stderr = env, ch, ch.Stderr()
					in, _ := cmd.StdinPipe()
					go func() { _, _ = io.Copy(in, ch); _ = in.Close() }()
					code := uint32(0)
					if err := cmd.Run(); err != nil {
						code = 128
					}
					_, _ = ch.SendRequest("exit-status", false, binary.BigEndian.AppendUint32(nil, code))
					_ = ch.Close()
				default:
					_ = r.Reply(false, nil)
				}
			}
		}()
	}
}

func TestDeployKey(t *testing.T) {
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprint("old=", old), func(t *testing.T) {
			b := newBench(t)
			g, _, root, commits, _ := gitServer(t)
			b.s.git = g
			d := newSSHGit(t)
			d.old = old
			at := "ssh://git@127.0.0.1:" + d.port + filepath.Join(root, "acme", "blog.git")
			var one struct{ Item repoView }
			if c := b.call("POST", "/repos", `{"cloneUrl":"`+at+`"}`, &one); c != 200 || one.Item.Ready || !strings.HasPrefix(one.Item.PublicKey, "ssh-ed25519 ") || one.Item.LastError == "" {
				t.Fatalf("%d %+v", c, one)
			}
			id := one.Item.ID
			b.wantFail("GET", "/repos/"+id+"/branches", "", 409, "git_key_waits")
			b.wantFail("POST", "/repos/"+id+"/key/check", `{}`, 409, "git_key_refused")
			if b.call("GET", "/repos/"+id, "", &one); one.Item.Ready {
				t.Fatal("a server that refused us is trusted")
			}
			d.allow(one.Item.PublicKey)
			if c := b.call("POST", "/repos/"+id+"/key/check", `{}`, &one); c != 200 || !one.Item.Ready || one.Item.LastError != "" || !strings.HasPrefix(one.Item.HostKey, "SHA256:") || one.Item.DefaultBranch != "main" {
				t.Fatalf("%d %+v", c, one)
			}
			r, err := b.s.repo(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			heads, err := b.s.remoteHeads(t.Context(), r.Repo, []string{"main", "gone"}, b.s.state(id))
			if err != nil || len(heads) != 1 || heads["main"] != commits[2] {
				t.Fatalf("%v %v", heads, err)
			}
			for sha, text := range map[string]string{"": "three", commits[0]: "one"} {
				dir := t.TempDir()
				c, _, err := b.s.download(t.Context(), r.Repo, "main", sha, dir, fullTree, func(string) {})
				if got, _ := os.ReadFile(filepath.Join(dir, "file.txt")); err != nil || string(got) != text || c.Message != "version "+text {
					t.Fatalf("%q: %q %+v %v", sha, got, c, err)
				}
			}
			for _, line := range d.ran {
				if !strings.HasPrefix(line, sshUploadPack) {
					t.Errorf("ran %q", line)
				}
			}

			// Another machine answers under the same address.
			d.newHost(t)
			b.wantFail("GET", "/repos/"+id+"/branches", "", 409, "git_host_changed")
			if _, _, err := b.s.download(t.Context(), r.Repo, "main", "", t.TempDir(), fullTree, func(string) {}); code(err) != "git_host_changed" {
				t.Fatalf("downloaded from a stranger: %v", err)
			}
			b.wantFail("POST", "/repos/"+id+"/key/check", `{}`, 409, "git_host_changed")
			if c := b.call("POST", "/repos/"+id+"/key/check", `{"trust":true}`, nil); c != 200 {
				t.Fatal(c)
			}
			if c := b.call("GET", "/repos/"+id+"/branches", "", nil); c != 200 {
				t.Fatal(c)
			}
			before := one.Item.PublicKey
			if c := b.call("POST", "/repos/"+id+"/key", "", &one); c != 200 || one.Item.PublicKey == before {
				t.Fatalf("%d %+v", c, one)
			}
			b.wantFail("GET", "/repos/"+id+"/branches", "", 409, "git_key_refused")
			b.wantFail("POST", "/repos", `{"cloneUrl":"`+at+`"}`, 409, "repo_exists")
		})
	}
}

func TestSSHStaysOnTheInternet(t *testing.T) {
	d := newSSHGit(t)
	key, _, err := newDeployKey()
	if err != nil {
		t.Fatal(err)
	}
	g := newGitHost(noNetwork{}, false, nil).as(access{key: key, hostKey: hostKeyLine(d.host.PublicKey())})
	if _, err := g.refs(context.Background(), "ssh://git@127.0.0.1:"+d.port+"/a/b"); code(err) != "private_address" {
		t.Errorf("%v", err)
	}
	if err := (helper{Private: true}).run("rm -rf /"); err == nil {
		t.Error("the stand-in for ssh runs anything")
	}
}
