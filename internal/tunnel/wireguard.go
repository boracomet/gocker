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

// freeAddress returns the next address behind the last one given out, and begins again at the end. The address of a
// removed device rests as long as possible: the running tunnel may still know its key. The network and broadcast
// addresses and the server's own are never given out, and with doors neither are those of machines.
func freeAddress(network netip.Prefix, used map[netip.Addr]bool, last netip.Addr, doors bool) (netip.Addr, bool) {
	var lowest netip.Addr
	for a := serverAddr(network).Next(); network.Contains(a) && network.Contains(a.Next()); a = a.Next() {
		if used[a] || doors && inBlocks(network, a) {
			continue
		}
		if last.Less(a) {
			return a, true
		}
		if !lowest.IsValid() {
			lowest = a
		}
	}
	return lowest, lowest.IsValid()
}

type serverPeer struct {
	name, publicKey, preshared, address string
	servers                             bool
}

// serverFile is the server's config. No NAT and no forwarding: devices only talk to this machine. It has all addresses
// of the doors from the beginning, so that a server that comes later changes nothing here.
func serverFile(private string, network, doors netip.Prefix, port int, peers []serverPeer) string {
	addresses := fmt.Sprintf("%s/%d", serverAddr(network), network.Bits())
	if doors.IsValid() {
		for _, a := range blockAddrs(doors) {
			addresses += ", " + a.String() + "/32"
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# Written by Gocker. Replace the whole file after adding or removing a device.\n[Interface]\nPrivateKey = %s\nAddress = %s\nListenPort = %d\n",
		private, addresses, port)
	for _, p := range peers {
		fmt.Fprintf(&b, "\n# %s\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n", p.name, p.publicKey, p.preshared, p.address)
	}
	return b.String()
}

// deviceFile is a split tunnel: only the addresses of the panel and of the doors go through it, and DNS stays as it is.
func deviceFile(private, address, serverKey, preshared, endpoint string, port int, allowed string) string {
	return fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/32\n\n", private, address) + devicePeer(serverKey, preshared, endpoint, port, allowed)
}

func devicePeer(serverKey, preshared, endpoint string, port int, allowed string) string {
	return fmt.Sprintf("[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = %s\nAllowedIPs = %s\nPersistentKeepalive = %d\n",
		serverKey, preshared, net.JoinHostPort(endpoint, strconv.Itoa(port)), allowed, keepalive)
}
