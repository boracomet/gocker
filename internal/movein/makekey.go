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
	"strconv"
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

// NeedsKey asks a person for a key, because of err.
func NeedsKey(panel string, err error) error {
	why := needsKeyDokploy
	if panel == Coolify {
		why = needsKeyCoolify
	}
	return core.Conflict("needs_key", why).With(err)
}

func severalTeams(names []string) error {
	return core.Conflict("several_teams", core.Tf(
		"The apps in the old panel belong to several teams: %s. A key sees only one of them, and the others would stand still. Move all apps into one team there first.",
		"Eski paneldeki uygulamalar birden çok ekibe ait: %s. Bir anahtar yalnızca birini görür, ötekiler dururdu. Önce orada bütün uygulamaları tek ekibe taşıyın.", some(names)))
}

// Trace is what a key of ours changes in the old panel. It is written down before anything is changed, because Gocker or
// the machine may stop before it is taken back.
type Trace struct {
	Mark   string `json:"mark"`   // the fingerprint of the key, or its number in the list of the old panel. Never the key
	Closed bool   `json:"closed"` // the API of Coolify was switched off
	Opened bool   `json:"opened"` // our command to switch it on is known to have worked
	At     int64  `json:"at"`     // in seconds. Containers have the clock of their machine
}

const (
	makeTime = 60   // seconds after which a command that was sent off does nothing any more
	settled  = 90   // and after which nothing of it can still be on its way
	keyLife  = 3600 // seconds
)

// MakeKey makes a key for the API of a panel on this machine that lives for an hour. Whatever is written by note has to be
// taken back with TakeBack, also after an error. Only a fingerprint of the key goes into the old panel, where commands
// can be seen by others.
func MakeKey(ctx context.Context, e Engine, f Found, note func(Trace) error) (string, error) {
	if f.Panel == Coolify {
		return coolifyKey(ctx, e, f, note)
	}
	return dokployKeyFor(ctx, e, f, note)
}

// TakeBack deletes a key of ours and switches the API of Coolify off again if it was. It is not done as long as the
// command that makes the key could still be on its way.
func TakeBack(ctx context.Context, e Engine, f Found, t Trace) (done bool, err error) {
	gone := 0
	if f.Panel == Coolify {
		gone, err = coolifyBack(ctx, e, f, t)
	} else {
		gone, err = dokployBack(ctx, e, f, t)
	}
	past := time.Now().Unix() - t.At // below 0 when the clock was wrong before the machine started again
	return err == nil && (gone > 0 || t.Opened || max(past, -past) > settled), err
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
	// The key and the switch come together or not at all, so the key tells later who switched it on.
	coolifyMake = `$k = Illuminate\Support\Facades\DB::transaction(function () { throw_if(now()->timestamp > %d, RuntimeException::class, "too late"); ` +
		`$k = App\Models\User::findOrFail(%s)->tokens()->make(); ` +
		`$k->forceFill(["name" => "Gocker", "token" => "%s", "abilities" => ["read", "read:sensitive"], "team_id" => %s, "expires_at" => now()->addHour()])->save(); %sreturn $k; }); ` +
		`echo "GOCKER<".json_encode(["id" => (string) $k->id]).">";`
	coolifyOpen = `App\Models\InstanceSettings::first()->update(["is_api_enabled" => true]); `
	// Coolify does not say who switched its API on. It stays on when somebody made a key since then, or changed the
	// settings and uses an older key: then a person needs it.
	coolifyClose = `if ($n > 0 || %t) { $s = App\Models\InstanceSettings::first(); $q = fn ($c, $at) => Laravel\Sanctum\PersonalAccessToken::where($c, ">=", now()->setTimestamp($at))->exists(); ` +
		`$kept = $q("created_at", %d) || (strtotime((string) $s->getRawOriginal("updated_at")) > %[3]d && $q("last_used_at", %[3]d)); ` +
		`if ($s->is_api_enabled && !$kept) { $s->update(["is_api_enabled" => false]); } } `
	coolifyDrop = `$n = Illuminate\Support\Facades\DB::transaction(function () { $n = Laravel\Sanctum\PersonalAccessToken::where("token", "%s")->delete(); %sreturn $n; }); ` +
		`echo "GOCKER<".json_encode(["gone" => $n]).">";`
)

var digits = lazyre.New(`^\d{1,18}$`)

func coolifyKey(ctx context.Context, e Engine, f Found, note func(Trace) error) (string, error) {
	var is struct {
		User, Team, Only string
		On               bool
	}
	if err := tinker(ctx, e, f, coolifyAsk, &is); err != nil {
		return "", NeedsKey(Coolify, err)
	}
	if !digits.MatchString(is.User) || !digits.MatchString(is.Team) {
		return "", NeedsKey(Coolify, errors.New("movein: nobody owns this server in Coolify"))
	}
	secret := newKey(48)
	sum := sha256.Sum256([]byte(secret))
	t := Trace{Mark: hex.EncodeToString(sum[:]), Closed: !is.On, At: time.Now().Unix()}
	if err := note(t); err != nil {
		return "", err
	}
	open := ""
	if t.Closed {
		open = coolifyOpen
	}
	var made struct{ ID string }
	err := tinker(ctx, e, f, fmt.Sprintf(coolifyMake, t.At+makeTime, is.User, t.Mark, is.Team, open), &made)
	if err == nil && !digits.MatchString(made.ID) {
		err = errors.New("movein: Coolify made no key")
	}
	if err != nil {
		return "", NeedsKey(Coolify, err)
	}
	t.Opened = t.Closed
	if err := note(t); err != nil {
		return "", err
	}
	key := made.ID + "|" + secret
	if only := strings.TrimSpace(is.Only); only != "" && only != "0.0.0.0" && !welcome(ctx, f.Address, key) {
		return "", errAddresses
	}
	return key, nil
}

func coolifyBack(ctx context.Context, e Engine, f Found, t Trace) (int, error) {
	shut := ""
	if t.Closed {
		// Without our key it was never switched on by us, unless Coolify has cleared the key away after its hour.
		ours := t.Opened || time.Now().Unix() > t.At+keyLife
		shut = fmt.Sprintf(coolifyClose, ours, t.At, t.At+settled)
	}
	var is struct{ Gone int }
	err := tinker(ctx, e, f, fmt.Sprintf(coolifyDrop, t.Mark, shut), &is)
	return is.Gone, err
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

func askDokploy(ctx context.Context, e Engine, f Found, sql string) (string, error) {
	return e.AskNeighbor(ctx, f.database, strings.NewReader(sql), "psql", "-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1",
		"-U", cmp.Or(f.login[0], "dokploy"), "-d", cmp.Or(f.login[1], "dokploy"))
}

func dokployKeyFor(ctx context.Context, e Engine, f Found, note func(Trace) error) (string, error) {
	fail := func(err error) (string, error) { return "", NeedsKey(Dokploy, err) }
	if f.database == "" {
		return fail(errors.New("movein: the database of Dokploy does not run here"))
	}
	said, err := askDokploy(ctx, e, f, dokployAsk)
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
		return "", severalTeams(busy)
	}
	if !plainID.MatchString(group) || !plainID.MatchString(user) || !columns["key"] {
		return fail(errors.New("movein: the database of Dokploy looks different"))
	}
	key, t := newKey(64), Trace{Mark: "gocker" + core.NewSecret(10), At: time.Now().Unix()}
	sum := sha256.Sum256([]byte(key))
	const now = "(now() at time zone 'utc')"
	values := map[string]string{
		"id": "'" + t.Mark + "'", "name": "'Gocker'", "key": "'" + base64.RawURLEncoding.EncodeToString(sum[:]) + "'",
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
	if err := note(t); err != nil {
		return "", err
	}
	said, err = askDokploy(ctx, e, f, fmt.Sprintf("insert into apikey (%s) select %s where now() <= to_timestamp(%d) returning id;\n",
		strings.Join(names, ", "), strings.Join(row, ", "), t.At+makeTime))
	if err == nil && !strings.Contains(said, t.Mark) {
		err = errors.New("movein: Dokploy made no key")
	}
	if err != nil {
		return fail(err)
	}
	return key, nil
}

func dokployBack(ctx context.Context, e Engine, f Found, t Trace) (int, error) {
	if f.database == "" {
		return 0, errors.New("movein: the database of Dokploy does not run here")
	}
	if !plainID.MatchString(t.Mark) {
		return 0, errors.New("movein: this is no key of ours")
	}
	said, err := askDokploy(ctx, e, f, "with gone as (delete from apikey where id = '"+t.Mark+"' returning id) select count(*) from gone;\n")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(said))
}
