package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	osvAddress  = "https://api.osv.dev" // https://google.github.io/osv.dev/api/
	batchSize   = 1000                  // the most the service takes at once
	batchBody   = 16 << 20
	vulnBody    = 8 << 20
	maxRounds   = 50   // pages of one batch
	maxVulns    = 5000 // different problems in one scan
	maxCached   = 4000
	osvParallel = 4
)

// osvClient asks osv.dev which packages have known vulnerabilities. It sends ecosystem, name and version, nothing else.
type osvClient struct {
	base string
	http *http.Client
	wait time.Duration // before the second try

	mu    sync.Mutex
	cache map[string]*advisory
	order []string // oldest first
}

func newOSV(base string) *osvClient {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost, t.IdleConnTimeout = osvParallel, 30*time.Second
	return &osvClient{
		base: base, wait: time.Second, cache: map[string]*advisory{},
		http: &http.Client{
			Transport: t, Timeout: 20 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// answers is what osv.dev said about a list of packages.
type answers struct {
	vulns  map[pkgID][]*advisory
	missed int // packages without a complete answer
}

type osvPackage struct {
	Name      string `json:"name"`
	Ecosystem string `json:"ecosystem"`
}

type osvQuery struct {
	Package osvPackage `json:"package"`
	Version string     `json:"version"`
	Token   string     `json:"page_token,omitempty"`
}

type vulnRef struct {
	ID       string `json:"id"`
	Modified string `json:"modified"`
}

var (
	errMissing = errors.New("osv: no such entry")
	vulnID     = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,99}$`)
)

// lookup asks about every package once. Its error is only ever the end of ctx: when the service cannot be
// reached, the packages it said nothing about are counted instead.
func (c *osvClient) lookup(ctx context.Context, pkgs []pkg) (answers, error) {
	defer c.http.CloseIdleConnections()
	var ids []pkgID
	asked := map[pkgID]bool{}
	for _, p := range pkgs {
		if !asked[p.id()] {
			asked[p.id()] = true
			ids = append(ids, p.id())
		}
	}
	refs, missing := map[pkgID][]string{}, map[pkgID]bool{}
	modified := map[string]string{}
	var failure error
	for part := range slices.Chunk(ids, batchSize) {
		if failure == nil {
			failure = c.batch(ctx, part, func(id pkgID, v vulnRef) {
				if !vulnID.MatchString(v.ID) {
					return
				}
				if _, known := modified[v.ID]; !known && len(modified) >= maxVulns {
					missing[id] = true
					return
				}
				modified[v.ID] = v.Modified
				refs[id] = append(refs[id], v.ID)
			})
		}
		if failure != nil {
			for _, id := range part {
				missing[id] = true
			}
		}
	}
	found, err := c.details(ctx, modified)
	if ctx.Err() != nil {
		return answers{}, ctx.Err()
	}
	if failure = errors.Join(failure, err); failure != nil {
		slog.Warn("osv.dev did not answer completely", "err", failure)
	}
	a := answers{vulns: map[pkgID][]*advisory{}}
	for id, list := range refs {
		for _, v := range list {
			switch adv, ok := found[v]; {
			case !ok:
				missing[id] = true
			case adv != nil && !adv.withdrawn:
				a.vulns[id] = append(a.vulns[id], adv)
			}
		}
	}
	a.missed = len(missing)
	return a, nil
}

// batch asks about at most batchSize packages and follows the page tokens of long answers.
func (c *osvClient) batch(ctx context.Context, ids []pkgID, found func(pkgID, vulnRef)) error {
	type open struct {
		id    pkgID
		token string
	}
	todo := make([]open, len(ids))
	for i, id := range ids {
		todo[i].id = id
	}
	for range maxRounds {
		q := struct {
			Queries []osvQuery `json:"queries"`
		}{make([]osvQuery, len(todo))}
		for i, t := range todo {
			q.Queries[i] = osvQuery{osvPackage{t.id.name, t.id.eco}, t.id.version, t.token}
		}
		body, err := json.Marshal(q)
		if err != nil {
			return err
		}
		var a struct {
			Results []struct {
				Vulns []vulnRef `json:"vulns"`
				Next  string    `json:"next_page_token"`
			} `json:"results"`
		}
		if err := c.call(ctx, http.MethodPost, "/v1/querybatch", body, batchBody, &a); err != nil {
			return err
		}
		if len(a.Results) != len(todo) {
			return fmt.Errorf("osv: %d answers to %d questions", len(a.Results), len(todo))
		}
		var next []open
		for i, r := range a.Results {
			for _, v := range r.Vulns {
				found(todo[i].id, v)
			}
			if r.Next != "" {
				next = append(next, open{todo[i].id, r.Next})
			}
		}
		if todo = next; len(todo) == 0 {
			return nil
		}
	}
	return errors.New("osv: too many pages")
}

// details gets the entries that are not in memory yet, a few at a time. After the first failure it stops
// asking. An entry the service no longer knows is there with the value nil.
func (c *osvClient) details(ctx context.Context, modified map[string]string) (map[string]*advisory, error) {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	out := map[string]*advisory{}
	var todo []string
	c.mu.Lock()
	for id, at := range modified {
		if a := c.cache[id]; a != nil && a.modified == at {
			out[id] = a
		} else {
			todo = append(todo, id)
		}
	}
	c.mu.Unlock()
	slices.Sort(todo)
	ids := make(chan string)
	var wg sync.WaitGroup
	var mu sync.Mutex
	for range min(osvParallel, len(todo)) {
		wg.Go(func() {
			for id := range ids {
				a, err := c.detail(ctx, id, modified[id])
				if err != nil && !errors.Is(err, errMissing) {
					stop(err)
					continue
				}
				mu.Lock()
				out[id] = a
				mu.Unlock()
			}
		})
	}
	for _, id := range todo {
		select {
		case ids <- id:
			continue
		case <-ctx.Done():
		}
		break
	}
	close(ids)
	wg.Wait()
	return out, context.Cause(ctx)
}

func (c *osvClient) detail(ctx context.Context, id, modified string) (*advisory, error) {
	var v osvEntry
	if err := c.call(ctx, http.MethodGet, "/v1/vulns/"+url.PathEscape(id), nil, vulnBody, &v); err != nil {
		return nil, err
	}
	if v.ID != id {
		return nil, fmt.Errorf("osv: asked for %s and got something else", id)
	}
	a := v.shorten(modified)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache[id] == nil {
		if len(c.order) >= maxCached {
			delete(c.cache, c.order[0])
			c.order = slices.Delete(c.order, 0, 1)
		}
		c.order = append(c.order, id)
	}
	c.cache[id] = a
	return a, nil
}

// call sends one request and tries once more when the service was busy or the line broke.
func (c *osvClient) call(ctx context.Context, method, path string, body []byte, limit int64, into any) error {
	for try := 0; ; try++ {
		again, err := c.once(ctx, method, path, body, limit, into)
		if err == nil || !again || try == 1 {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(c.wait):
		}
	}
}

func (c *osvClient) once(ctx context.Context, method, path string, body []byte, limit int64, into any) (again bool, err error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("User-Agent", "gocker")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return true, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound && method == http.MethodGet:
		return false, errMissing
	case res.StatusCode != http.StatusOK:
		return res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500, fmt.Errorf("osv: status %d for %s", res.StatusCode, strings.SplitN(path, "/", 4)[2])
	}
	in := &io.LimitedReader{R: res.Body, N: limit}
	if err := json.NewDecoder(in).Decode(into); err != nil {
		return in.N > 0, fmt.Errorf("osv: %w", err)
	}
	return false, nil
}
