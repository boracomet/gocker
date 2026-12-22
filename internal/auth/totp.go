package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"

	"rsc.io/qr"

	"github.com/boracomet/gocker/internal/core"
)

const (
	totpPeriod    = 30 // seconds
	recoveryCount = 10
)

var totpEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

func newTOTPSecret() string {
	b := make([]byte, sha1.Size)
	_, _ = rand.Read(b)
	return totpEncoding.EncodeToString(b)
}

// totpAt is the 6-digit code of RFC 6238 (RFC 4226 with a time counter) for one time step.
func totpAt(key []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	at := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[at:at+4])&0x7fffffff)%1_000_000)
}

// matchTOTP finds the time step a code belongs to, one step early or late included.
// The caller must still make sure that the step was not used before.
func matchTOTP(secret, code string, now time.Time) (step int64, ok bool) {
	key, err := totpEncoding.DecodeString(secret)
	if err != nil || len(key) == 0 || len(code) != 6 {
		return 0, false
	}
	current := now.Unix() / totpPeriod
	for s := current - 1; s <= current+1; s++ {
		if subtle.ConstantTimeCompare([]byte(totpAt(key, s)), []byte(code)) == 1 {
			step, ok = s, true
		}
	}
	return step, ok
}

// totpURI is what authenticator apps read from the QR code.
func totpURI(email, secret string) string {
	return "otpauth://totp/Gocker:" + url.PathEscape(email) + "?secret=" + secret + "&issuer=Gocker&algorithm=SHA1&digits=6&period=30"
}

func qrDataURI(text string) (string, error) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()), nil
}

// newRecoveryCodes returns 10 codes such as "abcd-efgh-jkmn-pqrs" (80 random bits each).
func newRecoveryCodes() []string {
	out := make([]string, recoveryCount)
	for i := range out {
		s := core.NewSecret(10)
		out[i] = s[:4] + "-" + s[4:8] + "-" + s[8:12] + "-" + s[12:]
	}
	return out
}

// cleanCode removes what people add when they type or paste a code.
func cleanCode(s string) string {
	if len(s) > 64 {
		return ""
	}
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "", "\u00a0", "", "\t", "", "\n", "").Replace(s))
}

// hashRecovery binds a code to its owner, so equal rows of two people would still differ.
func hashRecovery(userID, code string) string {
	sum := sha256.Sum256([]byte("recovery:" + userID + ":" + cleanCode(code)))
	return hex.EncodeToString(sum[:])
}
