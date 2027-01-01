package config

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func clear(t *testing.T) {
	for _, k := range []string{"GOCKER_DATA", "GOCKER_ADDR", "GOCKER_HTTP", "GOCKER_HTTPS", "GOCKER_HTTPS_PORT", "GOCKER_FRONT", "GOCKER_DNS", "GOCKER_SECRET", "GOCKER_DEV", "GOCKER_SERVICE"} {
		t.Setenv(k, "")
	}
}

func TestDefaults(t *testing.T) {
	clear(t)
	t.Setenv("HOME", t.TempDir()) // the user folder is looked up from here on Unix
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.PanelAddr != "127.0.0.1:7878" {
		t.Fatalf("the panel must only listen on this machine by default, got %s", c.PanelAddr)
	}
	if !filepath.IsAbs(c.DataDir) {
		t.Fatalf("data folder is not absolute: %s", c.DataDir)
	}
	if !privileged() && (c.HTTPAddr != "127.0.0.1:8080" || c.HTTPSAddr != "off") {
		t.Fatalf("without administrator rights: %s, %s", c.HTTPAddr, c.HTTPSAddr)
	}
	if c.Dev {
		t.Fatal("developer mode must be off by default")
	}
}

func TestEnvironment(t *testing.T) {
	clear(t)
	dir := t.TempDir()
	t.Setenv("GOCKER_DATA", dir)
	t.Setenv("GOCKER_ADDR", "127.0.0.1:9000")
	t.Setenv("GOCKER_HTTP", "off")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.HTTPAddr != "off" || c.PanelAddr != "127.0.0.1:9000" || c.Path("a", "b") != filepath.Join(dir, "a", "b") {
		t.Fatalf("got %+v", c)
	}
	for _, bad := range []string{"7878", "off"} {
		t.Setenv("GOCKER_ADDR", bad)
		if _, err := Load(); err == nil {
			t.Errorf("GOCKER_ADDR=%s must be refused", bad)
		}
	}
}

func TestServersInFront(t *testing.T) {
	clear(t)
	t.Setenv("GOCKER_DATA", t.TempDir())
	t.Setenv("GOCKER_HTTPS_PORT", "8443")
	t.Setenv("GOCKER_FRONT", "127.0.0.1, 10.0.0.0/8,::1")
	c, err := Load()
	if err != nil || c.HTTPSPort != "8443" || fmt.Sprint(c.Front) != "[127.0.0.1/32 10.0.0.0/8 ::1/128]" {
		t.Fatalf("%v, port %s, in front %v", err, c.HTTPSPort, c.Front)
	}
	t.Setenv("GOCKER_FRONT", "nginx")
	if _, err := Load(); err == nil {
		t.Error("a name must be refused")
	}
	t.Setenv("GOCKER_FRONT", "")
	t.Setenv("GOCKER_HTTPS_PORT", "0")
	if _, err := Load(); err == nil {
		t.Error("port 0 must be refused")
	}
}

// Commands such as reset-password look here to find the panel that runs as a service.
func TestSystemInstall(t *testing.T) {
	clear(t)
	if runtime.GOOS == "windows" {
		t.Setenv("ProgramData", `C:\ProgramData`)
		t.Setenv("GOCKER_SERVICE", "1")
	} else if !privileged() {
		if d := SystemDataDir(); !filepath.IsAbs(d) {
			t.Fatalf("system folder: %q", d)
		}
		return
	}
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != SystemDataDir() || c.HTTPAddr != ":80" || c.HTTPSAddr != ":443" {
		t.Fatalf("installed for the whole machine: %+v", c)
	}
}

func TestDNS(t *testing.T) {
	t.Setenv("GOCKER_DATA", t.TempDir())
	t.Setenv("GOCKER_DNS", "1.1.1.1, 8.8.8.8:5353,2606:4700:4700::1111,[2606:4700:4700::1111],[2001:4860:4860::8888]:54, ")
	c, err := Load()
	if want := []string{"1.1.1.1:53", "8.8.8.8:5353", "[2606:4700:4700::1111]:53", "[2606:4700:4700::1111]:53", "[2001:4860:4860::8888]:54"}; err != nil || !slices.Equal(c.DNS, want) {
		t.Errorf("%q %v", c.DNS, err)
	}
	for _, bad := range []string{"dns.example.com", "1.1.1.1:0", "1.1.1.1 8.8.8.8"} {
		t.Setenv("GOCKER_DNS", bad)
		if _, err := Load(); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}
