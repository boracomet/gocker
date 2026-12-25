// Package cloudflare makes names at Cloudflare lead to Gocker: with ordinary DNS records, or through a permanent tunnel
// when the machine cannot be reached from outside. It also proves to the certificate authority that a name is ours.
package cloudflare

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

const endpoint = "https://api.cloudflare.com/client/v4"

// client speaks to the API with one token.
type client struct {
	base  string
	token string
	http  *http.Client
}

// apiError is a refusal of the API.
type apiError struct {
	Status int
	Codes  []int
	Text   string
}

func (e *apiError) Error() string { return fmt.Sprintf("cloudflare: status %d: %s", e.Status, e.Text) }

var (
	errToken = core.Bad("token", "bad_token", core.T(
		"Cloudflare does not accept this token. Copy it again, or make a new one.",
		"Cloudflare bu anahtarı kabul etmiyor. Yeniden kopyalayın ya da yeni bir tane oluşturun."))
	errRights = core.Conflict("token_rights", core.T(
		"The token for Cloudflare may not do this. Make a new one with the three permissions shown under Settings → Cloudflare.",
		"Cloudflare anahtarının buna izni yok. Ayarlar → Cloudflare bölümünde gösterilen üç izinle yeni bir tane oluşturun."))
	errAway = core.Unavailable("cloudflare_away", core.T(
		"Cloudflare does not answer right now. Please try again in a moment.",
		"Cloudflare şu anda yanıt vermiyor. Lütfen birazdan tekrar deneyin."))
)

// call sends one request. The token is only ever part of the header, never of an error.
func (c *client) call(ctx context.Context, method, path string, q url.Values, in, out any) (pages int, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(raw)
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "gocker")
	res, err := c.http.Do(req)
	if err != nil {
		return 0, errAway.With(err)
	}
	defer res.Body.Close()
	var answer struct {
		Success bool
		Errors  []struct {
			Code    int
			Message string
		}
		Result     json.RawMessage
		ResultInfo struct {
			TotalPages int `json:"total_pages"`
		} `json:"result_info"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err == nil {
		err = json.Unmarshal(raw, &answer)
	}
	if err != nil {
		return 0, errAway.With(fmt.Errorf("status %d: %w", res.StatusCode, err))
	}
	if !answer.Success || res.StatusCode >= 400 {
		e := &apiError{Status: res.StatusCode}
		var texts []string
		for _, x := range answer.Errors {
			e.Codes, texts = append(e.Codes, x.Code), append(texts, strconv.Itoa(x.Code)+" "+x.Message)
		}
		e.Text = strings.Join(texts, "; ")
		if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
			return 0, errAway.With(e)
		}
		if res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized {
			return 0, errRights.With(e)
		}
		return 0, e
	}
	if out != nil {
		err = json.Unmarshal(answer.Result, out)
	}
	return answer.ResultInfo.TotalPages, err
}

func isStatus(err error, status int) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == status
}

// zone is a domain in the account.
type zone struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Servers []string `json:"name_servers"`
	Account struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"account"`
}

func (c *client) zones(ctx context.Context) ([]zone, error) {
	out := []zone{}
	for page := 1; page <= 40; page++ {
		var some []zone
		pages, err := c.call(ctx, http.MethodGet, "/zones", url.Values{"per_page": {"50"}, "page": {strconv.Itoa(page)}, "status": {"active"}}, nil, &some)
		if err != nil {
			return nil, err
		}
		out = append(out, some...)
		if page >= pages {
			break
		}
	}
	return out, nil
}

// record is one entry of a zone.
type record struct {
	ID      string `json:"id,omitempty"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"` // seconds, 1 = Cloudflare decides
	Proxied bool   `json:"proxied"`
	Comment string `json:"comment"`
}

func (c *client) records(ctx context.Context, zone, host string) ([]record, error) {
	var all, out []record
	if _, err := c.call(ctx, http.MethodGet, "/zones/"+zone+"/dns_records", url.Values{"name": {host}, "per_page": {"100"}}, nil, &all); err != nil {
		return nil, err
	}
	for _, r := range all {
		if strings.EqualFold(r.Name, host) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (c *client) addRecord(ctx context.Context, zone string, r record) (id string, err error) {
	_, err = c.call(ctx, http.MethodPost, "/zones/"+zone+"/dns_records", nil, r, &r)
	return r.ID, err
}

// changeRecord turns a record into r in one step, so the name leads somewhere at every moment.
func (c *client) changeRecord(ctx context.Context, zone, id string, r record) error {
	_, err := c.call(ctx, http.MethodPut, "/zones/"+zone+"/dns_records/"+url.PathEscape(id), nil, r, nil)
	return err
}

func (c *client) dropRecord(ctx context.Context, zone, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/zones/"+zone+"/dns_records/"+url.PathEscape(id), nil, nil, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

func (c *client) addTunnel(ctx context.Context, account, name, secret string) (id string, err error) {
	var out struct {
		ID string `json:"id"`
	}
	_, err = c.call(ctx, http.MethodPost, "/accounts/"+account+"/cfd_tunnel", nil, map[string]string{"name": name, "config_src": "local", "tunnel_secret": secret}, &out)
	return out.ID, err
}

// hasTunnel asks whether a tunnel still exists: somebody may have deleted it at Cloudflare.
func (c *client) hasTunnel(ctx context.Context, account, id string) (bool, error) {
	var out struct {
		DeletedAt *string `json:"deleted_at"`
	}
	_, err := c.call(ctx, http.MethodGet, "/accounts/"+account+"/cfd_tunnel/"+url.PathEscape(id), nil, nil, &out)
	if isStatus(err, http.StatusNotFound) {
		return false, nil
	}
	return err == nil && out.DeletedAt == nil, err
}

func (c *client) dropTunnel(ctx context.Context, account, id string) error {
	_, err := c.call(ctx, http.MethodDelete, "/accounts/"+account+"/cfd_tunnel/"+url.PathEscape(id), nil, nil, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}
