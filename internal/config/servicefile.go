package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// ServiceFile keeps the settings that "gocker service install" was given. Every command typed later reads it, so
// it means the same panel as the service. A variable that is set wins. GOCKER_DB is only written here, where nobody else
// can read its password, and not into the definition of the service.
const ServiceFile = "service.env"

var serviceKeys = []string{"GOCKER_DATA", "GOCKER_ADDR", "GOCKER_HTTP", "GOCKER_HTTPS", "GOCKER_HTTPS_PORT", "GOCKER_FRONT", "GOCKER_DB", "GOCKER_ALLOW_PRIVATE_GIT", "DOCKER_HOST"}

func readServiceFile() error {
	dir, err := defaultDataDir()
	if err != nil {
		return nil // Load reports it, unless GOCKER_DATA is set
	}
	if ready, err := secureServiceSettings(dir); err != nil || !ready {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(dir, ServiceFile))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
		return nil
	}
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(raw)) {
		k, v, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		if slices.Contains(serviceKeys, k) && os.Getenv(k) == "" {
			if err := os.Setenv(k, v); err != nil {
				return err
			}
		}
	}
	return nil
}

// ServiceDataDir is the data folder that the installed service was given.
func ServiceDataDir() (string, error) {
	dir, err := defaultDataDir()
	if err != nil {
		return "", err
	}
	if system := SystemDataDir(); runtime.GOOS == "windows" && system != "" { // every service belongs to the machine there
		dir = system
	}
	raw, err := os.ReadFile(filepath.Join(dir, ServiceFile))
	if errors.Is(err, fs.ErrNotExist) {
		return dir, nil
	}
	for line := range strings.Lines(string(raw)) {
		if v, yes := strings.CutPrefix(strings.TrimRight(line, "\r\n"), "GOCKER_DATA="); yes {
			return v, nil
		}
	}
	return dir, err
}

// HomeDataDir is where Gocker keeps its data when nobody says anything else.
func HomeDataDir() (string, error) { return defaultDataDir() }

// SaveServiceFile writes down the settings of this moment.
func (c Config) SaveServiceFile() error {
	dir, err := defaultDataDir()
	if err != nil {
		return err
	}
	if err := makeDataDir(dir); err != nil {
		return err
	}
	var b strings.Builder
	for _, k := range serviceKeys {
		v := os.Getenv(k)
		if v == "" {
			continue
		}
		if k == "GOCKER_DATA" {
			v = c.DataDir // absolute: later commands start in other folders
		}
		if strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%s must be one line", k)
		}
		fmt.Fprintf(&b, "%s=%s\n", k, v)
	}
	// In one step: half a file would lose GOCKER_DB, and the next start would show an empty panel.
	to := filepath.Join(dir, ServiceFile)
	if err := os.WriteFile(to+".new", []byte(b.String()), 0o600); err != nil {
		return errors.Join(err, os.Remove(to+".new"))
	}
	return os.Rename(to+".new", to)
}

// RemoveServiceFile forgets them when the service is removed.
func RemoveServiceFile() error {
	dir, err := defaultDataDir()
	if err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(dir, ServiceFile)); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
