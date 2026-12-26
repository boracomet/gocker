// Package vault reads single values from the stores in which companies keep their secrets: HashiCorp Vault and OpenBao,
// which answer the same requests, and in stores.go those that are a service.
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/httpx"
)

const (
	askTime   = 10 * time.Second
	answerMax = 2 << 20
)

var (
	ErrDenied  = errors.New("the vault refuses this token") // or its right is missing: Vault does not say which
	ErrKey     = errors.New("the vault refuses this key")
	ErrRights  = errors.New("the key may not read this")
	ErrBusy    = errors.New("the vault was asked too often")
	ErrClock   = errors.New("the clock of this machine is wrong")
	ErrUnfit   = errors.New("not a text")
	ErrMissing = errors.New("nothing is there")
	ErrAddress = errors.New("not the address of a vault")
	ErrPlain   = errors.New("the token would travel unencrypted through the internet")
	ErrPlace   = errors.New("not a place in a vault")
)

// Client asks one vault with one key. It is for one task: what it gets for the key is not renewed.
type Client struct {
	Kind                         string // HashiCorp, or one of those in stores.go
	Address, Namespace           string
	Region                       string // Amazon
	ID                           string // what belongs to the key: the access key ID, or the client ID
	Project, Environment, Tenant string
	Token                        string // the secret part

	pass string // what the store gave out for the key
}

var client = &http.Client{
	Transport: &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second, Control: httpx.NotHidden}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // the token is for this address only
}

// CleanAddress brings the address of a vault into one form.
func CleanAddress(in string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(in))
	if err != nil || len(in) > 500 || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return "", ErrAddress
	}
	switch u.Scheme = strings.ToLower(u.Scheme); u.Scheme {
	case "https":
	case "http":
		if !nearby(u.Hostname()) {
			return "", ErrPlain
		}
	default:
		return "", ErrAddress
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1")
	return strings.TrimRight(u.String(), "/"), nil
}

// nearby reports whether a host is this machine or one in the own network.
func nearby(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsLoopback() || ip.IsPrivate()
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(host, ".") {
		return true // localhost, or a name only the own network knows
	}
	for _, end := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa"} {
		if strings.HasSuffix(host, end) {
			return true
		}
	}
	return false
}

// Split takes a place such as "secret/blog#password" apart.
func Split(place string) (path, field string, err error) {
	path, field, ok := strings.Cut(strings.TrimSpace(place), "#")
	path = strings.Trim(path, "/")
	if !ok || field == "" || len(place) > 500 || !strings.Contains(path, "/") {
		return "", "", ErrPlace
	}
	for part := range strings.SplitSeq(path, "/") {
		if part == "" || part == "." || part == ".." {
			return "", "", ErrPlace
		}
	}
	return path, field, nil
}

// readVault returns the fields at a path. The newer kind of store has "data" after its first part, which people leave out
// as the vault's own program does; the older kind, and a path written in full, is asked for as it stands.
func (c *Client) readVault(ctx context.Context, path string) (map[string]string, error) {
	first, rest, _ := strings.Cut(path, "/")
	var newer struct {
		Data struct {
			Data map[string]json.RawMessage `json:"data"`
		} `json:"data"`
	}
	err := c.call(ctx, http.MethodGet, first+"/data/"+rest, &newer)
	if err == nil && newer.Data.Data != nil {
		return texts(newer.Data.Data), nil
	}
	if err == nil {
		err = ErrMissing // an answer without a value
	}
	if !errors.Is(err, ErrDenied) && !errors.Is(err, ErrMissing) {
		return nil, err
	}
	var older struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if again := c.call(ctx, http.MethodGet, path, &older); again != nil {
		if errors.Is(again, ErrDenied) || errors.Is(again, ErrMissing) {
			return nil, err // the two differ only when the first place was the right one: a token is rarely for both
		}
		return nil, again
	}
	if inner, ok := older.Data["data"]; ok && older.Data["metadata"] != nil {
		older.Data = nil
		if err := json.Unmarshal(inner, &older.Data); err != nil {
			return nil, ErrMissing
		}
	}
	if len(older.Data) == 0 {
		return nil, ErrMissing // also a version that was deleted
	}
	return texts(older.Data), nil
}

func texts(in map[string]json.RawMessage) map[string]string {
	out := make(map[string]string, len(in))
	for k, raw := range in {
		var s string
		if string(raw) == "null" {
			continue
		}
		if json.Unmarshal(raw, &s) != nil {
			s = string(raw) // a number, true, or something larger
		}
		out[k] = s
	}
	return out
}

// Life is how long a token lasts.
type Life struct {
	Left      time.Duration // 0 = without end
	Renewable bool
}

func (c *Client) lookVault(ctx context.Context) (Life, error) {
	var out struct {
		Data *struct {
			TTL       int64 `json:"ttl"`
			Renewable bool  `json:"renewable"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "auth/token/lookup-self", &out); err != nil {
		return Life{}, err
	}
	if out.Data == nil {
		return Life{}, ErrAddress // something else answers there
	}
	return Life{time.Duration(out.Data.TTL) * time.Second, out.Data.Renewable}, nil
}

// Renew makes the token last longer.
func (c *Client) Renew(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "auth/token/renew-self", nil)
}

func (c *Client) call(ctx context.Context, method, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	parts := strings.Split(path, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Address+"/v1/"+strings.Join(parts, "/"), nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Vault-Token", c.Token)
	req.Header.Set("X-Vault-Request", "true")
	if c.Namespace != "" {
		req.Header.Set("X-Vault-Namespace", c.Namespace)
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, answerMax))
	switch {
	case err != nil:
		return err
	case res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized:
		return ErrDenied
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusMethodNotAllowed:
		return ErrMissing // the last two: that part of the vault knows no such path
	case res.StatusCode >= 300:
		return fmt.Errorf("the vault answered %d", res.StatusCode) // 503: it is sealed
	case out == nil:
		return nil
	}
	if json.Unmarshal(raw, out) != nil {
		return ErrAddress
	}
	return nil
}
