package deploy

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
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

// vaultSetting is all but the secret part of the key. Before 0.5 there was no kind, and every vault was HashiCorp's.
type vaultSetting struct {
	Kind        string `json:"kind"`
	Address     string `json:"address"`
	Namespace   string `json:"namespace"`
	Region      string `json:"region,omitempty"`
	ID          string `json:"id,omitempty"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Tenant      string `json:"tenant,omitempty"`
}

func settingOf(c *vault.Client) vaultSetting {
	return vaultSetting{c.Kind, c.Address, c.Namespace, c.Region, c.ID, c.Project, c.Environment, c.Tenant}
}

func (v vaultSetting) client(token string) *vault.Client {
	return &vault.Client{Kind: cmp.Or(v.Kind, vault.HashiCorp), Address: v.Address, Namespace: v.Namespace, Region: v.Region,
		ID: v.ID, Project: v.Project, Environment: v.Environment, Tenant: v.Tenant, Token: token}
}

// What kept Gocker from reading a value the last time.
const (
	vaultAway    = "away"
	vaultDenied  = "denied"
	vaultMissing = "missing"
	vaultUnfit   = "unfit"
	vaultKey     = "key" // this and the next say more than denied, which is all that Vault itself tells
	vaultRights  = "rights"
	vaultField   = "field"
	vaultBusy    = "busy"
	vaultClock   = "clock"
)

var (
	errNoVault   = core.Conflict("no_vault", core.T("No vault is connected. Connect it first.", "Bağlı bir kasa yok. Önce onu bağlayın."))
	errVaultUsed = core.Conflict("in_use", core.T("Some shared variables still get their value from the vault. Give them a value of their own first.",
		"Bazı ortak değişkenler değerini hâlâ kasadan alıyor. Önce onlara kendi değerlerini verin."))
	errVaultAddress = core.Bad("address", "bad_address", core.T("Type the address of the vault, for example https://vault.example.com:8200.",
		"Kasanın adresini yazın, örneğin https://vault.example.com:8200."))
	errVaultPlain = core.Bad("address", "not_encrypted", core.T("Use an address that begins with https://. Over http:// anybody on the way could read the token.",
		"https:// ile başlayan bir adres kullanın. http:// ile yoldaki herkes anahtarı okuyabilir."))
	errVaultName = core.Bad("source", "bad_place", core.T("Type the name of the secret as it stands in the vault. If its value is JSON, add # and the name of the field, for example blog#password.",
		"Gizli bilginin adını kasada yazdığı gibi yazın. Değeri JSON ise # ve alanın adını ekleyin, örneğin blog#password."))
	errVaultAzure = core.Bad("address", "bad_address", core.T("Type the name of the key vault, for example my-company. Only vaults whose address ends in vault.azure.net can be connected.",
		"Anahtar kasasının adını yazın, örneğin my-company. Yalnızca adresi vault.azure.net ile biten kasalar bağlanabilir."))
	errVaultFile = core.Bad("token", "bad_key", core.T("This is not the key file of a service account. Copy the whole text of the JSON file that Google Cloud gave you.",
		"Bu, bir hizmet hesabının anahtar dosyası değil. Google Cloud'un verdiği JSON dosyasının bütün metnini kopyalayın."))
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
	switch problem {
	case vaultKey:
		return core.T("The vault refuses the key. It may be mistyped, deleted or run out.", "Kasa anahtarı kabul etmiyor. Yanlış yazılmış, silinmiş ya da süresi dolmuş olabilir.")
	case vaultRights:
		return core.T("The key works, but it may not read this secret. Give it the right to read, and check the name.", "Anahtar çalışıyor ama bu gizli bilgiyi okuma izni yok. Ona okuma izni verin ve adı kontrol edin.")
	case vaultField:
		return core.T("The secret is there, but it is not JSON with a field of this name.", "Gizli bilgi orada, ama içinde bu adda bir alan olan bir JSON değil.")
	case vaultBusy:
		return core.T("The vault was asked too often. Wait a minute and try again.", "Kasaya çok sık soruldu. Bir dakika bekleyip yeniden deneyin.")
	case vaultClock:
		return core.T("The vault refuses the key because the clock of this machine is wrong. Set the time, then try again.", "Kasa, bu makinenin saati yanlış olduğu için anahtarı kabul etmiyor. Saati düzeltip yeniden deneyin.")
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
	case errors.Is(err, vault.ErrKey):
		return vaultKey
	case errors.Is(err, vault.ErrRights):
		return vaultRights
	case errors.Is(err, vault.ErrUnfit):
		return vaultUnfit
	case errors.Is(err, vault.ErrBusy):
		return vaultBusy
	case errors.Is(err, vault.ErrClock):
		return vaultClock
	}
	return vaultAway
}

// vaultValue takes the value out of what was read.
func vaultValue(fields map[string]string, field string) (value, problem string) {
	value, there := fields[field]
	if _, text := fields[""]; !there && text {
		return "", vaultField
	} else if !there {
		return "", vaultMissing
	}
	return value, ""
}

// vault returns the connected one, nil when there is none.
func (s *Service) vault(ctx context.Context) (*vault.Client, error) {
	var v vaultSetting
	if _, err := s.st.Setting(ctx, settingVault, &v); err != nil || v.Kind == "" && v.Address == "" {
		return nil, err
	}
	token, err := s.st.SecretSetting(ctx, secretVault)
	if err != nil || token == "" {
		return nil, err
	}
	return v.client(token), nil
}

// fromVault reads the value at a place for somebody who just chose it.
func (s *Service) fromVault(ctx context.Context, c *vault.Client, place string) (string, error) {
	path, field, err := c.Split(place)
	if err != nil && c.Kind == vault.HashiCorp {
		return "", errVaultPlace
	} else if err != nil {
		return "", errVaultName
	}
	fields, err := c.Read(ctx, path)
	value, problem := "", vaultProblem(err)
	if problem == "" {
		value, problem = vaultValue(fields, field)
	}
	if problem != "" {
		slog.Warn("value not read from the vault", "problem", problem, "err", err)
		return "", core.Bad("source", "vault_"+problem, vaultText(problem))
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
	var c *vault.Client
	var looked bool
	var away error // it did not answer once, so nobody waits for it again at every other path
	for _, v := range all {
		if !names[v.Key] || v.Source == "" {
			continue
		}
		if !looked {
			if c, err = s.vault(ctx); err != nil {
				return nil, err
			}
			looked = true
		}
		path, field, serr := v.Source, "", error(errNoVault)
		if c != nil {
			path, field, serr = c.Split(v.Source)
		}
		a, known := seen[path]
		if !known {
			switch {
			case serr != nil:
				a.err = errNoVault
			case away != nil:
				a.err = away
			default:
				if a.fields, a.err = c.Read(ctx, path); slices.Contains([]string{vaultAway, vaultBusy}, vaultProblem(a.err)) {
					away = a.err
				}
			}
			seen[path] = a
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		value, problem := "", vaultProblem(a.err)
		if problem == "" {
			value, problem = vaultValue(a.fields, field)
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
	c, err := s.vault(ctx)
	if err == nil && c != nil && c.Kind == vault.HashiCorp { // no other key can be made to last longer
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

func (s *Service) vaultView(ctx context.Context, c *vault.Client) (vaultView, error) {
	v := vaultView{vaultSetting: settingOf(c), Connected: true}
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
	cl, err := s.vault(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if cl == nil {
		httpx.OK(c, vaultView{})
		return
	}
	v, err := s.vaultView(ctx, cl)
	if err != nil {
		slog.Warn("vault not reached", "err", err)
	}
	httpx.OK(c, v)
}

type vaultInput struct {
	vaultSetting
	Token string `json:"token"` // "" keeps the old one
}

// typedVault makes sense of what somebody typed and asks the store about the key.
func (s *Service) typedVault(ctx context.Context, in vaultInput) (next, old *vault.Client, v vaultView, err error) {
	next = in.client(in.Token)
	if err = next.Clean(); err != nil {
		return nil, nil, v, vaultWrong(next.Kind, err)
	}
	if old, err = s.vault(ctx); err != nil {
		return nil, nil, v, err
	}
	if next.Token == "" && old != nil && old.Same(next) { // never the old token to a new address
		next.Token = old.Token
	}
	if next.Token == "" {
		return nil, nil, v, errVaultToken
	}
	if v, err = s.vaultView(ctx, next); err != nil {
		slog.Warn("vault not connected", "err", err)
		field := "address"
		if errors.Is(err, vault.ErrDenied) || errors.Is(err, vault.ErrKey) {
			field = "token"
		}
		return nil, nil, v, core.Bad(field, "vault_"+vaultProblem(err), v.Problem)
	}
	return next, old, v, nil
}

func vaultWrong(kind string, err error) error {
	field, _ := errors.AsType[vault.Wrong](err)
	switch {
	case errors.Is(err, vault.ErrPlain):
		return errVaultPlain
	case field == "token" && kind == vault.Google:
		return errVaultFile
	case field == "token", field == "namespace":
		return errVaultToken
	case field != "":
		return core.Bad(string(field), "bad_"+string(field), core.T("This cannot be right. Copy it again from the place that the steps name.", "Bu doğru olamaz. Adımlarda yazan yerden yeniden kopyalayın."))
	case kind == vault.Azure:
		return errVaultAzure
	}
	return errVaultAddress
}

// tryVault says whether the key works, and with a source also whether it may read that. Nothing is saved or shown.
func (s *Service) tryVault(c *gin.Context) {
	var in struct {
		vaultInput
		Source string `json:"source"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	next, _, _, err := s.typedVault(ctx, in.vaultInput)
	read := strings.TrimSpace(in.Source) != ""
	if err == nil && read {
		_, err = s.fromVault(ctx, next, in.Source)
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"read": read})
}

func (s *Service) putVault(c *gin.Context) {
	var in vaultInput
	if !httpx.Bind(c, &in) {
		return
	}
	ctx := c.Request.Context()
	next, old, v, err := s.typedVault(ctx, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	if old != nil && old.Kind != next.Kind { // the same place means something else there
		err = s.vaultUnused(ctx)
	}
	if err == nil {
		err = s.st.SetSecretSetting(ctx, secretVault, next.Token)
	}
	if err == nil {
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
	s.o.Audit.Record(ctx, httpx.User(c), "vault.connect", "settings", settingVault, map[string]any{"kind": next.Kind, "address": next.Address})
	httpx.OK(c, v)
}

// vaultUnused is an error while a shared variable has its value from the vault.
func (s *Service) vaultUnused(ctx context.Context) error {
	all, err := s.st.SharedEnv(ctx)
	for _, v := range all {
		if err == nil && v.Source != "" {
			err = errVaultUsed
		}
	}
	return err
}

func (s *Service) deleteVault(c *gin.Context) {
	ctx := c.Request.Context()
	s.saving.Lock()
	defer s.saving.Unlock()
	err := s.vaultUnused(ctx)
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
