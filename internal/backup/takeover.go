package backup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

// When a standby takes over, nothing is moved. The machine that failed becomes a server of the new panel, one that does
// not answer at the moment. So nobody decides over its apps and their data behind anybody's back: copies on other
// machines go on, and when the old machine comes back everything on it is there again, as it was.

var textNotStarted = core.T(
	"It ran without a container on the machine that failed, so nothing of it is here. It can be published here from its source.",
	"Çöken makinede konteynersiz çalışıyordu, bu yüzden burada hiçbir şeyi yok. Kaynağından burada yeniden yayınlanabilir.")

// takeOver changes the database so that it fits. keys gets the key of the server that this machine was until now: what
// follows in settleIn makes that one the machine of the panel. After this no app belongs to the panel's machine except
// those without containers, which settleIn stops.
func takeOver(do func(string, ...any) error, each func(string, func(id, text string) error) error, m *manifest, a *arrival, keys *[]string) error {
	var b standby
	if err := each(`SELECT key, value FROM settings WHERE key='`+settingStandby+`'`, func(_, v string) error { return json.Unmarshal([]byte(v), &b) }); err != nil {
		return err
	}
	if b.Server == "" || b.HostKey == "" {
		return errors.New("the copy does not say where the panel was")
	}
	old, here, names := "", "", map[string]bool{}
	if err := each(`SELECT id, host_key FROM servers`, func(id, key string) error {
		if bareKey(key) == bareKey(b.HostKey) {
			old = id // it was in the list already
		}
		if id == b.Server {
			here = bareKey(key)
		}
		return nil
	}); err != nil {
		return err
	}
	if here == "" {
		return errors.New("the copy does not know this machine")
	}
	*keys = append(slices.Clone(*keys), here)
	if err := each(`SELECT id, name FROM servers`, func(_, name string) error { names[name] = true; return nil }); err != nil {
		return err
	}
	if old == "" {
		old = core.NewID("srv")
		base := b.Name
		if base == "" {
			base = b.Host
		}
		name := base
		for n := 2; names[name]; n++ {
			name = fmt.Sprintf("%s %d", base, n)
		}
		addrs := []string{}
		if ip, err := netip.ParseAddr(b.Host); err == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
			addrs = append(addrs, ip.String())
		}
		raw, _ := json.Marshal(addrs)
		if err := do(`INSERT INTO servers (id, name, host, port, username, host_key, direct, addrs, created_at) VALUES (?,?,?,?,?,?,?,?,?)`,
			old, name, b.Host, b.Port, b.User, b.HostKey, b.Direct, string(raw), core.Now()); err != nil {
			return err
		}
	}
	a.Old = old
	if err := each(`SELECT id, desired FROM apps WHERE server_id='' AND driver='`+core.DriverProcess+`'`, func(id, desired string) error {
		if desired == core.StateRunning {
			a.Apps = append(a.Apps, arrivedApp{movedApp: movedApp{ID: id, Run: true}, State: "failed", Error: textNotStarted})
		}
		return nil
	}); err != nil {
		return err
	}
	if err := each(`SELECT id, also_on FROM apps WHERE also_on<>''`, func(app, on string) error {
		list := core.Tags(on).List()
		for i := range list {
			if list[i] == core.OnPanel {
				list[i] = old
			}
		}
		return do(`UPDATE apps SET also_on=? WHERE id=?`, strings.Join(list, ","), app)
	}); err != nil {
		return err
	}
	for _, q := range []string{
		`UPDATE apps SET server_id=? WHERE server_id='' AND driver<>'` + core.DriverProcess + `'`,
		`UPDATE deployments SET server_id=? WHERE server_id='' AND app_id IN (SELECT id FROM apps WHERE driver<>'` + core.DriverProcess + `')`,
		`UPDATE left_behind SET server_id=? WHERE server_id=''`,
		`UPDATE rent_orders SET server_id=? WHERE server_id=''`, // the panel ran on a server it had opened itself
		// The addresses in the tunnel stay, and lead to the same machines as before.
		`DELETE FROM tunnel_places WHERE server_id=?`,
		`UPDATE tunnel_places SET server_id=? WHERE server_id=''`,
		`UPDATE tunnel_doors SET server_id=? WHERE server_id='' AND kind<>'app'`,
		`DELETE FROM tunnel_own WHERE server_id=?`,
	} {
		if err := do(q, old); err != nil {
			return err
		}
	}
	// The tunnel of the panel comes to this machine now, and both would have a way to the same devices.
	if err := do(`DELETE FROM tunnel_own WHERE server_id=?`, b.Server); err != nil {
		return err
	}
	// These visitors come through this machine from now on, and it has none of the certificates yet.
	if err := do(`UPDATE domains SET status='pending', last_error='' WHERE app_id IN (SELECT id FROM apps WHERE also_on<>'' OR server_id=? OR
		server_id IN (SELECT id FROM servers WHERE direct=0))`, b.Server); err != nil {
		return err
	}
	if err := do(`DELETE FROM settings WHERE key IN (?, ?)`, settingStandby, settingReplaced); err != nil {
		return err
	}
	raw, err := json.Marshal(replaced{Hash: b.Hash, At: core.Now()})
	if err != nil {
		return err
	}
	return do(`INSERT INTO settings (key, value) VALUES (?, ?)`, settingReplaced, string(raw))
}

// tookOver tells people what happened, and lets the names that Gocker looks after lead here.
func (s *Service) tookOver(ctx context.Context, a arrival) {
	waiting := 0
	apps, err := s.st.Apps(ctx)
	logIf("apps not read", err)
	for _, app := range apps {
		if app.ServerID == a.Old && len(app.Others()) == 0 {
			waiting++
			continue // it is where it was
		}
		if s.o.Arrived != nil {
			s.o.Arrived(app)
			if !sleep(ctx, s.tm.look/4) { // one after another
				return
			}
		}
	}
	if s.o.Notify == nil {
		return
	}
	body := core.Tf("%s gave no sign of life any more. The panel, its settings and everything on other machines go on from here.", "%s artık yaşam işareti vermiyordu. Panel, ayarları ve başka makinelerdeki her şey buradan sürüyor.", a.From)
	if waiting > 0 {
		body = core.Join(" ", body, core.Tf("Apps that run only there and wait for it: %d. When it comes back, they are looked after from here, with all their data.",
			"Yalnızca orada çalışan ve onu bekleyen uygulama sayısı: %d. Geri geldiğinde, tüm verileriyle birlikte buradan yönetilirler.", waiting))
	}
	if a.Wall {
		body = core.Join(" ", body, core.T("The firewall for ports is off here: its rules were made for the other machine.", "Port kuralları burada kapalı: onlar öteki makine için yazılmıştı."))
	}
	s.o.Notify.Notify(ctx, core.Event{Kind: core.EventServerDown, Severity: core.SeverityCritical, Link: "/settings",
		Title: core.T("The standby panel took over", "Yedek panel devraldı"), Body: body})
}

// OnServer tells that a server cannot be taken out of the list, because the standby is there.
func (s *Service) OnServer(ctx context.Context, server string) error {
	b, on, err := s.standby(ctx)
	if err != nil || !on || b.Server != server {
		return err
	}
	return core.Conflict("standby_there", core.T("The standby panel is on this server. End it first, under Settings → Panel.", "Yedek panel bu sunucuda. Önce Ayarlar → Panel bölümünden onu kaldırın."))
}
