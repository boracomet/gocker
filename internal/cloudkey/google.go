package cloudkey

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/url"
	"time"

	"github.com/boracomet/gocker/internal/lazyre"
)

// GoogleToken is where the form of a Google key is changed into a token.
const GoogleToken = "https://oauth2.googleapis.com/token"

var googleProject = lazyre.New(`^[a-z0-9][a-z0-9.:-]*$`)

// Google is the key file of a service account.
type Google struct {
	Project, email, id string
	key                *rsa.PrivateKey
}

// ParseGoogle reads the JSON file that Google Cloud gives out for a service account.
func ParseGoogle(text string) (*Google, error) {
	wrong := errors.New("not the key file of a service account")
	var f struct {
		Type    string `json:"type"`
		Project string `json:"project_id"`
		ID      string `json:"private_key_id"`
		Key     string `json:"private_key"`
		Email   string `json:"client_email"`
	}
	if json.Unmarshal([]byte(text), &f) != nil || f.Type != "service_account" || f.Email == "" || !googleProject.MatchString(f.Project) {
		return nil, wrong
	}
	block, _ := pem.Decode([]byte(f.Key))
	if block == nil {
		return nil, wrong
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, wrong
	}
	return &Google{f.Project, f.Email, f.ID, key}, nil
}

// Form is what GoogleToken takes for a token that works for an hour: a letter signed with the key
// (https://developers.google.com/identity/protocols/oauth2/service-account).
func (g *Google) Form(scope string, now time.Time) (string, error) {
	part := func(v any) string { raw, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(raw) }
	letter := part(map[string]string{"alg": "RS256", "typ": "JWT", "kid": g.id}) + "." + part(map[string]any{
		"iss": g.email, "scope": scope, "aud": GoogleToken, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	sum := sha256.Sum256([]byte(letter))
	sig, err := rsa.SignPKCS1v15(rand.Reader, g.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	return url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {letter + "." + base64.RawURLEncoding.EncodeToString(sig)}}.Encode(), nil
}
