package drain

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
)

// line is something an app wrote.
type line struct {
	at      time.Time
	app     string // its short name, as in its address
	service string // of an app with several containers
	text    string
}

// The kinds of places logs can go to.
const (
	kindHTTP   = "http" // a list of JSON objects, understood by most log services
	kindLoki   = "loki"
	kindSyslog = "syslog" // RFC 5424
)

const (
	sendTime    = 20 * time.Second
	datagramMax = 1400 // a larger one is often lost on the way
	lokiPush    = "/loki/api/v1/push"
)

// refused is an answer that will not change when the same lines are sent again.
type refused struct{ err error }

func (r refused) Error() string { return r.err.Error() }
func (r refused) Unwrap() error { return r.err }

var (
	errAddress = core.Bad("address", "bad_address", core.T(
		"Type a full address, for example https://logs.example.com/ingest, or tls://logs.example.com:6514 for syslog.",
		"Adresin tamamını yazın, örneğin https://logs.example.com/ingest, syslog için ise tls://logs.example.com:6514."))
	errKind = core.Bad("kind", "bad_choice", core.T("Please choose one of the options.", "Lütfen seçeneklerden birini seçin."))
)

// cleanAddress brings an address into the form the sender of that kind needs.
func cleanAddress(kind, in string) (string, error) {
	in = strings.TrimSpace(in)
	if len(in) > 1000 {
		return "", errAddress
	}
	u, err := url.Parse(in)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return "", errAddress
	}
	u.Scheme = strings.ToLower(u.Scheme)
	switch kind {
	case kindHTTP, kindLoki:
		if u.Scheme != "http" && u.Scheme != "https" {
			return "", errAddress
		}
		if kind == kindLoki && strings.Trim(u.Path, "/") == "" {
			u.Path = lokiPush
		}
	case kindSyslog:
		if u.Scheme != "tcp" && u.Scheme != "tls" && u.Scheme != "udp" || u.Port() == "" || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" {
			return "", errAddress
		}
		u.Path = ""
	default:
		return "", errKind
	}
	return u.String(), nil
}

// sender takes lines to one place.
type sender struct {
	http *http.Client
	dial net.Dialer
	tls  *tls.Config // nil = the usual one
	host string      // the name of this machine
}

func newSender() *sender {
	s := &sender{dial: net.Dialer{Timeout: 10 * time.Second, Control: httpx.NotHidden}}
	s.http = &http.Client{
		Transport:     &http.Transport{DialContext: s.dial.DialContext, TLSHandshakeTimeout: 10 * time.Second, IdleConnTimeout: time.Minute, MaxResponseHeaderBytes: 64 << 10, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, // the secret is for this address only
	}
	if s.host, _ = os.Hostname(); s.host == "" {
		s.host = "gocker"
	}
	return s
}

func (s *sender) send(ctx context.Context, t target, lines []line) error {
	ctx, cancel := context.WithTimeout(ctx, sendTime)
	defer cancel()
	switch t.Kind {
	case kindHTTP:
		return s.post(ctx, t, asJSON(s.host, lines))
	case kindLoki:
		return s.post(ctx, t, asLoki(s.host, lines))
	}
	return s.syslog(ctx, t.Address, lines)
}

func asJSON(host string, lines []line) any {
	type entry struct {
		Time    string `json:"dt"`
		Host    string `json:"host"`
		App     string `json:"app"`
		Service string `json:"service,omitempty"`
		Message string `json:"message"`
	}
	out := make([]entry, len(lines))
	for i, l := range lines {
		out[i] = entry{l.at.UTC().Format(time.RFC3339Nano), host, l.app, l.service, l.text}
	}
	return out
}

func asLoki(host string, lines []line) any {
	type stream struct {
		Stream map[string]string `json:"stream"`
		Values [][2]string       `json:"values"`
	}
	var order []string
	by := map[string]*stream{}
	for _, l := range lines {
		key := l.app + "\x00" + l.service
		if by[key] == nil {
			labels := map[string]string{"source": "gocker", "host": host, "app": l.app}
			if l.service != "" {
				labels["service"] = l.service
			}
			by[key], order = &stream{Stream: labels}, append(order, key)
		}
		by[key].Values = append(by[key].Values, [2]string{strconv.FormatInt(l.at.UnixNano(), 10), l.text})
	}
	out := struct {
		Streams []*stream `json:"streams"`
	}{}
	for _, key := range order {
		out.Streams = append(out.Streams, by[key])
	}
	return out
}

func (s *sender) post(ctx context.Context, t target, body any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return refused{err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.Address, bytes.NewReader(raw))
	if err != nil {
		return refused{err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "gocker")
	if t.secret != "" {
		if user, pass, ok := strings.Cut(t.secret, ":"); ok && !strings.Contains(t.secret, " ") {
			req.SetBasicAuth(user, pass)
		} else if strings.Contains(t.secret, " ") {
			req.Header.Set("Authorization", t.secret)
		} else {
			req.Header.Set("Authorization", "Bearer "+t.secret)
		}
	}
	res, err := s.http.Do(req)
	if err != nil {
		var u *url.Error
		if e, ok := err.(*url.Error); ok { //nolint:errorlint // Do returns nothing else
			u = e
			err = u.Err // without the address: it can hold a key
		}
		return err
	}
	defer res.Body.Close()
	said, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	if res.StatusCode < 300 {
		return nil
	}
	err = fmt.Errorf("%s %s", res.Status, strings.Join(strings.Fields(strings.ToValidUTF8(string(said), "")), " "))
	switch res.StatusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return refused{err}
	}
	return err
}

func (s *sender) syslog(ctx context.Context, address string, lines []line) error {
	u, err := url.Parse(address)
	if err != nil {
		return refused{err}
	}
	network := "tcp"
	if u.Scheme == "udp" {
		network = "udp"
	}
	c, err := s.dial.DialContext(ctx, network, u.Host)
	if err != nil {
		return err
	}
	defer c.Close()
	if end, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(end)
	}
	if u.Scheme == "tls" {
		cfg := s.tls.Clone()
		if cfg == nil {
			cfg = &tls.Config{}
		}
		cfg.ServerName = u.Hostname()
		c = tls.Client(c, cfg)
	}
	var all bytes.Buffer
	for _, l := range lines {
		m := s.message(l)
		if network == "udp" {
			if _, err := io.WriteString(c, strings.ToValidUTF8(m[:min(len(m), datagramMax)], "")); err != nil {
				return err
			}
			continue
		}
		fmt.Fprintf(&all, "%d %s", len(m), m) // the length in front ends every guess about where a message stops
	}
	if network == "udp" {
		return nil
	}
	_, err = c.Write(all.Bytes())
	return err
}

func (s *sender) message(l line) string {
	proc := "-"
	if l.service != "" {
		proc = word(l.service, 128)
	}
	return "<14>1 " + l.at.UTC().Format("2006-01-02T15:04:05.000000Z07:00") + " " + word(s.host, 255) + " " + word(l.app, 48) + " " + proc + " - - " + l.text
}

// word makes a part of the head of a message: visible ASCII without spaces.
func word(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return '_'
		}
		return r
	}, s)
	if s == "" {
		return "-"
	}
	return s[:min(len(s), limit)]
}
