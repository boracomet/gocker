package shield

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

const (
	tiny4 = "1.0.0.0\t1.0.0.255\tTR\n1.0.1.0\t1.0.1.255\tTR\n1.0.2.0\t1.0.3.255\tNone\n2.0.0.0\t2.0.6.255\tCN\n9.0.0.0\t9.0.0.255\tDE\n"
	tiny6 = "2001:db8:1::,2001:db8:1:ffff:ffff:ffff:ffff:ffff,TR\n2001:db8:2::,2001:db8:3:ffff:ffff:ffff:ffff:ffff,CN\n"
)

func tinyGeo(t *testing.T) *geo {
	t.Helper()
	g, err := readGeo(strings.NewReader(tiny4), strings.NewReader(tiny6))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestCountry(t *testing.T) {
	g := tinyGeo(t)
	for addr, want := range map[string]string{
		"0.0.0.0": "", "1.0.0.0": "TR", "1.0.1.255": "TR", "1.0.2.0": "", "2.0.6.255": "CN", "2.0.7.0": "", "9.0.0.255": "DE", "255.255.255.255": "",
		"::ffff:1.0.0.1": "TR", "2001:db8:1::5": "TR", "2001:db8:3:ffff::1": "CN", "2001:db8:4::": "", "::1": "",
	} {
		if got := g.country(netip.MustParseAddr(addr)); got != want {
			t.Errorf("%s: %q, want %q", addr, got, want)
		}
	}
	if (*geo)(nil).country(netip.MustParseAddr("1.0.0.1")) != "" {
		t.Error("no list, but a country")
	}
	v4, v6 := g.networks("CN")
	if fmt.Sprint(v4, v6) != "[2.0.0.0/22 2.0.4.0/23 2.0.6.0/24] [2001:db8:2::/47]" {
		t.Errorf("%v %v", v4, v6)
	}
	if v4, _ = g.networks("TR"); fmt.Sprint(v4) != "[1.0.0.0/23]" {
		t.Errorf("%v", v4)
	}
	if v4, v6 = g.networks("FR"); v4 != nil || v6 != nil {
		t.Errorf("%v %v", v4, v6)
	}
	for _, bad := range []string{"1.0.0.0\tx\tTR\n", "1.0.0.0\t1.0.0.1\tt1\n", "::1\t::2\tTR\n"} {
		if _, err := readGeo(strings.NewReader(bad), strings.NewReader("")); err == nil {
			t.Errorf("%q is accepted", bad)
		}
	}
}

func TestFetch(t *testing.T) {
	s, _, _ := service(t)
	s.few = 4
	broken, asked := true, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		switch r.URL.Path {
		case "/a4", "/a6":
			if broken {
				http.Error(w, "no", http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte("1.0.0.0\t1.0.0.255\tFR\n")) // far too short
		case "/b4":
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			_, _ = z.Write([]byte(tiny4))
			_ = z.Close()
			_, _ = w.Write(b.Bytes())
		case "/b6":
			_, _ = w.Write([]byte(tiny6))
		}
	}))
	defer srv.Close()
	s.sources = []source{{srv.URL + "/a4", srv.URL + "/a6"}, {srv.URL + "/b4", srv.URL + "/b6"}}
	for range 2 {
		if err := s.UpdateGeo(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := s.geo.country(netip.MustParseAddr("2.0.0.1")); got != "CN" {
			t.Errorf("%q", got)
		}
		broken = false
	}
	s.sources = s.sources[:1] // now nothing good comes any more
	if err := s.UpdateGeo(t.Context()); err == nil || !s.geoFail {
		t.Errorf("a list of one line is accepted: %v", err)
	}
	g, err := s.loadGeo()
	if err != nil || g.country(netip.MustParseAddr("1.0.0.1")) != "TR" {
		t.Errorf("the good list is gone: %v", err)
	}
}
