// Package config reads the few settings that must be known before the database opens.
// Everything else lives in the panel's settings.
package config

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// DatabaseFile is the name of the SQLite database in the data folder.
const DatabaseFile = "gocker.db"

// Config is read from the environment.
type Config struct {
	DataDir   string         // GOCKER_DATA
	PanelAddr string         // GOCKER_ADDR, where the panel listens
	HTTPAddr  string         // GOCKER_HTTP, where apps answer over http
	HTTPSAddr string         // GOCKER_HTTPS, where apps answer over https; "off" disables it
	HTTPSPort string         // GOCKER_HTTPS_PORT, the port visitors use for https when it is not 443
	Front     []netip.Prefix // GOCKER_FRONT, web servers in front of Gocker, e.g. "127.0.0.1, 10.0.0.0/8"
	DNS       []string       // GOCKER_DNS, name servers to ask instead of those of the system, e.g. "1.1.1.1, 9.9.9.9"
	Secret    string         // GOCKER_SECRET, optional passphrase instead of the key file
	Database  string         // GOCKER_DB, a PostgreSQL address; "" keeps everything in a file in DataDir
	Dev       bool           // GOCKER_DEV=1 serves web/ from disk and logs requests
}

// Load reads the environment and fills in defaults that work without administrator rights.
func Load() (Config, error) {
	if err := readServiceFile(); err != nil {
		return Config{}, err
	}
	c := Config{
		DataDir:   os.Getenv("GOCKER_DATA"),
		PanelAddr: envOr("GOCKER_ADDR", "127.0.0.1:7878"),
		HTTPAddr:  os.Getenv("GOCKER_HTTP"),
		HTTPSAddr: os.Getenv("GOCKER_HTTPS"),
		Secret:    os.Getenv("GOCKER_SECRET"),
		Database:  strings.TrimSpace(os.Getenv("GOCKER_DB")),
		Dev:       os.Getenv("GOCKER_DEV") == "1",
	}
	if c.DataDir == "" {
		d, err := defaultDataDir()
		if err != nil {
			return c, err
		}
		c.DataDir = d
	}
	if d := c.Database; d != "" && !strings.HasPrefix(d, "postgres://") && !strings.HasPrefix(d, "postgresql://") {
		return c, errors.New("GOCKER_DB: it must look like postgres://name:password@host:5432/database; leave it empty to use a file")
	}
	abs, err := filepath.Abs(c.DataDir)
	if err != nil {
		return c, err
	}
	c.DataDir = abs
	// Ports 80 and 443 only when running as a system service; otherwise ports anyone may open,
	// on this machine only.
	if c.HTTPAddr == "" {
		c.HTTPAddr = "127.0.0.1:8080"
		if privileged() {
			c.HTTPAddr = ":80"
		}
	}
	if c.HTTPSAddr == "" {
		c.HTTPSAddr = "off"
		if privileged() {
			c.HTTPSAddr = ":443"
		}
	}
	for name, a := range map[string]string{"GOCKER_ADDR": c.PanelAddr, "GOCKER_HTTP": c.HTTPAddr, "GOCKER_HTTPS": c.HTTPSAddr} {
		if a == "off" && name != "GOCKER_ADDR" {
			continue
		}
		if _, _, err := net.SplitHostPort(a); err != nil {
			return c, fmt.Errorf("%s: %q is not host:port", name, a)
		}
	}
	if c.HTTPSPort = strings.TrimSpace(os.Getenv("GOCKER_HTTPS_PORT")); c.HTTPSPort != "" {
		if n, err := strconv.ParseUint(c.HTTPSPort, 10, 16); err != nil || n == 0 {
			return c, fmt.Errorf("GOCKER_HTTPS_PORT: %q is not a port", c.HTTPSPort)
		}
	}
	for v := range strings.SplitSeq(os.Getenv("GOCKER_FRONT"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		p, err := netip.ParsePrefix(v)
		if a, aerr := netip.ParseAddr(v); aerr == nil {
			a = a.Unmap().WithZone("")
			p, err = a.Prefix(a.BitLen())
		}
		if err != nil {
			return c, fmt.Errorf("GOCKER_FRONT: %q is not an IP address or a range such as 10.0.0.0/8", v)
		}
		c.Front = append(c.Front, p)
	}
	for v := range strings.SplitSeq(os.Getenv("GOCKER_DNS"), ",") {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		p, err := netip.ParseAddrPort(v)
		if a, aerr := netip.ParseAddr(strings.Trim(v, "[]")); aerr == nil {
			p, err = netip.AddrPortFrom(a, 53), nil
		}
		if err != nil || p.Port() == 0 {
			return c, fmt.Errorf("GOCKER_DNS: %q is not an IP address such as 1.1.1.1", v)
		}
		c.DNS = append(c.DNS, p.String())
	}
	return c, nil
}

// Source is what the store opens: the PostgreSQL address or the file.
func (c Config) Source() string {
	if c.Database != "" {
		return c.Database
	}
	return c.Path(DatabaseFile)
}

// Path joins parts under the data folder.
func (c Config) Path(parts ...string) string {
	return filepath.Join(append([]string{c.DataDir}, parts...)...)
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// privileged reports whether this runs for the whole machine: as root, or as a Windows service.
func privileged() bool {
	if runtime.GOOS == "windows" {
		return os.Getenv("GOCKER_SERVICE") == "1"
	}
	return os.Geteuid() == 0
}

// SystemDataDir is where a Gocker that was installed for the whole machine keeps its data.
func SystemDataDir() string {
	switch runtime.GOOS {
	case "windows":
		if d := os.Getenv("ProgramData"); d != "" {
			return filepath.Join(d, "Gocker")
		}
		return ""
	case "freebsd":
		return "/var/db/gocker"
	}
	return "/var/lib/gocker"
}

func defaultDataDir() (string, error) {
	if d := SystemDataDir(); d != "" && privileged() {
		return d, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no home folder found, set GOCKER_DATA: %w", err)
	}
	return filepath.Join(d, "gocker"), nil
}
