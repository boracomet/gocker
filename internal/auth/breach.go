package auth

import (
	"bufio"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

// maxRange bounds the answer we read. A padded answer has about 1000 lines of 40 bytes.
const maxRange = 256 << 10

// breachChecker asks haveibeenpwned.com whether a password is part of a known leak.
// Only the first 5 characters of its SHA-1 leave this machine; the service cannot tell which password was meant.
type breachChecker struct {
	client *http.Client
	base   string
}

func newBreachChecker() *breachChecker {
	return &breachChecker{
		base: "https://api.pwnedpasswords.com",
		client: &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// leaked answers whether the password was found, and whether it could be checked at all.
func (b *breachChecker) leaked(ctx context.Context, password string) (found, checked bool) {
	found, err := b.lookup(ctx, password)
	if err != nil {
		slog.Info("password not compared with known leaks", "err", err)
		return false, false
	}
	return found, true
}

func (b *breachChecker) lookup(ctx context.Context, password string) (bool, error) {
	sum := sha1.Sum([]byte(password))
	hash := strings.ToUpper(hex.EncodeToString(sum[:]))
	// The error of a failed request would contain the prefix, so it is replaced below.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base+"/range/"+hash[:5], nil)
	if err != nil {
		return false, errors.New("bad address")
	}
	req.Header.Set("Add-Padding", "true")
	req.Header.Set("User-Agent", "gocker")
	res, err := b.client.Do(req)
	if err != nil {
		return false, errors.New("the service did not answer")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return false, errors.New("the service answered " + res.Status)
	}
	body := &io.LimitedReader{R: res.Body, N: maxRange}
	lines := bufio.NewScanner(body)
	for lines.Scan() {
		suffix, count, _ := strings.Cut(strings.TrimSpace(lines.Text()), ":")
		// Lines with a count of 0 are padding.
		if strings.EqualFold(suffix, hash[5:]) && count != "0" {
			return true, nil
		}
	}
	if lines.Err() != nil || body.N <= 0 {
		return false, errors.New("the answer was cut off")
	}
	return false, nil
}
