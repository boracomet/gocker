package tunnel

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"strings"
)

// pairKey is the preshared key between a device and one server. The server cannot tell from it what another one has.
func pairKey(preshared, serverID string) (string, error) {
	key, err := base64.StdEncoding.DecodeString(preshared)
	if err != nil || len(key) != 32 {
		return "", fmt.Errorf("a stored preshared key is damaged") // the cause would quote the key
	}
	h := hmac.New(sha256.New, key)
	h.Write([]byte(serverID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}

// ownFile is what follows the private key in the settings of such a server.
func ownFile(address netip.Addr, port int, peers []serverPeer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Address = %s/32\nListenPort = %d\n", address, port)
	for _, p := range peers {
		fmt.Fprintf(&b, "\n# %s\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n", p.name, p.publicKey, p.preshared, p.address)
	}
	return b.String()
}

// fingerprint is a short name for settings. It tells nothing about the keys in them.
func fingerprint(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:8])
}

// ownSetup makes the interface wg-gocker, because a standby panel on that server needs the name gocker. It runs as root
// on a Linux server. The private key is made there and never shown. It can run again at any time: open connections go on
// when only the devices are others.
const ownSetup = `say() { printf 'gocker-%s=%s\n' "$1" "$2"; }
stop() { echo "$2"; say problem "$1"; exit 1; }
[ "$(uname -s)" = Linux ] || stop system "This works on Linux only."
[ "$(id -u)" = 0 ] || stop root "Run this as an administrator, for example with sudo."
etc=$root/etc/wireguard conf=$root/etc/wireguard/wg-gocker.conf key=$root/etc/wireguard/wg-gocker.key
lib=$root/var/lib/gocker-tunnel state=$root/var/lib/gocker-tunnel/state
kept() { sed -n "s/^$1=//p" "$state" 2>/dev/null; }
up() { [ -e "$root/sys/class/net/wg-gocker" ]; }
owner=$(kept owner) before=$(kept port)
if [ -n "$owner" ]; then [ "$owner" = "$id" ]; else [ ! -e "$conf" ]; fi || stop other "Another panel made a tunnel here."
if ip -o addr show 2>/dev/null | grep -qF " $panel/"; then stop panel "The tunnel of the panel is on this machine."; fi
if [ -d "$root/run/systemd/system" ]; then init=systemd
elif command -v rc-service >/dev/null 2>&1; then init=openrc
else stop init "This system starts its services in a way Gocker does not know."; fi

if ! command -v wg-quick >/dev/null 2>&1; then
  echo "Installing WireGuard"
  if command -v apt-get >/dev/null 2>&1; then apt-get update; DEBIAN_FRONTEND=noninteractive apt-get install -y wireguard-tools
  elif command -v dnf >/dev/null 2>&1; then dnf install -y wireguard-tools
  elif command -v zypper >/dev/null 2>&1; then zypper --non-interactive install wireguard-tools
  elif command -v pacman >/dev/null 2>&1; then pacman -S --noconfirm --needed wireguard-tools
  elif command -v apk >/dev/null 2>&1; then apk add wireguard-tools
  fi
  command -v wg-quick >/dev/null 2>&1 || stop install "WireGuard was not installed."
fi

if [ "$(wg show wg-gocker listen-port 2>/dev/null)" != "$port" ]; then
  if cat "$root/proc/net/udp" "$root/proc/net/udp6" 2>/dev/null | awk -v p="$(printf ':%04X' "$port")" '$2 ~ (p "$") { used = 1 } END { exit !used }'; then
    stop port "Another program already uses UDP port $port."
  fi
fi

mkdir -p "$etc" "$lib" && chmod 755 "$lib" || stop write "A folder could not be made."
if [ ! -s "$key" ]; then wg genkey > "$key.new" && mv -f "$key.new" "$key" || stop write "No key could be made."; fi
public=$(wg pubkey < "$key") || stop write "The key could not be read."
note() {
  printf 'owner=%s\nport=%s\nkey=%s\nmark=%s\n' "$id" "$port" "$public" "$1" > "$state.new" && chmod 644 "$state.new" && mv -f "$state.new" "$state"
}

if [ -n "$before" ] && [ "$before" != "$port" ]; then
  if command -v ufw >/dev/null 2>&1; then ufw delete allow "$before/udp"; fi
  if command -v firewall-cmd >/dev/null 2>&1; then firewall-cmd --remove-port="$before/udp"; firewall-cmd --permanent --remove-port="$before/udp"; fi
fi
note '' || stop write "The settings could not be saved."
{ printf '[Interface]\nPrivateKey = '; cat "$key"; printf '%s' "$settings"; } > "$conf.new" && mv -f "$conf.new" "$conf" || stop write "The settings could not be saved."

if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -q '^Status: active'; then
  ufw allow "$port/udp"; ufw allow in on wg-gocker
fi
if command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
  for keep in '' --permanent; do
    firewall-cmd $keep --add-port="$port/udp"; firewall-cmd $keep --zone=trusted --change-interface=wg-gocker
  done
fi

if [ $init = systemd ]; then systemctl enable wg-quick@wg-gocker
else ln -sf /etc/init.d/wg-quick "$root/etc/init.d/wg-quick.wg-gocker"; rc-update add wg-quick.wg-gocker; fi
if up && ip -o addr show dev wg-gocker 2>/dev/null | grep -qF " $addr/"; then
  new=$(mktemp) || stop write "The settings could not be saved."
  wg-quick strip wg-gocker > "$new" && wg syncconf wg-gocker "$new"; bad=$?
  rm -f "$new"
  [ $bad = 0 ] || stop start "The tunnel did not take the new settings."
  # Only a start makes the ways to the devices, so those of new ones are added here.
  for d in $devices; do ip -4 route replace "$d/32" dev wg-gocker || stop start "There is no way to a device."; done
else
  if [ $init = systemd ]; then
    if up; then wg-quick down wg-gocker; fi
    systemctl restart wg-quick@wg-gocker
  else rc-service wg-quick.wg-gocker restart; fi
  up || stop start "The tunnel did not start."
fi
note "$mark" || stop write "The settings could not be saved."
say key "$public"; say mark "$mark"
echo "Done."`

// ownEnd takes all of it away again. It is also one line for people, so it has no single quote and no line break.
const ownEnd = `systemctl disable --now wg-quick@wg-gocker 2>/dev/null; ` +
	`if [ -e $root/etc/init.d/wg-quick.wg-gocker ]; then rc-service wg-quick.wg-gocker stop; rc-update del wg-quick.wg-gocker; rm -f $root/etc/init.d/wg-quick.wg-gocker; fi; ` +
	`p=$(sed -n "s/^port=//p" $root/var/lib/gocker-tunnel/state 2>/dev/null); ` +
	`if command -v ufw >/dev/null 2>&1; then ufw delete allow in on wg-gocker; [ -z "$p" ] || ufw delete allow "$p/udp"; fi; ` +
	`if command -v firewall-cmd >/dev/null 2>&1; then for k in "" --permanent; do firewall-cmd $k --zone=trusted --remove-interface=wg-gocker; [ -z "$p" ] || firewall-cmd $k --remove-port="$p/udp"; done; fi; ` +
	`if [ -e $root/sys/class/net/wg-gocker ]; then ip link del wg-gocker; fi; ` + // started by hand
	`rm -f $root/etc/wireguard/wg-gocker.conf $root/etc/wireguard/wg-gocker.key; rm -rf $root/var/lib/gocker-tunnel; ` +
	`if [ -e $root/sys/class/net/wg-gocker ]; then echo "The tunnel is still on."; exit 1; else echo "Done."; fi`

// ownLook tells what a server knows about its tunnel, to every account there, and whether a script waits for a person.
func ownLook(id string) string {
	return ownShell + `cat "$root/var/lib/gocker-tunnel/state" 2>/dev/null
[ ! -e "$root/sys/class/net/wg-gocker" ] || echo up=1
[ ! -e ` + ownFileAt(id) + ` ] || echo waits=1
exit 0`
}

// ownPlace is where every path of the scripts begins. Tests put a folder here.
const ownPlace = "root=''\n"

const ownShell = "export LC_ALL=C PATH=\"$PATH:/usr/sbin:/usr/bin:/sbin:/bin\"\nexec 2>&1\numask 077\n" + ownPlace

// ownScript is ownSetup with its values. All of them were checked: none has a quote.
func ownScript(id, mark, settings string, panel netip.Addr, o ownTunnel, peers []serverPeer) string {
	devices := make([]string, len(peers))
	for i, p := range peers {
		devices[i] = p.address
	}
	return ownShell + fmt.Sprintf("id='%s' addr='%s' port='%d' panel='%s' mark='%s' devices='%s'\nsettings='%s'\n", id, o.address, o.port, panel, mark, strings.Join(devices, " "), settings) + ownSetup
}

// asRoot runs a script with all rights, for an account that is root or may become it without a password.
func asRoot(script string) string {
	return "if [ \"$(id -u)\" = 0 ]; then as=; else as=\"sudo -n\"; fi\n$as sh <<'GOCKER_ROOT'\n" + whole(script) + "GOCKER_ROOT\n"
}

// whole makes a shell read a script to its end before it begins, so that no program in it swallows the rest.
func whole(script string) string { return "main() {\n" + script + "\n}\nmain </dev/null\n" }

// ownFileAt is where the script waits for a person. It holds keys, so only the account can read it.
func ownFileAt(id string) string { return `"$HOME"/.gocker/tunnel-` + id + ".sh" }

// putFile leaves the script on the server. When it ran to its end it removes itself.
func putFile(id, script string) string {
	at := ownFileAt(id)
	return "umask 077; mkdir -p \"$HOME\"/.gocker && cat > " + at + ".new <<'GOCKER_FILE' && mv -f " + at + ".new " + at + "\n" + whole(script) + "[ $? != 0 ] || rm -f -- \"$0\"\nGOCKER_FILE\n"
}

// notOurs ends a script where another panel made the tunnel, or somebody by hand: ours has written down its owner.
func notOurs(id string) string {
	return `o=$(sed -n "s/^owner=//p" $root/var/lib/gocker-tunnel/state 2>/dev/null); if [ "$o" != "` + id + `" ] && { [ -n "$o" ] || [ -e $root/etc/wireguard/wg-gocker.conf ]; }; then echo "This tunnel belongs to another panel."; exit 0; fi; `
}

func endScript(id string) string { return ownShell + notOurs(id) + ownEnd }

// endLine is for an administrator, where the panel may not do it itself. Without an id it ends the tunnel of any panel.
func endLine(id string) string {
	line := ownEnd
	if id != "" {
		line = notOurs(id) + line
	}
	return "sh -c '" + strings.ReplaceAll(line, "$root", "") + "'"
}

// ownAnswer reads "gocker-key=…" lines of a script, or the lines of ownLook without the beginning.
func ownAnswer(out, begin string) map[string]string {
	a := map[string]string{}
	for line := range strings.Lines(out) {
		if k, v, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "="); ok && strings.HasPrefix(k, begin) {
			a[strings.TrimPrefix(k, begin)] = v
		}
	}
	return a
}
