package movein

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/lazyre"
)

var (
	needsKeyCoolify = core.T(
		"Gocker could not make a key in Coolify by itself. Switch on the API in its settings, make a key under Keys & Tokens with the permissions read and read:sensitive, and paste it here.",
		"Gocker, Coolify'da kendisi anahtar oluşturamadı. Ayarlarından API'yi açın, Keys & Tokens bölümünde read ve read:sensitive izinleriyle bir anahtar oluşturun ve buraya yapıştırın.")
	needsKeyDokploy = core.T(
		"Gocker could not make a key in Dokploy by itself. Make one there in your profile under API/CLI Keys and paste it here.",
		"Gocker, Dokploy'da kendisi anahtar oluşturamadı. Orada profilinizde API/CLI Keys bölümünden bir tane oluşturup buraya yapıştırın.")
	errAddresses = core.Conflict("needs_key", core.T(
		"Coolify answers its API only for some addresses, and this machine is not among them. Clear the allowed IPs in its settings for the time of the conversion, or paste a key and an address that work.",
		"Coolify, API'sini yalnızca bazı adreslere açıyor ve bu makine onların arasında değil. Dönüştürme süresince ayarlarındaki izinli IP listesini boşaltın ya da çalışan bir anahtar ve adres yapıştırın."))
)

func needsKey(why core.Text, err error) error { return core.Conflict("needs_key", why).With(err) }

func severalTeams(names []string) error {
	return core.Conflict("several_teams", core.Tf(
		"The apps in the old panel belong to several teams: %s. A key sees only one of them, and the others would stand still. Move all apps into one team there first.",
		"Eski paneldeki uygulamalar birden çok ekibe ait: %s. Bir anahtar yalnızca birini görür, ötekiler dururdu. Önce orada bütün uygulamaları tek ekibe taşıyın.", some(names)))
}

// MakeKey makes a key for the API of a panel on this machine that lives for an hour. undo takes it away again and has
// to be called in any case. Only a fingerprint of the key goes into the old panel, where commands can be seen by others.
func MakeKey(ctx context.Context, e Engine, f Found) (key string, undo func(context.Context) error, err error) {
	if f.Panel == Coolify {
		return coolifyKey(ctx, e, f)
	}
	return dokployKeyFor(ctx, e, f)
}

const keyLetters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// newKey is random and only has letters, as both panels make theirs.
func newKey(n int) string {
	out, b := make([]byte, 0, n), make([]byte, 1)
	for len(out) < n {
		_, _ = rand.Read(b)
		if at := int(b[0] & 63); at < len(keyLetters) {
			out = append(out, keyLetters[at])
		}
	}
	return string(out)
}

// answer finds what our own command printed among warnings of the program that ran it.
var answer = lazyre.New(`GOCKER<(\{.*?\})>`)

func tinker(ctx context.Context, e Engine, f Found, php string, out any) error {
	said, err := e.AskNeighbor(ctx, f.asks, nil, "php", "artisan", "tinker", "--execute", php)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	m := answer.FindStringSubmatch(said)
	if m == nil {
		return errors.New("movein: Coolify printed no answer")
	}
	return json.Unmarshal([]byte(m[1]), out)
}

const (
	coolifyAsk = `$s = App\Models\InstanceSettings::first(); $h = App\Models\Server::find(0); $t = $h ? $h->team : App\Models\Team::find(0); ` +
		`$u = $t ? $t->members()->get()->filter(fn ($m) => in_array($m->pivot->role, ["owner", "admin"]))->sortBy("id")->first() : null; ` +
		`echo "GOCKER<".json_encode(["user" => $u ? (string) $u->id : "", "team" => $t ? (string) $t->id : "", "on" => (bool) $s->is_api_enabled, "only" => (string) $s->allowed_ips]).">";`
	coolifyMake = `$k = App\Models\User::findOrFail(%s)->tokens()->make(); ` +
		`$k->forceFill(["name" => "Gocker", "token" => "%s", "abilities" => ["read", "read:sensitive"], "team_id" => %s, "expires_at" => now()->addHour()])->save(); ` +
		`echo "GOCKER<".json_encode(["id" => (string) $k->id]).">";`
	coolifySwitch = `App\Models\InstanceSettings::first()->update(["is_api_enabled" => %t]);`
	coolifyDrop   = `Laravel\Sanctum\PersonalAccessToken::where("token", "%s")->delete();`
)

var digits = lazyre.New(`^\d{1,18}$`)

func coolifyKey(ctx context.Context, e Engine, f Found) (string, func(context.Context) error, error) {
	fail := func(err error) (string, func(context.Context) error, error) {
		return "", nil, needsKey(needsKeyCoolify, err)
	}
	var is struct {
		User, Team, Only string
		On               bool
	}
	if err := tinker(ctx, e, f, coolifyAsk, &is); err != nil {
		return fail(err)
	}
	if !digits.MatchString(is.User) || !digits.MatchString(is.Team) {
		return fail(errors.New("movein: nobody owns this server in Coolify"))
	}
	secret := newKey(48)
	sum := sha256.Sum256([]byte(secret))
	mark := hex.EncodeToString(sum[:])
	undo := func(ctx context.Context) error {
		php := fmt.Sprintf(coolifyDrop, mark)
		if !is.On {
			php += " " + fmt.Sprintf(coolifySwitch, false)
		}
		return tinker(ctx, e, f, php, nil)
	}
	var made struct{ ID string }
	php := fmt.Sprintf(coolifyMake, is.User, mark, is.Team)
	if !is.On {
		php = fmt.Sprintf(coolifySwitch, true) + " " + php
	}
	err := tinker(ctx, e, f, php, &made)
	if err == nil && !digits.MatchString(made.ID) {
		err = errors.New("movein: Coolify made no key")
	}
	key := made.ID + "|" + secret
	if only := strings.TrimSpace(is.Only); err == nil && only != "" && only != "0.0.0.0" && !welcome(ctx, f.Address, key) {
		err = errAddresses
	}
	if err != nil {
		return "", nil, giveUp(ctx, undo, err, needsKeyCoolify)
	}
	return key, undo, nil
}

// giveUp takes back what was half done.
func giveUp(ctx context.Context, undo func(context.Context) error, err error, why core.Text) error {
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err = errors.Join(err, undo(bg))
	if errors.Is(err, errAddresses) {
		return errAddresses.With(err)
	}
	return needsKey(why, err)
}

// welcome asks whether Coolify lets this machine use its API.
func welcome(ctx context.Context, address, key string) bool {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address+"/api/v1/version", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+key)
	c := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer c.CloseIdleConnections()
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	res.Body.Close()
	return res.StatusCode != http.StatusForbidden
}

const dokployAsk = `select 'column', column_name, '', '' from information_schema.columns where table_schema = 'public' and table_name = 'apikey';
select 'group', o.id, coalesce((select m.user_id from member m where m.organization_id = o.id and m.role = 'owner' order by m.created_at limit 1), ''),
 (select count(*) from project p where p."organizationId" = o.id) || '|' || translate(o.name, '|' || chr(10) || chr(13), '   ') from organization o;
`

var plainID = lazyre.New(`^[A-Za-z0-9_-]{1,100}$`)

func dokployKeyFor(ctx context.Context, e Engine, f Found) (string, func(context.Context) error, error) {
	fail := func(err error) (string, func(context.Context) error, error) {
		return "", nil, needsKey(needsKeyDokploy, err)
	}
	if f.database == "" {
		return fail(errors.New("movein: the database of Dokploy does not run here"))
	}
	ask := func(ctx context.Context, sql string) (string, error) {
		return e.AskNeighbor(ctx, f.database, strings.NewReader(sql), "psql", "-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1",
			"-U", cmp.Or(f.login[0], "dokploy"), "-d", cmp.Or(f.login[1], "dokploy"))
	}
	said, err := ask(ctx, dokployAsk)
	if err != nil {
		return fail(err)
	}
	columns, user, group := map[string]bool{}, "", ""
	var busy []string
	for line := range strings.Lines(said) {
		p := strings.SplitN(strings.TrimRight(line, "\r\n"), "|", 5)
		switch {
		case p[0] == "column" && len(p) > 1:
			columns[p[1]] = true
		case p[0] == "group" && len(p) == 5:
			if p[3] != "0" {
				busy = append(busy, p[4])
			}
			if group == "" || p[3] != "0" {
				group, user = p[1], p[2]
			}
		}
	}
	if len(busy) > 1 {
		return "", nil, severalTeams(busy)
	}
	if !plainID.MatchString(group) || !plainID.MatchString(user) || !columns["key"] {
		return fail(errors.New("movein: the database of Dokploy looks different"))
	}
	key, id := newKey(64), "gocker"+core.NewSecret(10)
	sum := sha256.Sum256([]byte(key))
	const now = "(now() at time zone 'utc')"
	values := map[string]string{
		"id": "'" + id + "'", "name": "'Gocker'", "key": "'" + base64.RawURLEncoding.EncodeToString(sum[:]) + "'",
		"config_id": "'default'", "reference_id": "'" + user + "'", "user_id": "'" + user + "'",
		"enabled": "true", "rate_limit_enabled": "false", "rate_limit_time_window": "86400000", "rate_limit_max": "100000", "request_count": "0",
		"expires_at": now + " + interval '1 hour'", "created_at": now, "updated_at": now,
		"metadata": `'{"organizationId":"` + group + `"}'`,
	}
	var names, row []string
	for _, name := range slices.Sorted(keysOf(values)) {
		if columns[name] {
			names, row = append(names, name), append(row, values[name])
		}
	}
	undo := func(ctx context.Context) error {
		_, err := ask(ctx, "delete from apikey where id = '"+id+"';\n")
		return err
	}
	if _, err := ask(ctx, "insert into apikey ("+strings.Join(names, ", ")+") values ("+strings.Join(row, ", ")+");\n"); err != nil {
		return "", nil, giveUp(ctx, undo, err, needsKeyDokploy)
	}
	return key, undo, nil
}
