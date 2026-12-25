package tunnel

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"rsc.io/qr"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/httpx"
	"github.com/boracomet/gocker/internal/store"
)

const maxPeers = 250

// deviceTunnel is what the tunnel is called on a device; its file has the same name. Every device entry gets
// its own, so a second server, a second download or a Gocker on the device itself never replaces a file. The
// WireGuard apps refuse names longer than 15 characters, so the device's own name is not part of it.
func deviceTunnel(id string) string {
	_, random, _ := strings.Cut(id, "_")
	return tunnelName + "-" + random[:min(4, len(random))]
}

type peer struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Address       string `json:"address"`
	CreatedAt     int64  `json:"createdAt"`
	LastHandshake int64  `json:"lastHandshake"` // 0 = never, or not known: reading it needs administrator rights
	Servers       bool   `json:"servers"`       // may use the doors to the servers

	publicKey string
	knows     string // where its file leads besides the panel: "", or knowsDoors and a word for every ownTunnel
}

const knowsDoors = "doors"

func (s *Service) peers(ctx context.Context) ([]peer, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, name, address, created_at, public_key, servers, knows FROM tunnel_peers ORDER BY created_at, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []peer{}
	for rows.Next() {
		var p peer
		if err := rows.Scan(&p.ID, &p.Name, &p.Address, &p.CreatedAt, &p.publicKey, &p.Servers, &p.knows); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// renderServer builds the server's config with every device in it.
func (s *Service) renderServer(ctx context.Context, t tunnelSettings) (string, error) {
	network, err := netip.ParsePrefix(t.Network)
	if err != nil {
		return "", err
	}
	private, err := s.o.Store.SecretSetting(ctx, privateKeyKey)
	if err != nil {
		return "", err
	}
	peers, err := s.serverPeers(ctx, network)
	if err != nil {
		return "", err
	}
	addrs := make([]netip.Addr, len(peers))
	for i, p := range peers {
		addrs[i] = netip.MustParseAddr(p.address)
	}
	doors, _ := roomForDoors(network, addrs)
	return serverFile(private, network, doors, t.Port, peers), nil
}

// serverPeers are all devices as they stand in the settings of a server.
func (s *Service) serverPeers(ctx context.Context, network netip.Prefix) ([]serverPeer, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, name, public_key, preshared_enc, address, servers FROM tunnel_peers ORDER BY created_at, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var peers []serverPeer
	for rows.Next() {
		var id, sealed string
		var p serverPeer
		if err := rows.Scan(&id, &p.name, &p.publicKey, &sealed, &p.address, &p.servers); err != nil {
			return nil, err
		}
		if p.preshared, err = s.o.Store.Box.Open(presharedScope(id), sealed); err != nil {
			return nil, err
		}
		// Checked again: a restored or edited database must not add lines to a file that root reads.
		addr, err := netip.ParseAddr(p.address)
		if err != nil || !network.Contains(addr) || !deviceName.MatchString(p.name) || !validKey(p.publicKey) {
			return nil, fmt.Errorf("the stored device %s is damaged", id)
		}
		p.address = addr.String()
		peers = append(peers, p)
	}
	return peers, rows.Err()
}

func presharedScope(id string) string { return "tunnel_peers:" + id + ":preshared_enc" }

type peerRequest struct {
	Name    string `json:"name"`
	OS      string `json:"os"`
	Servers bool   `json:"servers"`
}

type peerAnswer struct {
	Item     peer   `json:"item"`
	Config   string `json:"config"`
	QR       string `json:"qr"`
	FileName string `json:"fileName"`
	Steps    []Step `json:"steps"`
}

func (s *Service) addPeer(c *gin.Context) {
	var in peerRequest
	if !httpx.Bind(c, &in) {
		return
	}
	out, err := s.newPeer(c, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, out)
}

// newPeer creates a device. Its private key lives only in the answer.
func (s *Service) newPeer(c *gin.Context, in peerRequest) (peerAnswer, error) {
	ctx, user := c.Request.Context(), httpx.User(c)
	name := strings.TrimSpace(in.Name)
	if !deviceName.MatchString(name) {
		return peerAnswer{}, errPeerName
	}
	if !deviceOS(in.OS) {
		return peerAnswer{}, errOS
	}
	if in.Servers && (!user.Can(core.CapAll) || user.TokenID != "") {
		return peerAnswer{}, errOwnersServers
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	t, enabled, err := s.tunnelConfig(ctx)
	if err == nil && !enabled {
		err = errNotSetUp
	}
	if err != nil {
		return peerAnswer{}, err
	}
	item := peer{ID: core.NewID("peer"), Name: name, CreatedAt: core.Now(), Servers: in.Servers}
	tunnel := deviceTunnel(item.ID)
	out, err := s.issue(ctx, t, item, tunnel, func(tx *sql.Tx, p peer, preshared string) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO tunnel_peers (id, name, public_key, preshared_enc, address, created_by, created_at, servers, knows) VALUES (?,?,?,?,?,?,?,?,?)`,
			p.ID, p.Name, p.publicKey, preshared, p.Address, user.UserID, p.CreatedAt, p.Servers, p.knows)
		return err
	})
	if err != nil {
		return peerAnswer{}, err
	}
	s.o.Audit.Record(ctx, user, "tunnel.peer.create", "tunnel_peer", out.Item.ID, map[string]any{"name": name, "address": out.Item.Address, "servers": in.Servers})
	if err := s.reload(context.WithoutCancel(ctx)); err != nil {
		slog.Error("the doors do not know the new device yet", "err", err) // its settings are shown only now
	}
	out.Steps = s.peerSteps(in.OS, t, tunnel, pageLink(c, devicesPage), s.tellOwnSteps(ctx, in.Servers))
	return out, nil
}

// issue gives a device a key, an address and its settings, and stores with save what belongs into the database. s.mu
// is held.
func (s *Service) issue(ctx context.Context, t tunnelSettings, item peer, tunnel string, save func(tx *sql.Tx, p peer, preshared string) error) (peerAnswer, error) {
	private, public, err := newKey()
	if err != nil {
		return peerAnswer{}, err
	}
	psk := newPresharedKey()
	var owns []ownTunnel
	if item.Servers {
		if owns, err = s.readyOwns(ctx, t); err != nil {
			return peerAnswer{}, err
		}
	}
	out := peerAnswer{Item: item, FileName: tunnel + ".conf"}
	err = s.o.Store.Tx(ctx, func(tx *sql.Tx) error {
		addr, network, doors, err := reserveAddress(ctx, tx, t, item)
		if err != nil {
			return err
		}
		out.Item.Address, out.Item.publicKey, out.Item.knows = addr.String(), public, ""
		out.Config = deviceFile(private, out.Item.Address, t.PublicKey, psk, t.Endpoint, t.Port, allowedIPs(network, doors))
		if doors.IsValid() {
			out.Item.knows = knowsDoors
			for _, o := range owns {
				key, err := pairKey(psk, o.serverID)
				if err != nil {
					return err
				}
				out.Config += "\n" + devicePeer(o.publicKey, key, o.endpoint, o.port, o.address.String()+"/32")
				out.Item.knows += " " + o.word()
			}
		}
		if out.QR, err = qrDataURI(out.Config); err != nil {
			return err
		}
		return save(tx, out.Item, s.o.Store.Box.Seal(presharedScope(item.ID), psk))
	})
	if err != nil {
		return peerAnswer{}, err
	}
	return out, nil
}

// renewPeer gives a device a new key and a new address. With the old address the lost key would keep every right until
// the tunnel forgets it.
func (s *Service) renewPeer(c *gin.Context) {
	var in struct {
		OS string `json:"os"`
	}
	if !httpx.Bind(c, &in) {
		return
	}
	out, err := s.renew(c, c.Param("id"), in.OS)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, out)
}

func (s *Service) renew(c *gin.Context, id, os string) (peerAnswer, error) {
	ctx, user := c.Request.Context(), httpx.User(c)
	if !deviceOS(os) {
		return peerAnswer{}, errOS
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, enabled, err := s.tunnelConfig(ctx)
	if err == nil && !enabled {
		err = errNotSetUp
	}
	if err != nil {
		return peerAnswer{}, err
	}
	peers, err := s.peers(ctx)
	if err != nil {
		return peerAnswer{}, err
	}
	i := slices.IndexFunc(peers, func(p peer) bool { return p.ID == id })
	if i < 0 {
		return peerAnswer{}, core.ErrNotFound
	}
	// Another name than the old one: the apps refuse to have two of the same, and the old one is needed a little longer.
	tunnel := deviceTunnel(core.NewID("peer"))
	out, err := s.issue(ctx, t, peers[i], tunnel, func(tx *sql.Tx, p peer, preshared string) error {
		_, err := tx.ExecContext(ctx, `UPDATE tunnel_peers SET public_key = ?, preshared_enc = ?, address = ?, knows = ? WHERE id = ?`, p.publicKey, preshared, p.Address, p.knows, p.ID)
		return err
	})
	if err != nil {
		return peerAnswer{}, err
	}
	out.Item.LastHandshake = 0
	s.o.Audit.Record(ctx, user, "tunnel.peer.renew", "tunnel_peer", id, map[string]any{"name": out.Item.Name, "address": out.Item.Address})
	if err := s.reload(context.WithoutCancel(ctx)); err != nil { // the old address opens no door any more
		slog.Error("the doors do not know the new address of a device yet", "err", err)
	}
	out.Steps = s.renewSteps(os, t, tunnel, pageLink(c, devicesPage), s.tellOwnSteps(ctx, out.Item.Servers))
	return out, nil
}

const lastAddressKey = "tunnel.last_address" // that a device got

// reserveAddress finds an address for a new device and tells which block it can reach the doors at, if any. It runs in
// the transaction that stores the device. One that is there already never gets its old address.
func reserveAddress(ctx context.Context, tx *sql.Tx, t tunnelSettings, item peer) (addr netip.Addr, network, doors netip.Prefix, err error) {
	fail := func(err error) (netip.Addr, netip.Prefix, netip.Prefix, error) {
		return netip.Addr{}, network, netip.Prefix{}, err
	}
	if network, err = netip.ParsePrefix(t.Network); err != nil {
		return fail(err)
	}
	var last netip.Addr
	var saved string
	if err := tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, lastAddressKey).Scan(&saved); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fail(err)
	} else if err == nil {
		_ = json.Unmarshal([]byte(saved), &last) // unreadable: begin at the front
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, name, address FROM tunnel_peers`)
	if err != nil {
		return fail(err)
	}
	defer rows.Close()
	used, limit := map[netip.Addr]bool{}, maxPeers
	for rows.Next() {
		var id, n, a string
		if err := rows.Scan(&id, &n, &a); err != nil {
			return fail(err)
		}
		if id == item.ID {
			limit++
		} else if strings.EqualFold(n, item.Name) {
			return fail(errPeerExists)
		}
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return fail(err)
		}
		used[ip] = true
	}
	if err := rows.Err(); err != nil {
		return fail(err)
	}
	doors, room := roomForDoors(network, slices.Collect(maps.Keys(used)))
	addr, ok := freeAddress(network, used, last, room)
	if !ok || len(used) >= limit {
		return fail(errNoAddress)
	}
	raw, err := json.Marshal(addr)
	if err != nil {
		return fail(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, lastAddressKey, string(raw)); err != nil {
		return fail(err)
	}
	return addr, network, doors, nil
}

// markLast is for a tunnel from before the last address was written down: the highest one stands for it. Otherwise the
// next device would get the address of one that is removed now.
func (s *Service) markLast(ctx context.Context) error {
	var last netip.Addr
	for ip := range s.inside.Load().devices {
		if last.Less(ip) {
			last = ip
		}
	}
	if !last.IsValid() {
		return nil
	}
	raw, err := json.Marshal(last)
	if err != nil {
		return err
	}
	_, err = s.o.Store.DB.ExecContext(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`, lastAddressKey, string(raw))
	return err
}

const maxQR = 1500 // characters; the camera of a phone does not read a finer code from a screen

// qrDataURI is empty when the text is too long for a code.
func qrDataURI(text string) (string, error) {
	if len(text) > maxQR {
		return "", nil
	}
	level := qr.M
	if len(text) > 600 {
		level = qr.L // larger dots; a screen has no stains
	}
	code, err := qr.Encode(text, level)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()), nil
}

func (s *Service) removePeer(c *gin.Context) {
	ctx, id := context.WithoutCancel(c.Request.Context()), c.Param("id") // whoever hangs up now has removed it nevertheless
	s.mu.Lock()
	defer s.mu.Unlock()
	var name string
	var servers bool
	err := s.o.Store.DB.QueryRowContext(ctx, `DELETE FROM tunnel_peers WHERE id = ? RETURNING name, servers`, id).Scan(&name, &servers)
	if err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.peer.delete", "tunnel_peer", id, map[string]any{"name": name})
	if err := s.reload(ctx); err != nil { // shuts it out of the doors at once
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, gin.H{"steps": append([]Step{afterRemoveStep(pageLink(c, devicesPage))}, s.tellOwnSteps(ctx, servers)...)})
}
