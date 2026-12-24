package deploy

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/vault"
)

// The value of a shared variable can stay in a vault of the company. Gocker reads it when somebody chooses the place and
// again for every version that starts, and keeps the last one, so that an app also starts while the vault is away.
// Only shared variables have that: an app's own could otherwise read whatever the token opens.

const (
	settingVault = "vault"
	secretVault  = "vault.token"
	renewEvery   = time.Hour
	renewAgain   = 5 * time.Minute // when the vault did not answer
)

type vaultSetting struct {
	Address   string `json:"address"`
	Namespace string `json:"namespace"`
}

// What kept Gocker from reading a value the last time.
const (
	vaultAway    = "away"
	vaultDenied  = "denied"
	vaultMissing = "missing"
	vaultUnfit   = "unfit"
)

var (
	errNoVault   = core.Conflict("no_vault", core.T("No vault is connected. Connect it first.", "Bağlı bir kasa yok. Önce onu bağlayın."))
	errVaultUsed = core.Conflict("in_use", core.T("Some shared variables still get their value from the vault. Give them a value of their own first.",
		"Bazı ortak değişkenler değerini hâlâ kasadan alıyor. Önce onlara kendi değerlerini verin."))
	errVaultAddress = core.Bad("address", "bad_address", core.T("Type the address of the vault, for example https://vault.example.com:8200.",
		"Kasanın adresini yazın, örneğin https://vault.example.com:8200."))
	errVaultPlain = core.Bad("address", "not_encrypted", core.T("Use an address that begins with https://. Over http:// anybody on the way could read the token.",
		"https:// ile başlayan bir adres kullanın. http:// ile yoldaki herkes anahtarı okuyabilir."))
	errVaultPlace = core.Bad("source", "bad_place", core.T("Type the place as path#field, for example secret/blog#password.",
		"Yeri yol#alan biçiminde yazın, örneğin secret/blog#password."))
	errVaultToken = core.Bad("token", "missing_token", core.T("Please type the token.", "Lütfen anahtarı yazın."))
)

func vaultText(problem string) core.Text {
	switch problem {
	case vaultAway:
		return core.T("The vault does not answer.", "Kasa yanıt vermiyor.")
	case vaultDenied:
		return core.T("The vault refuses the token, or the token may not read this place.", "Kasa anahtarı kabul etmiyor ya da anahtarın burayı okuma izni yok.")
	case vaultMissing:
		return core.T("There is nothing at this place in the vault.", "Kasada bu yerde bir şey yok.")
	case vaultUnfit:
		return core.T("What is there cannot be the value of a variable.", "Oradaki şey bir değişkenin değeri olamaz.")
	}
	return core.Text{}
}

func vaultProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, vault.ErrDenied):
		return vaultDenied
	case errors.Is(err, vault.ErrMissing):
		return vaultMissing
	}
	return vaultAway
}

// vault returns the connected one; ok is false when there is none.
func (s *Service) vault(ctx context.Context) (c vault.Client, ok bool, err error) {
	var v vaultSetting
	if _, err = s.st.Setting(ctx, settingVault, &v); err != nil || v.Address == "" {
		return c, false, err
	}
	token, err := s.st.SecretSetting(ctx, secretVault)
	return vault.Client{Address: v.Address, Namespace: v.Namespace, Token: token}, err == nil && token != "", err
}

// fromVault reads the value at a place for somebody who just chose it.
func (s *Service) fromVault(ctx context.Context, place string) (string, error) {
	path, field, err := vault.Split(place)
	if err != nil {
		return "", errVaultPlace
	}
	c, ok, err := s.vault(ctx)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errNoVault
	}
	fields, err := c.Read(ctx, path)
	value, there := fields[field]
	if err == nil && !there {
		err = vault.ErrMissing
	}
	if err != nil {
		slog.Warn("value not read from the vault", "err", err)
		return "", core.Bad("source", "vault_"+vaultProblem(err), vaultText(vaultProblem(err)))
	}
	return value, nil
}

// readShared reads the shared variables of an app from the vault again. It returns the names of those that keep their
// last value because that did not work.
func (s *Service) readShared(ctx context.Context, appID string) (behind []string, err error) {
	own, err := s.st.Env(ctx, appID)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, v := range own {
		names[v.Shared] = v.Shared != ""
	}
	all, err := s.st.SharedEnv(ctx)
	if err != nil {
		return nil, err
	}
	type answer struct {
		fields map[string]string
		err    error
	}
	seen := map[string]answer{} // several values often lie at one path
	var c vault.Client
	var ok, looked bool
	var away error // it did not answer once, so nobody waits for it again at every other path
	for _, v := range all {
		if !names[v.Key] || v.Source == "" {
			continue
		}
		if !looked {
			if c, ok, err = s.vault(ctx); err != nil {
				return nil, err
			}
			looked = true
		}
		path, field, serr := vault.Split(v.Source)
		a, known := seen[path]
		if !known {
			switch {
			case !ok || serr != nil:
				a.err = errNoVault
			case away != nil:
				a.err = away
			default:
				if a.fields, a.err = c.Read(ctx, path); vaultProblem(a.err) == vaultAway {
					away = a.err
				}
			}
			seen[path] = a
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		value, there := a.fields[field]
		problem := vaultProblem(a.err)
		if problem == "" && !there {
			problem = vaultMissing
		}
		if problem == "" && checkEnv([]core.EnvVar{{Key: v.Key, Value: value, Secret: true}}) != nil {
			problem = vaultUnfit
		}
		if problem != "" {
			slog.Warn("shared variable not read from the vault", "variable", v.Key, "problem", problem, "err", a.err)
			behind, value = append(behind, v.Key), v.Value
		}
		if err := s.st.SetSharedRead(ctx, v, value, problem); err != nil {
			return nil, err
		}
	}
	return behind, nil
}

// keepVault makes the token last longer. It says when to do that again: after an hour, or sooner when the token would
// run out before.
func (s *Service) keepVault() (again time.Duration) {
	ctx, cancel := context.WithTimeout(s.base, time.Minute)
	defer cancel()
	again = renewEvery
	c, ok, err := s.vault(ctx)
	if err == nil && ok {
		var l vault.Life
		if l, err = c.Look(ctx); err == nil && l.Renewable && l.Left > 0 {
			again = min(again, l.Left/2)
			err = c.Renew(ctx)
		}
	}
	if err != nil && ctx.Err() == nil {
		slog.Warn("token of the vault not renewed", "err", err)
	}
	if err != nil && vaultProblem(err) == vaultAway {
		again = min(again, renewAgain)
	}
	return again
}

// watchVault does that for as long as the panel runs, and at once when somebody connects a vault.
func (s *Service) watchVault() {
	for {
		t := time.NewTimer(max(s.keepVault(), time.Minute))
		select {
		case <-s.base.Done():
			t.Stop()
			return
		case <-t.C:
		case <-s.newVault:
			t.Stop()
		}
	}
}

type vaultView struct {
	vaultSetting
	Connected bool      `json:"connected"`
	Problem   core.Text `json:"problem"`
	RunsOutAt int64     `json:"runsOutAt"` // 0 = never, or unknown because of the problem
	Renewable bool      `json:"renewable"` // Gocker then makes it last longer by itself
}

func (s *Service) vaultView(ctx context.Context, c vault.Client) (vaultView, error) {
	v := vaultView{vaultSetting: vaultSetting{c.Address, c.Namespace}, Connected: true}
	l, err := c.Look(ctx)
	if err != nil {
		v.Problem = vaultText(vaultProblem(err))
		if errors.Is(err, vault.ErrDenied) {
			v.Problem = core.T("The vault refuses the token.", "Kasa anahtarı kabul etmiyor.")
		}
		return v, err
	}
	if v.Renewable = l.Renewable; l.Left > 0 {
		v.RunsOutAt = s.now().Add(l.Left).UnixMilli()
	}
	return v, nil
}

func (s *Service) getVault(c *gin.Context) {
	ctx := c.Request.Context()
	cl, ok, err := s.vault(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if !ok {
		httpx.OK(c, vaultView{})
		return
	}
	v, err := s.vaultView(ctx, cl)
	if err != nil {
		slog.Warn("vault not reached", "err", err)
	}
	httpx.OK(c, v)
}

func (s *Service) putVault(c *gin.Context) {
	var in struct {
		vaultSetting
		Token string `json:"token"` // "" keeps the old one
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	address, err := vault.CleanAddress(in.Address)
	if err != nil {
		httpx.Fail(c, map[bool]error{true: errVaultPlain, false: errVaultAddress}[errors.Is(err, vault.ErrPlain)])
		return
	}
	next := vault.Client{Address: address, Namespace: strings.Trim(strings.TrimSpace(in.Namespace), "/"), Token: strings.TrimSpace(in.Token)}
	if strings.ContainsFunc(next.Namespace+next.Token, func(r rune) bool { return r <= ' ' || r > '~' }) || len(next.Namespace)+len(next.Token) > 8<<10 {
		httpx.Fail(c, errVaultToken)
		return
	}
	old, _, err := s.vault(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if next.Token == "" && old.Address == next.Address { // never the old token to a new address
		next.Token = old.Token
	}
	if next.Token == "" {
		httpx.Fail(c, errVaultToken)
		return
	}
	v, err := s.vaultView(ctx, next)
	if err != nil {
		slog.Warn("vault not connected", "err", err)
		field := "address"
		if errors.Is(err, vault.ErrDenied) {
			field = "token"
		}
		httpx.Fail(c, core.Bad(field, "vault_"+vaultProblem(err), v.Problem))
		return
	}
	if err = s.st.SetSecretSetting(ctx, secretVault, next.Token); err == nil {
		err = s.st.SetSetting(ctx, settingVault, v.vaultSetting)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	select {
	case s.newVault <- struct{}{}:
	default:
	}
	s.o.Audit.Record(ctx, httpx.User(c), "vault.connect", "settings", settingVault, map[string]any{"address": next.Address})
	httpx.OK(c, v)
}

func (s *Service) deleteVault(c *gin.Context) {
	ctx := c.Request.Context()
	s.saving.Lock()
	defer s.saving.Unlock()
	all, err := s.st.SharedEnv(ctx)
	for _, v := range all {
		if err == nil && v.Source != "" {
			err = errVaultUsed
		}
	}
	if err == nil {
		err = s.st.SetSecretSetting(ctx, secretVault, "")
	}
	if err == nil {
		err = s.st.SetSetting(ctx, settingVault, vaultSetting{})
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "vault.disconnect", "settings", settingVault, nil)
	httpx.OK(c, nil)
}
