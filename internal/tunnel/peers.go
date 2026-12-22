package tunnel

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/netip"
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

	publicKey string
}

func (s *Service) peers(ctx context.Context) ([]peer, error) {
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, name, address, created_at, public_key FROM tunnel_peers ORDER BY created_at, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []peer{}
	for rows.Next() {
		var p peer
		if err := rows.Scan(&p.ID, &p.Name, &p.Address, &p.CreatedAt, &p.publicKey); err != nil {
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
	rows, err := s.o.Store.DB.QueryContext(ctx, `SELECT id, name, public_key, preshared_enc, address FROM tunnel_peers ORDER BY created_at, name`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var peers []serverPeer
	for rows.Next() {
		var id, sealed string
		var p serverPeer
		if err := rows.Scan(&id, &p.name, &p.publicKey, &sealed, &p.address); err != nil {
			return "", err
		}
		if p.preshared, err = s.o.Store.Box.Open(presharedScope(id), sealed); err != nil {
			return "", err
		}
		// Checked again: a restored or edited database must not add lines to a file that root reads.
		addr, err := netip.ParseAddr(p.address)
		if err != nil || !network.Contains(addr) || !deviceName.MatchString(p.name) || !validKey(p.publicKey) {
			return "", fmt.Errorf("the stored device %s is damaged", id)
		}
		peers = append(peers, p)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return serverFile(private, network, t.Port, peers), nil
}

func presharedScope(id string) string { return "tunnel_peers:" + id + ":preshared_enc" }

type peerRequest struct {
	Name string `json:"name"`
	OS   string `json:"os"`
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

	s.mu.Lock()
	defer s.mu.Unlock()
	t, enabled, err := s.tunnelConfig(ctx)
	if err == nil && !enabled {
		err = errNotSetUp
	}
	if err != nil {
		return peerAnswer{}, err
	}
	private, public, err := newKey()
	if err != nil {
		return peerAnswer{}, err
	}
	psk := newPresharedKey()
	out := peerAnswer{Item: peer{ID: core.NewID("peer"), Name: name, CreatedAt: core.Now()}}
	tunnel := deviceTunnel(out.Item.ID)
	out.FileName = tunnel + ".conf"

	err = s.o.Store.Tx(ctx, func(tx *sql.Tx) error {
		addr, err := reserveAddress(ctx, tx, t, name)
		if err != nil {
			return err
		}
		out.Item.Address = addr.String()
		out.Config = deviceFile(private, out.Item.Address, t.PublicKey, psk, t.Endpoint, t.Port, t.server())
		if out.QR, err = qrDataURI(out.Config); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO tunnel_peers (id, name, public_key, preshared_enc, address, created_by, created_at) VALUES (?,?,?,?,?,?,?)`,
			out.Item.ID, name, public, s.o.Store.Box.Seal(presharedScope(out.Item.ID), psk), out.Item.Address, user.UserID, out.Item.CreatedAt)
		return err
	})
	if err != nil {
		return peerAnswer{}, err
	}
	s.o.Audit.Record(ctx, user, "tunnel.peer.create", "tunnel_peer", out.Item.ID, map[string]any{"name": name, "address": out.Item.Address})
	out.Steps = s.peerSteps(in.OS, t, tunnel, pageLink(c, devicesPage))
	return out, nil
}

// reserveAddress finds the lowest free address. It runs in the transaction that inserts the device.
func reserveAddress(ctx context.Context, tx *sql.Tx, t tunnelSettings, name string) (netip.Addr, error) {
	network, err := netip.ParsePrefix(t.Network)
	if err != nil {
		return netip.Addr{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT name, address FROM tunnel_peers`)
	if err != nil {
		return netip.Addr{}, err
	}
	defer rows.Close()
	used := map[netip.Addr]bool{}
	for rows.Next() {
		var n, a string
		if err := rows.Scan(&n, &a); err != nil {
			return netip.Addr{}, err
		}
		if strings.EqualFold(n, name) {
			return netip.Addr{}, errPeerExists
		}
		ip, err := netip.ParseAddr(a)
		if err != nil {
			return netip.Addr{}, err
		}
		used[ip] = true
	}
	if err := rows.Err(); err != nil {
		return netip.Addr{}, err
	}
	addr, ok := freeAddress(network, used)
	if !ok || len(used) >= maxPeers {
		return netip.Addr{}, errNoAddress
	}
	return addr, nil
}

func qrDataURI(text string) (string, error) {
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG()), nil
}

func (s *Service) removePeer(c *gin.Context) {
	ctx, id := c.Request.Context(), c.Param("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	var name string
	err := s.o.Store.DB.QueryRowContext(ctx, `DELETE FROM tunnel_peers WHERE id = ? RETURNING name`, id).Scan(&name)
	if err != nil {
		httpx.Fail(c, store.NotFound(err))
		return
	}
	s.o.Audit.Record(ctx, httpx.User(c), "tunnel.peer.delete", "tunnel_peer", id, map[string]any{"name": name})
	httpx.OK(c, gin.H{"steps": []Step{afterRemoveStep(pageLink(c, devicesPage))}})
}
