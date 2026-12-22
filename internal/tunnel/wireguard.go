package tunnel

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

const (
	tunnelName     = "gocker" // of the file and the network interface on the server
	defaultNetwork = "10.77.0.0/24"
	defaultPort    = 51820
	keepalive      = 25
)

// newKey returns a WireGuard key pair in the base64 form its tools use.
func newKey() (private, public string, err error) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	// Clamped like "wg genkey" does (RFC 7748, section 5).
	b[0] &= 248
	b[31] = b[31]&127 | 64
	private = base64.StdEncoding.EncodeToString(b)
	public, err = publicKey(private)
	return private, public, err
}

// publicKey computes the public half of a private key.
func publicKey(private string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(private)
	if err != nil {
		return "", errors.New("the stored private key is not base64") // the cause would quote the key
	}
	k, err := ecdh.X25519().NewPrivateKey(b)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

func newPresharedKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.StdEncoding.EncodeToString(b)
}

func validKey(k string) bool {
	b, err := base64.StdEncoding.DecodeString(k)
	return err == nil && len(b) == 32
}

// serverAddr is the first address of the network.
func serverAddr(network netip.Prefix) netip.Addr { return network.Masked().Addr().Next() }

// freeAddress returns the lowest address no device has. The network and broadcast addresses
// and the server's own are never given out.
func freeAddress(network netip.Prefix, used map[netip.Addr]bool) (netip.Addr, bool) {
	for a := serverAddr(network).Next(); network.Contains(a) && network.Contains(a.Next()); a = a.Next() {
		if !used[a] {
			return a, true
		}
	}
	return netip.Addr{}, false
}

type serverPeer struct {
	name, publicKey, preshared, address string
}

// serverFile is the server's config. No NAT and no forwarding: devices only talk to the panel.
func serverFile(private string, network netip.Prefix, port int, peers []serverPeer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by Gocker. Replace the whole file after adding or removing a device.\n[Interface]\nPrivateKey = %s\nAddress = %s/%d\nListenPort = %d\n",
		private, serverAddr(network), network.Bits(), port)
	for _, p := range peers {
		fmt.Fprintf(&b, "\n# %s\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n", p.name, p.publicKey, p.preshared, p.address)
	}
	return b.String()
}

// deviceFile is a split tunnel: only the panel's address goes through it, and DNS stays as it is.
func deviceFile(private, address, serverKey, preshared, endpoint string, port int, server netip.Addr) string {
	return fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/32\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = %s\nAllowedIPs = %s/32\nPersistentKeepalive = %d\n",
		private, address, serverKey, preshared, net.JoinHostPort(endpoint, strconv.Itoa(port)), server, keepalive)
}
