package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	newestAPI = "1.47" // what this client was written against
	oldestAPI = "1.40" // Docker 19.03 and Podman 3

	probeTime    = 3 * time.Second
	quickTime    = time.Minute     // for an answer to a question
	oneLook      = 5 * time.Second // for one container among many
	slowTime     = 5 * time.Minute // for work like starting or deleting; a slow disk needs its time
	maxReply     = 16 << 20        // largest JSON answer that is read
	maxErrorBody = 64 << 10
)

// engine talks to one container engine over the Docker Engine API (https://docs.docker.com/reference/api/engine/).
type engine struct {
	http    *http.Client
	host    string // as in DOCKER_HOST
	api     string // chosen API version, e.g. "1.47"
	podman  bool
	desktop bool   // Docker Desktop
	version string // of the engine, for people
	dial    func(ctx context.Context) (net.Conn, error)
	down    func() // called when the engine cannot be reached any more

	quick, slow time.Duration

	mute *sync.Map // containers that did not tell their state the last time, so that the log says it once
}

// dialError means that the engine cannot be reached. The systems' own errors for that are too different:
// a missing Windows pipe is a path error.
type dialError struct{ err error }

func (e *dialError) Error() string { return "cannot reach the engine: " + e.err.Error() }
func (e *dialError) Unwrap() error { return e.err }

// errSilent: the engine took a request and never answered.
var errSilent = errors.New("the engine does not answer")

// apiError is an answer with a status of 400 or more.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string { return fmt.Sprintf("engine answered %d: %s", e.Status, e.Message) }

func hasStatus(err error, status int) bool {
	var e *apiError
	return errors.As(err, &e) && e.Status == status
}

// parseHost splits a DOCKER_HOST value. Only engines on this machine are usable, because apps
// publish their ports on its loopback address.
func parseHost(host string) (network, addr string, err error) {
	switch scheme, rest, _ := strings.Cut(host, "://"); scheme {
	case "unix":
		if rest != "" {
			return "unix", rest, nil
		}
	case "npipe":
		if rest != "" {
			return "npipe", strings.ReplaceAll(rest, "/", `\`), nil
		}
	case "tcp", "http":
		h, port, err := net.SplitHostPort(strings.TrimSuffix(rest, "/"))
		if err != nil {
			break
		}
		if ip := net.ParseIP(h); port != "" && (h == "localhost" || (ip != nil && ip.IsLoopback())) {
			return "tcp", net.JoinHostPort(h, port), nil
		}
	}
	return "", "", errRemoteEngine
}

var errRemoteEngine = errors.New("not an engine on this machine")

func newEngine(host string) (*engine, error) {
	network, addr, err := parseHost(host)
	if err != nil {
		return nil, err
	}
	dial := func(ctx context.Context) (c net.Conn, err error) {
		if network == "npipe" {
			c, err = dialPipe(ctx, addr)
		} else {
			c, err = (&net.Dialer{Timeout: probeTime}).DialContext(ctx, network, addr)
		}
		if err != nil {
			return nil, &dialError{err}
		}
		return c, nil
	}
	return engineOver(host, dial), nil
}

// farHost stands for an engine on another machine. The docker command cannot use it; see bridge.
const farHost = "far"

// engineOver talks to an engine through connections that somebody else makes.
func engineOver(host string, open func(ctx context.Context) (net.Conn, error)) *engine {
	dial := func(ctx context.Context) (net.Conn, error) {
		c, err := open(ctx)
		var known *dialError
		if err != nil && !errors.As(err, &known) {
			err = &dialError{err}
		}
		return c, err
	}
	return &engine{host: host, quick: quickTime, slow: slowTime, mute: &sync.Map{}, dial: dial, http: &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }, DisableCompression: true, MaxIdleConns: 4, MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
		// The engine never redirects; following one could send data elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// probe asks the engine who it is and settles on an API version.
func (e *engine) probe(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, probeTime)
	defer cancel()
	var v struct {
		Version       string
		ApiVersion    string
		MinAPIVersion string
		Os            string
		Platform      struct{ Name string }
		Components    []struct{ Name, Version string }
	}
	if err := e.call(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		return err
	}
	for _, c := range v.Components {
		if strings.Contains(strings.ToLower(c.Name), "podman") {
			e.podman = true
		}
	}
	e.desktop = strings.HasPrefix(v.Platform.Name, "Docker Desktop")
	e.version = v.Version
	if v.Os == "windows" {
		return errWindowsContainers
	}
	api, err := negotiate(v.ApiVersion, v.MinAPIVersion)
	e.api = api
	return err
}

var (
	errWindowsContainers = errors.New("the engine runs Windows containers")
	errOldEngine         = errors.New("the engine is too old")
)

// negotiate picks the newest API version both sides know.
func negotiate(server, serverMin string) (string, error) {
	if server == "" {
		return oldestAPI, nil
	}
	if olderAPI(server, oldestAPI) {
		return "", errOldEngine
	}
	v := newestAPI
	if olderAPI(server, v) {
		v = server
	}
	if serverMin != "" && olderAPI(v, serverMin) {
		v = serverMin // a future engine dropped our version; the calls we make have not changed in years
	}
	return v, nil
}

func olderAPI(a, b string) bool {
	an, bn := apiNumber(a), apiNumber(b)
	return an[0] < bn[0] || (an[0] == bn[0] && an[1] < bn[1])
}

func apiNumber(v string) (n [2]int) {
	major, minor, _ := strings.Cut(v, ".")
	n[0], _ = strconv.Atoi(major)
	n[1], _ = strconv.Atoi(minor)
	return n
}

// do sends one request. The caller closes the body. An answer of 400 or more becomes an *apiError.
func (e *engine) do(ctx context.Context, method, path string, q url.Values, body io.Reader, contentType string) (*http.Response, error) {
	return e.send(ctx, method, path, q, body, contentType, nil)
}

func (e *engine) send(ctx context.Context, method, path string, q url.Values, body io.Reader, contentType string, extra http.Header) (*http.Response, error) {
	if e.api != "" {
		path = "/v" + e.api + path
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://engine"+path, body)
	if err != nil {
		return nil, err
	}
	req.URL.RawQuery = q.Encode()
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	maps.Copy(req.Header, extra)
	res, err := e.http.Do(req)
	if err != nil {
		// url.Error repeats the address, and a build's address holds variables. Keep only the cause.
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		var dial *dialError
		if ctx.Err() == nil && errors.As(err, &dial) && e.down != nil {
			e.down()
		}
		return nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	if res.StatusCode < 400 {
		return res, nil
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, maxErrorBody))
	var m struct{ Message, Cause string }
	if json.Unmarshal(raw, &m) != nil || m.Message == "" {
		m.Message = strings.TrimSpace(string(raw))
	}
	return nil, &apiError{Status: res.StatusCode, Message: m.Message}
}

// call sends in as JSON (nil = no body) and reads a JSON answer into out (nil = ignored).
func (e *engine) call(ctx context.Context, method, path string, q url.Values, in, out any) error {
	limit := e.slow
	if method == http.MethodGet {
		limit = e.quick
	}
	return e.callWithin(ctx, limit, method, path, q, in, out)
}

// callWithin gives up with errSilent after limit. An engine can hang while its socket still takes requests.
func (e *engine) callWithin(ctx context.Context, limit time.Duration, method, path string, q url.Values, in, out any) error {
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	err := e.exchange(limited, method, path, q, in, out)
	if err != nil && ctx.Err() == nil && limited.Err() != nil {
		return fmt.Errorf("%s %s: %w", method, path, errSilent)
	}
	return err
}

func (e *engine) exchange(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var body io.Reader
	contentType := ""
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, contentType = bytes.NewReader(raw), "application/json"
	}
	res, err := e.do(ctx, method, path, q, body, contentType)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	limited := io.LimitReader(res.Body, maxReply)
	if out != nil && res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusNotModified {
		if err := json.NewDecoder(limited).Decode(out); err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
	}
	_, _ = io.Copy(io.Discard, limited) // read to the end, so the connection can be used again
	return nil
}

// message is one line of the progress that builds and downloads report.
type message struct {
	Stream      string `json:"stream"`
	Status      string `json:"status"`
	ID          string `json:"id"`
	Error       string `json:"error"`
	ErrorDetail struct {
		Message string `json:"message"`
	} `json:"errorDetail"`
}

func (m message) failure() string {
	if m.ErrorDetail.Message != "" {
		return m.ErrorDetail.Message
	}
	return m.Error
}

// progress writes a progress stream as plain lines. A failure inside the stream comes back as an *apiError.
func progress(r io.Reader, log io.Writer) error {
	lines := toLines(log)
	defer lines.Flush()
	d := json.NewDecoder(r)
	for {
		var m message
		if err := d.Decode(&m); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		if f := m.failure(); f != "" {
			_ = lines.Flush()
			_, _ = lines.Write([]byte(f + "\n"))
			return &apiError{Status: http.StatusInternalServerError, Message: f}
		}
		switch {
		case m.Stream != "":
			_, _ = lines.Write([]byte(m.Stream))
		case m.Status == "Downloading" || m.Status == "Extracting" || m.Status == "Waiting" || m.Status == "Verifying Checksum":
			// repeated many times a second for every layer
		case m.Status != "" && m.ID != "":
			_, _ = lines.Write([]byte(m.ID + ": " + m.Status + "\n"))
		case m.Status != "":
			_, _ = lines.Write([]byte(m.Status + "\n"))
		}
	}
}
