package vault

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/boracomet/gocker/internal/cloudkey"
	"github.com/boracomet/gocker/internal/lazyre"
)

const (
	HashiCorp = "vault" // or OpenBao
	Amazon    = "aws"
	Infisical = "infisical"
	Doppler   = "doppler"
	Google    = "google"
	Azure     = "azure"
)

const (
	dopplerAt    = "https://api.doppler.com/v3"
	googleAt     = "https://secretmanager.googleapis.com/v1"
	azureLogin   = "https://login.microsoftonline.com"
	azureEnd     = ".vault.azure.net"
	azureVersion = "2025-07-01"
)

var (
	awsRegion   = lazyre.New(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)
	awsID       = lazyre.New(`^[A-Z0-9]{16,128}$`)
	awsName     = lazyre.New(`^[A-Za-z0-9/_+=.@:-]+$`)
	googleName  = lazyre.New(`^[A-Za-z0-9_-]{1,255}$`)
	azureVault  = lazyre.New(`^[A-Za-z0-9-]{3,24}$`)
	azureName   = lazyre.New(`^[A-Za-z0-9-]{1,127}$`)
	azureTenant = lazyre.New(`^[A-Za-z0-9.-]{1,255}$`)
	dopplerName = lazyre.New(`^[A-Za-z_][A-Za-z0-9_]*$`)
	plainID     = lazyre.New(`^[A-Za-z0-9_-]{1,100}$`)
)

// Wrong names the field that cannot be right.
type Wrong string

func (w Wrong) Error() string { return "wrong: " + string(w) }

// Clean brings what people typed into one form and leaves out what this kind of store does not need.
func (c *Client) Clean() error {
	in := *c
	for _, s := range []*string{&in.Address, &in.Namespace, &in.Region, &in.ID, &in.Project, &in.Environment, &in.Tenant, &in.Token} {
		*s = strings.TrimSpace(*s)
	}
	*c = Client{Kind: in.Kind, Token: in.Token}
	if len(in.Token) > 16<<10 || in.Kind != Google && !visible(in.Token) {
		return Wrong("token")
	}
	var err error
	switch in.Kind {
	case HashiCorp:
		if c.Namespace = strings.Trim(in.Namespace, "/"); len(c.Namespace) > 500 || !visible(c.Namespace) {
			return Wrong("namespace")
		}
		c.Address, err = CleanAddress(in.Address)
		return err
	case Amazon:
		c.Region, c.ID = strings.ToLower(in.Region), in.ID
		// Those in China belong to a cloud of their own with other addresses.
		if strings.HasPrefix(c.Region, "cn-") {
			return Wrong("region")
		}
		return match(part{"region", c.Region, awsRegion}, part{"id", c.ID, awsID})
	case Infisical:
		if c.Address, err = CleanAddress(in.Address); err != nil {
			return err
		}
		c.Address = strings.TrimSuffix(c.Address, "/api")
		c.Project, c.Environment, c.ID = in.Project, in.Environment, in.ID
		return match(part{"project", c.Project, plainID}, part{"environment", c.Environment, plainID}, part{"id", c.ID, plainID})
	case Google:
		if in.Token != "" {
			if _, err := cloudkey.ParseGoogle(in.Token); err != nil {
				return Wrong("token")
			}
		}
	case Azure:
		// Only the name counts: the pass is for Microsoft's own address and goes nowhere else.
		name := strings.ToLower(strings.TrimPrefix(strings.ToLower(in.Address), "https://"))
		name = strings.TrimSuffix(strings.TrimRight(name, "/"), azureEnd)
		if !azureVault.MatchString(name) {
			return ErrAddress
		}
		c.Address, c.Tenant, c.ID = "https://"+name+azureEnd, in.Tenant, in.ID
		return match(part{"tenant", c.Tenant, azureTenant}, part{"id", c.ID, plainID})
	case Doppler:
	default:
		return Wrong("kind")
	}
	return nil
}

func visible(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

type part struct {
	field, value string
	form         *lazyre.Regexp
}

func match(parts ...part) error {
	for _, p := range parts {
		if !p.form.MatchString(p.value) {
			return Wrong(p.field)
		}
	}
	return nil
}

// Same reports whether both are the same account at the same store, so that the key of one is meant for the other too.
func (c *Client) Same(o *Client) bool {
	return c.Kind == o.Kind && c.Address == o.Address && c.ID == o.ID && c.Tenant == o.Tenant
}

// Split takes a place apart. In Vault every secret has fields. Elsewhere a secret is one text, and a field is only
// named when that text is JSON.
func (c *Client) Split(place string) (path, field string, err error) {
	if c.Kind == HashiCorp {
		return Split(place)
	}
	path, field, named := strings.Cut(strings.TrimSpace(place), "#")
	if named && field == "" || len(place) > 500 {
		return "", "", ErrPlace
	}
	ok := false
	switch c.Kind {
	case Amazon:
		ok = awsName.MatchString(path)
	case Google:
		ok = googleName.MatchString(path)
	case Azure:
		ok = azureName.MatchString(path)
	case Doppler:
		ok = dopplerName.MatchString(path)
	case Infisical:
		path = strings.Trim(path, "/")
		ok = true
		for part := range strings.SplitSeq(path, "/") {
			ok = ok && part != "" && part != "." && part != ".."
		}
	}
	if !ok {
		return "", "", ErrPlace
	}
	return path, field, nil
}

// Read returns the fields at a path. The text of a secret outside Vault is the field "".
func (c *Client) Read(ctx context.Context, path string) (map[string]string, error) {
	if c.Kind == HashiCorp {
		return c.readVault(ctx, path)
	}
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	read := map[string]func(context.Context, string) (string, error){
		Amazon: c.readAmazon, Infisical: c.readInfisical, Doppler: c.readDoppler, Google: c.readGoogle, Azure: c.readAzure,
	}[c.Kind]
	if read == nil {
		return nil, Wrong("kind")
	}
	text, err := read(ctx, path)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(text), &fields) // most are not JSON
	out := texts(fields)
	out[""] = text
	return out, nil
}

// Look tries the key itself. Only Vault says how long it lasts.
func (c *Client) Look(ctx context.Context) (Life, error) {
	if c.Kind == HashiCorp {
		return c.lookVault(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	switch c.Kind {
	case Amazon:
		return Life{}, c.lookAmazon(ctx)
	case Infisical:
		return Life{}, c.enterInfisical(ctx)
	case Doppler:
		return Life{}, c.get(ctx, dopplerAt+"/me", c.Token, nil) // https://docs.doppler.com/reference/auth-me
	case Google:
		return Life{}, c.enterGoogle(ctx)
	case Azure:
		if err := c.enterAzure(ctx); err != nil {
			return Life{}, err
		}
		// Is there a vault of that name? Without a pass it answers 401.
		_, _, err := send(ctx, http.MethodGet, c.Address+"/secrets?api-version="+azureVersion, "", nil)
		return Life{}, err
	}
	return Life{}, Wrong("kind")
}

// send returns the answer of a store. Its text may hold a secret or the key, so it never becomes part of an error.
func send(ctx context.Context, method, to, body string, head func(*http.Request)) (status int, raw []byte, err error) {
	req, err := http.NewRequestWithContext(ctx, method, to, strings.NewReader(body))
	if err != nil {
		return 0, nil, ErrAddress
	}
	if head != nil {
		head(req)
	}
	res, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err = io.ReadAll(io.LimitReader(res.Body, answerMax+1))
	if err == nil && len(raw) > answerMax {
		err = errors.New("the answer is too large")
	}
	return res.StatusCode, raw, err
}

func meaning(status int) error {
	switch {
	case status == http.StatusUnauthorized:
		return ErrKey
	case status == http.StatusForbidden:
		return ErrRights
	case status == http.StatusNotFound:
		return ErrMissing
	case status == http.StatusTooManyRequests:
		return ErrBusy
	case status < 200 || status >= 300:
		return fmt.Errorf("the vault answered %d", status)
	}
	return nil
}

// get asks with a pass and understands the usual numbers.
func (c *Client) get(ctx context.Context, to, pass string, out any) error {
	status, raw, err := send(ctx, http.MethodGet, to, "", func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+pass)
		r.Header.Set("Accept", "application/json")
	})
	if err == nil {
		err = meaning(status)
	}
	if err == nil && out != nil && json.Unmarshal(raw, out) != nil {
		err = ErrAddress
	}
	return err
}

func form(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }

// amazon sends a signed request. The names of the errors are from
// https://docs.aws.amazon.com/secretsmanager/latest/apireference/CommonErrors.html and, for the signature,
// https://docs.aws.amazon.com/IAM/latest/UserGuide/reference_sigv-troubleshooting.html.
func (c *Client) amazon(ctx context.Context, service, body string, head func(*http.Request)) ([]byte, error) {
	status, raw, err := send(ctx, http.MethodPost, "https://"+service+"."+c.Region+".amazonaws.com/", body, func(r *http.Request) {
		head(r)
		cloudkey.SignAWS(r, []byte(body), service, c.Region, c.ID, c.Token, time.Now())
	})
	if err != nil || status < 300 {
		return raw, err
	}
	var e struct { // Secrets Manager answers in JSON, the service for the key in XML
		Code    string `json:"__type" xml:"Error>Code"`
		Message string `json:"message" xml:"Error>Message"`
	}
	if json.Unmarshal(raw, &e) != nil {
		_ = xml.Unmarshal(raw, &e)
	}
	e.Code = e.Code[strings.LastIndex(e.Code, "#")+1:]
	said := strings.ToLower(e.Message)
	switch e.Code {
	case "RequestExpired":
		return nil, ErrClock
	case "InvalidSignatureException", "SignatureDoesNotMatch":
		if strings.Contains(said, "signature expired") || strings.Contains(said, "not yet current") {
			return nil, ErrClock
		}
		return nil, ErrKey
	case "UnrecognizedClientException", "InvalidClientTokenId", "IncompleteSignature", "ExpiredTokenException", "MissingAuthenticationToken":
		return nil, ErrKey
	case "AccessDeniedException", "NotAuthorized", "DecryptionFailure":
		return nil, ErrRights
	case "ResourceNotFoundException", "InvalidRequestException", "InvalidParameterException", "ValidationException", "ValidationError":
		return nil, ErrMissing // the second: it is about to be deleted
	case "ThrottlingException":
		return nil, ErrBusy
	}
	if status == http.StatusForbidden {
		return nil, ErrKey
	}
	return nil, fmt.Errorf("the vault answered %d", status)
}

// https://docs.aws.amazon.com/STS/latest/APIReference/API_GetCallerIdentity.html: it needs no right at all.
func (c *Client) lookAmazon(ctx context.Context) error {
	_, err := c.amazon(ctx, "sts", "Action=GetCallerIdentity&Version=2011-06-15", form)
	return err
}

// https://docs.aws.amazon.com/secretsmanager/latest/apireference/API_GetSecretValue.html
func (c *Client) readAmazon(ctx context.Context, name string) (string, error) {
	body, err := json.Marshal(map[string]string{"SecretId": name})
	if err != nil {
		return "", err
	}
	raw, err := c.amazon(ctx, "secretsmanager", string(body), func(r *http.Request) {
		r.Header.Set("Content-Type", "application/x-amz-json-1.1")
		r.Header.Set("X-Amz-Target", "secretsmanager.GetSecretValue")
	})
	if err != nil {
		return "", err
	}
	var out struct {
		SecretString, SecretBinary *string
	}
	switch {
	case json.Unmarshal(raw, &out) != nil:
		return "", ErrAddress
	case out.SecretString != nil:
		return *out.SecretString, nil
	case out.SecretBinary != nil:
		return "", ErrUnfit
	}
	return "", ErrMissing
}

// https://infisical.com/docs/api-reference/endpoints/universal-auth/login
func (c *Client) enterInfisical(ctx context.Context) error {
	body, err := json.Marshal(map[string]string{"clientId": c.ID, "clientSecret": c.Token})
	if err != nil {
		return err
	}
	status, raw, err := send(ctx, http.MethodPost, c.Address+"/api/v1/auth/universal-auth/login", string(body), func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
	})
	if err != nil {
		return err
	}
	var out struct {
		Token  string `json:"accessToken"`
		Status int    `json:"statusCode"` // stands in every refusal
	}
	known := json.Unmarshal(raw, &out) == nil
	switch {
	case status == http.StatusTooManyRequests:
		return ErrBusy
	case status >= 400 && status < 500 && known && out.Status != 0:
		return ErrKey
	case status >= 300 && status != http.StatusNotFound:
		return fmt.Errorf("the vault answered %d", status)
	case !known || out.Token == "":
		return ErrAddress
	}
	c.pass = out.Token
	return nil
}

// https://infisical.com/docs/api-reference/endpoints/secrets/read
func (c *Client) readInfisical(ctx context.Context, path string) (string, error) {
	if c.pass == "" {
		if err := c.enterInfisical(ctx); err != nil {
			return "", err
		}
	}
	at := strings.LastIndex(path, "/")
	q := url.Values{"projectId": {c.Project}, "environment": {c.Environment}, "secretPath": {"/" + path[:max(at, 0)]}}
	var out struct {
		Secret *struct {
			Value  *string `json:"secretValue"`
			Hidden bool    `json:"secretValueHidden"`
		} `json:"secret"`
	}
	err := c.get(ctx, c.Address+"/api/v4/secrets/"+url.PathEscape(path[at+1:])+"?"+q.Encode(), c.pass, &out)
	switch {
	case err != nil:
		return "", err
	case out.Secret == nil:
		return "", ErrAddress
	case out.Secret.Hidden:
		return "", ErrRights
	case out.Secret.Value == nil:
		return "", ErrMissing
	}
	return *out.Secret.Value, nil
}

// https://docs.doppler.com/reference/secrets-download is the one request for which Doppler promises that a service token
// needs no project and no config beside it. "secrets" keeps all other values out of the answer.
func (c *Client) readDoppler(ctx context.Context, name string) (string, error) {
	var out map[string]*string
	err := c.get(ctx, dopplerAt+"/configs/config/secrets/download?format=json&secrets="+url.QueryEscape(name), c.Token, &out)
	if err != nil {
		return "", err
	}
	if out[name] == nil {
		return "", ErrMissing
	}
	return *out[name], nil
}

func (c *Client) enterGoogle(ctx context.Context) error {
	key, err := cloudkey.ParseGoogle(c.Token)
	if err != nil {
		return ErrKey
	}
	body, err := key.Form("https://www.googleapis.com/auth/cloud-platform", time.Now())
	if err != nil {
		return ErrKey
	}
	return c.enter(ctx, cloudkey.GoogleToken, body)
}

// https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/projects.secrets.versions/access and
// https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/SecretPayload
func (c *Client) readGoogle(ctx context.Context, name string) (string, error) {
	key, err := cloudkey.ParseGoogle(c.Token)
	if err != nil {
		return "", ErrKey
	}
	if c.pass == "" {
		if err := c.enterGoogle(ctx); err != nil {
			return "", err
		}
	}
	var out struct {
		Payload *struct{ Data string }
	}
	if err := c.get(ctx, googleAt+"/projects/"+url.PathEscape(key.Project)+"/secrets/"+name+"/versions/latest:access", c.pass, &out); err != nil {
		return "", err
	}
	if out.Payload == nil {
		return "", ErrAddress
	}
	text, err := base64.StdEncoding.DecodeString(out.Payload.Data)
	if err != nil || !utf8.Valid(text) {
		return "", ErrUnfit
	}
	return string(text), nil
}

// https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-client-creds-grant-flow
func (c *Client) enterAzure(ctx context.Context) error {
	body := url.Values{"grant_type": {"client_credentials"}, "client_id": {c.ID}, "client_secret": {c.Token}, "scope": {"https://vault.azure.net/.default"}}
	return c.enter(ctx, azureLogin+"/"+url.PathEscape(c.Tenant)+"/oauth2/v2.0/token", body.Encode())
}

// https://learn.microsoft.com/en-us/rest/api/keyvault/secrets/get-secret/get-secret
func (c *Client) readAzure(ctx context.Context, name string) (string, error) {
	if c.pass == "" {
		if err := c.enterAzure(ctx); err != nil {
			return "", err
		}
	}
	var out struct{ Value *string }
	if err := c.get(ctx, c.Address+"/secrets/"+name+"?api-version="+azureVersion, c.pass, &out); err != nil {
		return "", err
	}
	if out.Value == nil {
		return "", ErrMissing
	}
	return *out.Value, nil
}

// enter changes a key into a pass, as OAuth 2.0 describes it (https://datatracker.ietf.org/doc/html/rfc6749#section-5).
func (c *Client) enter(ctx context.Context, at, body string) error {
	status, raw, err := send(ctx, http.MethodPost, at, body, form)
	if err != nil {
		return err
	}
	var out struct {
		Token  string `json:"access_token"`
		Error  string `json:"error"`
		Reason string `json:"error_description"`
	}
	known := json.Unmarshal(raw, &out) == nil
	switch {
	case status == http.StatusTooManyRequests:
		return ErrBusy
	case strings.Contains(out.Reason, "reasonable timeframe"), strings.Contains(out.Reason, "short-lived token"):
		return ErrClock
	case known && out.Error != "" && status < 500:
		return ErrKey
	case status >= 300:
		return fmt.Errorf("the vault answered %d", status)
	case !known || out.Token == "":
		return ErrAddress
	}
	c.pass = out.Token
	return nil
}
