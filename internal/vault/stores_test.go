package vault

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/cloudkey"
)

const (
	goodKey = "good-key-of-the-store"
	hidden  = "s3cret-value"
)

// said is what the stand-in heard, with the host the request was meant for.
type said struct {
	*http.Request
	body string
}

// standIn answers for every host, so that the real addresses are tried without a network.
func standIn(t *testing.T, answer func(w http.ResponseWriter, r said)) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		answer(w, said{r, string(raw)})
	}))
	old := client.Transport
	client.Transport = &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	t.Cleanup(func() { client.Transport.(*http.Transport).CloseIdleConnections(); client.Transport = old; srv.Close() })
}

func googleFile(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "project_id": "shop-1", "private_key_id": "k1", "client_email": "reader@shop-1.iam.gserviceaccount.com",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))})
	return string(raw)
}

// store is one kind with the answers its documentation shows.
type store struct {
	c      Client
	path   string
	good   func(value string) string
	refuse func(w http.ResponseWriter, r said, what error) bool // answers for a refusal; false: this request goes through
	pass   func(w http.ResponseWriter, r said) bool             // the request that changes the key into a pass
	check  func(t *testing.T, r said)
}

func jsonOf(v any) string { raw, _ := json.Marshal(v); return string(raw) }

func reply(w http.ResponseWriter, status int, body string) bool {
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
	return true
}

func oauth(host, path string) func(http.ResponseWriter, said) bool {
	return func(w http.ResponseWriter, r said) bool {
		if r.Host != host || r.URL.Path != path || r.Method != "POST" {
			return false
		}
		return reply(w, 200, `{"access_token":"the-pass","expires_in":3599,"token_type":"Bearer"}`)
	}
}

func same(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %q, want %q", what, got, want)
	}
}

func byStatus(w http.ResponseWriter, what error) bool {
	return reply(w, map[error]int{ErrKey: 401, ErrRights: 403, ErrMissing: 404, ErrBusy: 429}[what], `{"message":"`+hidden+`"}`)
}

func stores(t *testing.T) map[string]store {
	bearer := func(host, uri, pass string) func(*testing.T, said) {
		return func(t *testing.T, r said) {
			same(t, "host", r.Host, host)
			same(t, "address", r.Method+" "+r.RequestURI, "GET "+uri)
			same(t, "pass", r.Header.Get("Authorization"), "Bearer "+pass)
		}
	}
	return map[string]store{
		Amazon: {
			c: Client{Region: "eu-central-1", ID: "AKIDEXAMPLE1234567", Token: goodKey}, path: "prod/blog",
			good: func(v string) string { return jsonOf(map[string]any{"Name": "prod/blog", "SecretString": v}) },
			refuse: func(w http.ResponseWriter, _ said, what error) bool {
				code := map[error]string{ErrKey: "UnrecognizedClientException", ErrRights: "AccessDeniedException", ErrMissing: "ResourceNotFoundException", ErrBusy: "ThrottlingException"}[what]
				return reply(w, 400, jsonOf(map[string]string{"__type": "com.amazonaws#" + code, "message": hidden}))
			},
			check: func(t *testing.T, r said) {
				same(t, "host", r.Host, "secretsmanager.eu-central-1.amazonaws.com")
				same(t, "address", r.Method+" "+r.RequestURI, "POST /")
				same(t, "action", r.Header.Get("X-Amz-Target"), "secretsmanager.GetSecretValue")
				same(t, "kind", r.Header.Get("Content-Type"), "application/x-amz-json-1.1")
				same(t, "body", r.body, `{"SecretId":"prod/blog"}`)
				// SignAWS itself is held against the example Amazon published. Here it only counts that this request was signed.
				at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
				if err != nil {
					t.Fatal(err)
				}
				again, _ := http.NewRequest(r.Method, "https://"+r.Host+"/", nil)
				again.Header.Set("Content-Type", r.Header.Get("Content-Type"))
				again.Header.Set("X-Amz-Target", r.Header.Get("X-Amz-Target"))
				cloudkey.SignAWS(again, []byte(r.body), "secretsmanager", "eu-central-1", "AKIDEXAMPLE1234567", goodKey, at)
				same(t, "signature", r.Header.Get("Authorization"), again.Header.Get("Authorization"))
			},
		},
		Doppler: {
			c: Client{Token: goodKey}, path: "SMTP_PASS",
			good:   func(v string) string { return jsonOf(map[string]string{"SMTP_PASS": v}) },
			refuse: func(w http.ResponseWriter, _ said, what error) bool { return byStatus(w, what) },
			check:  bearer("api.doppler.com", "/v3/configs/config/secrets/download?format=json&secrets=SMTP_PASS", goodKey),
		},
		Infisical: {
			c: Client{Address: "https://secrets.example.com", Project: "p-1", Environment: "prod", ID: "id-1", Token: goodKey}, path: "web/mail/SMTP PASS",
			good: func(v string) string {
				return jsonOf(map[string]any{"secret": map[string]any{"secretKey": "SMTP PASS", "secretValue": v, "secretValueHidden": false}})
			},
			pass: func(w http.ResponseWriter, r said) bool {
				if r.URL.Path != "/api/v1/auth/universal-auth/login" || r.Method != "POST" || r.body != `{"clientId":"id-1","clientSecret":"`+goodKey+`"}` {
					return false
				}
				return reply(w, 200, `{"accessToken":"the-pass","expiresIn":7200,"tokenType":"Bearer"}`)
			},
			refuse: func(w http.ResponseWriter, r said, what error) bool {
				if login := strings.HasSuffix(r.URL.Path, "/login"); login != (what == ErrKey) {
					return false
				} else if login {
					return reply(w, 401, `{"statusCode":401,"message":"`+hidden+`","error":"UnauthorizedError"}`)
				}
				return byStatus(w, what)
			},
			check: bearer("secrets.example.com", "/api/v4/secrets/SMTP%20PASS?environment=prod&projectId=p-1&secretPath=%2Fweb%2Fmail", "the-pass"),
		},
		Google: {
			c: Client{Token: googleFile(t)}, path: "blog",
			good: func(v string) string {
				return jsonOf(map[string]any{"name": "x", "payload": map[string]string{"data": base64.StdEncoding.EncodeToString([]byte(v)), "dataCrc32c": "1"}})
			},
			pass: oauth("oauth2.googleapis.com", "/token"),
			refuse: func(w http.ResponseWriter, r said, what error) bool {
				if login := r.Host == "oauth2.googleapis.com"; login != (what == ErrKey) {
					return false
				} else if login {
					return reply(w, 400, `{"error":"invalid_grant","error_description":"Invalid JWT Signature. `+hidden+`"}`)
				}
				return byStatus(w, what)
			},
			check: bearer("secretmanager.googleapis.com", "/v1/projects/shop-1/secrets/blog/versions/latest:access", "the-pass"),
		},
		Azure: {
			c: Client{Address: "https://my-company.vault.azure.net", Tenant: "t-1", ID: "app-1", Token: goodKey}, path: "blog",
			good: func(v string) string { return jsonOf(map[string]any{"value": v, "id": "x"}) },
			pass: oauth("login.microsoftonline.com", "/t-1/oauth2/v2.0/token"),
			refuse: func(w http.ResponseWriter, r said, what error) bool {
				if login := r.Host == "login.microsoftonline.com"; login != (what == ErrKey) {
					return false
				} else if login {
					return reply(w, 401, `{"error":"invalid_client","error_description":"AADSTS7000215: `+hidden+`"}`)
				}
				return byStatus(w, what)
			},
			check: bearer("my-company.vault.azure.net", "/secrets/blog?api-version=2025-07-01", "the-pass"),
		},
	}
}

func TestStores(t *testing.T) {
	for kind, s := range stores(t) {
		s.c.Kind = kind
		t.Run(kind, func(t *testing.T) {
			var now func(w http.ResponseWriter, r said) // for the request of the value
			passes := 0
			standIn(t, func(w http.ResponseWriter, r said) {
				if s.pass != nil && s.pass(httptest.NewRecorder(), r) {
					passes++
				}
				now(w, r)
			})
			answer := func(fn func(w http.ResponseWriter, r said)) *Client {
				now = func(w http.ResponseWriter, r said) {
					if s.pass == nil || !s.pass(w, r) {
						fn(w, r)
					}
				}
				c := s.c
				return &c
			}
			leaks := func(err error) {
				t.Helper()
				for _, no := range []string{hidden, goodKey, "the-pass", "PRIVATE"} {
					if err != nil && strings.Contains(err.Error(), no) {
						t.Errorf("the error tells too much: %v", err)
					}
				}
			}

			c := answer(func(w http.ResponseWriter, r said) { s.check(t, r); reply(w, 200, s.good(hidden)) })
			got, err := c.Read(t.Context(), s.path)
			if err != nil || got[""] != hidden || len(got) != 1 {
				t.Fatalf("%v %v", got, err)
			}
			if _, err := c.Read(t.Context(), s.path); err != nil || s.pass != nil && passes != 1 {
				t.Errorf("%d passes for two questions, %v", passes, err)
			}
			c = answer(func(w http.ResponseWriter, _ said) { reply(w, 200, s.good(`{"password":"p w","port":5432}`)) })
			if got, err := c.Read(t.Context(), s.path); err != nil || got["password"] != "p w" || got["port"] != "5432" || got[""] != `{"password":"p w","port":5432}` {
				t.Errorf("%v %v", got, err)
			}

			for _, want := range []error{ErrKey, ErrRights, ErrMissing, ErrBusy} {
				c := s.c
				now = func(w http.ResponseWriter, r said) {
					if !s.refuse(w, r, want) && !s.pass(w, r) {
						t.Errorf("unexpected request %s %s", r.Method, r.URL)
					}
				}
				_, err := c.Read(t.Context(), s.path)
				if !errors.Is(err, want) {
					t.Errorf("%v, want %v", err, want)
				}
				leaks(err)
			}

			bad := map[string]func(w http.ResponseWriter, r said){
				"broken":   func(w http.ResponseWriter, _ said) { reply(w, 500, hidden) },
				"no store": func(w http.ResponseWriter, _ said) { reply(w, 200, "<html>"+hidden) },
				"cut off": func(w http.ResponseWriter, _ said) {
					w.Header().Set("Content-Length", "5000")
					reply(w, 200, s.good(hidden))
				},
				"very large": func(w http.ResponseWriter, _ said) { reply(w, 200, s.good(strings.Repeat("x", answerMax))) },
				"elsewhere": func(w http.ResponseWriter, r said) {
					if r.URL.Path == "/stolen" {
						t.Error("the key went to another address")
					}
					http.Redirect(w, r.Request, "https://other.example.com/stolen", http.StatusTemporaryRedirect)
				},
			}
			for name, fn := range bad {
				_, err := answer(fn).Read(t.Context(), s.path)
				if err == nil || errors.Is(err, ErrKey) || errors.Is(err, ErrMissing) || errors.Is(err, ErrRights) {
					t.Errorf("%s: %v", name, err)
				}
				leaks(err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			c = answer(func(_ http.ResponseWriter, r said) { cancel(); <-r.Context().Done() }) // it never answers
			if _, err := c.Read(ctx, s.path); !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
		})
	}
}

func TestLook(t *testing.T) {
	for kind, s := range stores(t) {
		s.c.Kind = kind
		t.Run(kind, func(t *testing.T) {
			ok := true
			standIn(t, func(w http.ResponseWriter, r said) {
				switch {
				case r.Host == "sts.eu-central-1.amazonaws.com" && r.body == "Action=GetCallerIdentity&Version=2011-06-15":
					if ok {
						reply(w, 200, `<GetCallerIdentityResponse/>`)
						return
					}
					reply(w, 403, `<ErrorResponse><Error><Code>InvalidClientTokenId</Code><Message>no</Message></Error></ErrorResponse>`)
				case r.Host == "api.doppler.com" && r.URL.Path == "/v3/me":
					reply(w, map[bool]int{true: 200, false: 401}[ok], `{}`)
				case r.Host == "my-company.vault.azure.net":
					if r.Header.Get("Authorization") != "" {
						t.Error("a pass for a question that needs none")
					}
					reply(w, 401, `{}`)
				case !ok && s.refuse(w, r, ErrKey):
				case s.pass == nil || !s.pass(w, r):
					t.Errorf("unexpected request %s %s", r.Host, r.URL)
				}
			})
			c := s.c
			if l, err := c.Look(t.Context()); err != nil || l != (Life{}) {
				t.Error(l, err)
			}
			ok, c = false, s.c
			if _, err := c.Look(t.Context()); !errors.Is(err, ErrKey) {
				t.Error(err)
			}
		})
	}
}

func TestClock(t *testing.T) {
	all := stores(t)
	for kind, body := range map[string]string{
		Amazon: `{"__type":"InvalidSignatureException","message":"Signature expired: 20150830T123600Z is now earlier than 20150830T124500Z"}`,
		Google: `{"error":"invalid_grant","error_description":"Invalid JWT: Token must be a short-lived token (60 minutes) and in a reasonable timeframe."}`,
	} {
		standIn(t, func(w http.ResponseWriter, _ said) { reply(w, 400, body) })
		c := all[kind].c
		c.Kind = kind
		if _, err := c.Read(t.Context(), "blog"); !errors.Is(err, ErrClock) {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestNoText(t *testing.T) {
	all := stores(t)
	for kind, body := range map[string]string{Amazon: `{"SecretBinary":"AAEC"}`, Google: `{"payload":{"data":"/w=="}}`} {
		s := all[kind]
		standIn(t, func(w http.ResponseWriter, r said) {
			if s.pass == nil || !s.pass(w, r) {
				reply(w, 200, body)
			}
		})
		s.c.Kind = kind
		if _, err := s.c.Read(t.Context(), "blog"); !errors.Is(err, ErrUnfit) {
			t.Errorf("%s: %v", kind, err)
		}
	}
	// Infisical says so when somebody may see that a secret is there, but not its value.
	s := all[Infisical]
	s.c.Kind = Infisical
	standIn(t, func(w http.ResponseWriter, r said) {
		if !s.pass(w, r) {
			reply(w, 200, `{"secret":{"secretValue":"<hidden>","secretValueHidden":true}}`)
		}
	})
	if _, err := s.c.Read(t.Context(), "blog"); !errors.Is(err, ErrRights) {
		t.Error(err)
	}
}

func TestHiddenAddress(t *testing.T) {
	c := Client{Kind: Infisical, Address: "https://169.254.169.254", Project: "p", Environment: "prod", ID: "id", Token: goodKey}
	if _, err := c.Look(t.Context()); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Error(err)
	}
}

func TestClean(t *testing.T) {
	file := googleFile(t)
	for name, c := range map[string]struct {
		in   Client
		want Client
		err  error
	}{
		"vault":         {Client{Kind: HashiCorp, Address: "https://v.example.com/v1/", Namespace: "/a/", Region: "x", Token: " t "}, Client{Kind: HashiCorp, Address: "https://v.example.com", Namespace: "a", Token: "t"}, nil},
		"amazon":        {Client{Kind: Amazon, Region: " EU-central-1", ID: "AKIDEXAMPLE1234567", Address: "https://x"}, Client{Kind: Amazon, Region: "eu-central-1", ID: "AKIDEXAMPLE1234567"}, nil},
		"a host inside": {Client{Kind: Amazon, Region: "x.example.com/", ID: "AKIDEXAMPLE1234567"}, Client{}, Wrong("region")},
		"china":         {Client{Kind: Amazon, Region: "cn-north-1", ID: "AKIDEXAMPLE1234567"}, Client{}, Wrong("region")},
		"infisical":     {Client{Kind: Infisical, Address: "https://app.infisical.com/api/", Project: "p", Environment: "prod", ID: "i"}, Client{Kind: Infisical, Address: "https://app.infisical.com", Project: "p", Environment: "prod", ID: "i"}, nil},
		"unencrypted":   {Client{Kind: Infisical, Address: "http://app.infisical.com", Project: "p", Environment: "prod", ID: "i"}, Client{}, ErrPlain},
		"no project":    {Client{Kind: Infisical, Address: "https://app.infisical.com", Environment: "prod", ID: "i"}, Client{}, Wrong("project")},
		"google":        {Client{Kind: Google, Token: file}, Client{Kind: Google, Token: file}, nil},
		"no key file":   {Client{Kind: Google, Token: "{}"}, Client{}, Wrong("token")},
		"azure":         {Client{Kind: Azure, Address: "HTTPS://My-Company.vault.azure.net/", Tenant: "example.com", ID: "i"}, Client{Kind: Azure, Address: "https://my-company.vault.azure.net", Tenant: "example.com", ID: "i"}, nil},
		"azure's name":  {Client{Kind: Azure, Address: "my-company", Tenant: "t", ID: "i"}, Client{Kind: Azure, Address: "https://my-company.vault.azure.net", Tenant: "t", ID: "i"}, nil},
		"not azure":     {Client{Kind: Azure, Address: "https://vault.example.com", Tenant: "t", ID: "i"}, Client{}, ErrAddress},
		"doppler":       {Client{Kind: Doppler, Token: "dp.st.x"}, Client{Kind: Doppler, Token: "dp.st.x"}, nil},
		"two lines":     {Client{Kind: Doppler, Token: "a\nb"}, Client{}, Wrong("token")},
		"unknown":       {Client{Kind: "other"}, Client{}, Wrong("kind")},
	} {
		got := c.in
		if err := got.Clean(); err != c.err || err == nil && got != c.want {
			t.Errorf("%s: %+v %v", name, got, err)
		}
	}
}

func TestSplitStores(t *testing.T) {
	for in, want := range map[[2]string][2]string{
		{Amazon, "prod/blog#password"}: {"prod/blog", "password"},
		{Amazon, " prod/blog "}:        {"prod/blog", ""},
		{Amazon, "arn:aws:secretsmanager:eu-central-1:1:secret:blog-AbCdEf"}: {"arn:aws:secretsmanager:eu-central-1:1:secret:blog-AbCdEf", ""},
		{Amazon, "blog#"}:          {},
		{Amazon, ""}:               {},
		{Google, "blog"}:           {"blog", ""},
		{Google, "../blog"}:        {},
		{Azure, "blog#a"}:          {"blog", "a"},
		{Azure, "blog/x?y"}:        {},
		{Doppler, "SMTP_PASS"}:     {"SMTP_PASS", ""},
		{Doppler, "A,B"}:           {},
		{Infisical, "/web/MAIL#a"}: {"web/MAIL", "a"},
		{Infisical, "web/../MAIL"}: {},
		{HashiCorp, "secret/blog"}: {},
		{HashiCorp, "secret/b#x"}:  {"secret/b", "x"},
	} {
		c := Client{Kind: in[0]}
		path, field, err := c.Split(in[1])
		if path != want[0] || field != want[1] || (err == nil) != (want[0] != "") {
			t.Errorf("%v: %q %q %v", in, path, field, err)
		}
	}
}
