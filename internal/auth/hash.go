package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/boracomet/gocker/internal/core"
)

// maxPassword bounds the work and memory one password can cost, in bytes.
const maxPassword = 256

// argonParams are the argon2id costs. The current ones follow OWASP's advice for small machines.
type argonParams struct {
	memory, time uint32
	threads      uint8
}

var currentParams = argonParams{memory: 19 * 1024, time: 2, threads: 1}

const (
	saltLen = 16
	keyLen  = 32
)

// hasher runs at most two password hashes at a time, so many sign-ins at once cannot use up the memory.
type hasher struct {
	slots chan struct{}
	wait  time.Duration
}

func newHasher() *hasher { return &hasher{slots: make(chan struct{}, 2), wait: 10 * time.Second} }

func (h *hasher) acquire(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, h.wait)
	defer cancel()
	select {
	case h.slots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return core.ErrTooMany.With(ctx.Err())
	}
}

// hash returns a PHC string: $argon2id$v=19$m=19456,t=2,p=1$salt$key
func (h *hasher) hash(ctx context.Context, password string) (string, error) {
	if len(password) > maxPassword {
		return "", errors.New("password too long to hash")
	}
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer func() { <-h.slots }()
	salt := make([]byte, saltLen)
	_, _ = rand.Read(salt)
	p := currentParams
	return encodePHC(p, salt, argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, keyLen)), nil
}

// verify compares a password with a stored hash. stale means the hash was made with other costs than today's.
// Somebody who came through the sign-in provider may have no password; then none is right.
func (h *hasher) verify(ctx context.Context, password, phc string) (ok, stale bool, err error) {
	if phc == "" {
		return false, false, h.waste(ctx, password)
	}
	p, salt, key, err := parsePHC(phc)
	if err != nil {
		return false, false, err
	}
	tooLong := len(password) > maxPassword
	if tooLong {
		password = password[:maxPassword]
	}
	if err := h.acquire(ctx); err != nil {
		return false, false, err
	}
	defer func() { <-h.slots }()
	got := argon2.IDKey([]byte(password), salt, p.time, p.memory, p.threads, uint32(len(key)))
	return subtle.ConstantTimeCompare(got, key) == 1 && !tooLong, p != currentParams, nil
}

// waste costs as much time as verify. It is used for unknown addresses, so the answer does not come faster for them.
func (h *hasher) waste(ctx context.Context, password string) error {
	b := make([]byte, saltLen+keyLen)
	_, _ = rand.Read(b)
	_, _, err := h.verify(ctx, password, encodePHC(currentParams, b[:saltLen], b[saltLen:]))
	return err
}

func encodePHC(p argonParams, salt, key []byte) string {
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, p.memory, p.time, p.threads, b64.EncodeToString(salt), b64.EncodeToString(key))
}

var errPHC = errors.New("stored password hash is damaged")

func parsePHC(s string) (p argonParams, salt, key []byte, err error) {
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return p, nil, nil, errPHC
	}
	if n, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.time, &p.threads); n != 3 || err != nil {
		return p, nil, nil, errPHC
	}
	// A damaged row must not make us allocate gigabytes.
	if p.memory < 8 || p.memory > 256*1024 || p.time < 1 || p.time > 10 || p.threads < 1 || p.threads > 8 {
		return p, nil, nil, errPHC
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	key, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(salt) < 8 || len(salt) > 64 || len(key) < 16 || len(key) > 64 {
		return p, nil, nil, errPHC
	}
	return p, salt, key, nil
}

// hashToken is how random tokens are stored. They have 256 random bits, so a fast hash is enough.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
