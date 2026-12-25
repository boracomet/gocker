package shield

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// source is where the lists of addresses and their countries come from: one for IPv4, one for IPv6. Both providers put
// them into the public domain. Each line is "first address, last address, country".
type source [2]string

var sources = []source{
	{"https://iptoasn.com/data/ip2country-v4.tsv.gz", "https://iptoasn.com/data/ip2country-v6.tsv.gz"},
	{"https://cdn.jsdelivr.net/npm/@ip-location-db/geo-whois-asn-country/geo-whois-asn-country-ipv4.csv",
		"https://cdn.jsdelivr.net/npm/@ip-location-db/geo-whois-asn-country/geo-whois-asn-country-ipv6.csv"},
}

const (
	maxList   = 64 << 20 // unpacked
	geoEvery  = 24 * time.Hour
	geoRetry  = time.Hour
	fewRanges = 20000 // a list with fewer is broken; half of the world would seem to have no country
	fewLands  = 150
)

var (
	geoFiles = [2]string{"countries-v4.gz", "countries-v6.gz"}
	packed   = []byte{0x1f, 0x8b} // how a gzip file begins
)

// geo knows the country of every address. The ranges lie one behind the other: each ends where the next one begins.
// Of IPv6 addresses only the first half counts, the network of one home.
type geo struct {
	codes []string // codes[0] is "", nobody knows
	from4 []uint32
	land4 []uint8
	from6 []uint64
	land6 []uint8
	at    time.Time
}

func (g *geo) country(a netip.Addr) string {
	if g == nil || !a.IsValid() {
		return ""
	}
	if a = a.Unmap(); a.Is4() {
		b := a.As4()
		return at(g, g.from4, g.land4, binary.BigEndian.Uint32(b[:]))
	}
	b := a.As16()
	return at(g, g.from6, g.land6, binary.BigEndian.Uint64(b[:8]))
}

func at[N uint32 | uint64](g *geo, from []N, land []uint8, n N) string {
	i, found := slices.BinarySearch(from, n)
	if !found {
		i--
	}
	if i < 0 {
		return ""
	}
	return g.codes[land[i]]
}

// networks lists the addresses of some countries, sorted. Neighbours become one network, whichever of them they belong to.
func (g *geo) networks(codes ...string) (v4, v6 []netip.Prefix) {
	in := make([]bool, len(g.codes))
	for i, code := range g.codes {
		in[i] = i > 0 && slices.Contains(codes, code)
	}
	runs(g.from4, g.land4, in, func(k, end int) {
		last := uint64(1) << 32
		if end < len(g.from4) {
			last = uint64(g.from4[end])
		}
		for n := uint64(g.from4[k]); n < last; {
			size := min(bits.TrailingZeros64(n|1<<32), bits.Len64(last-n)-1)
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], uint32(n))
			v4 = append(v4, netip.PrefixFrom(netip.AddrFrom4(b), 32-size))
			n += 1 << size
		}
	})
	runs(g.from6, g.land6, in, func(k, end int) {
		if end == len(g.from6) { // the end of the whole space belongs to no country
			end--
		}
		for n, last := g.from6[k], g.from6[end]; n < last; {
			size := min(bits.TrailingZeros64(n), bits.Len64(last-n)-1)
			var b [16]byte
			binary.BigEndian.PutUint64(b[:8], n)
			v6 = append(v6, netip.PrefixFrom(netip.AddrFrom16(b), 64-size))
			n += 1 << size
		}
	})
	return v4, v6
}

// runs finds the ranges behind one another whose countries are in.
func runs[N uint32 | uint64](from []N, land []uint8, in []bool, each func(k, end int)) {
	for k := 0; k < len(from); k++ {
		if !in[land[k]] {
			continue
		}
		first := k
		for k++; k < len(from) && in[land[k]]; k++ {
		}
		each(first, k)
	}
}

// readGeo reads both lists, packed or not, and refuses what cannot be complete.
func readGeo(v4, v6 io.Reader) (*geo, error) {
	g := &geo{codes: []string{""}}
	known := map[string]uint8{"": 0}
	land := func(code string) (uint8, error) {
		if len(code) != 2 || code == "ZZ" { // "None", "Unknown"
			return 0, nil
		}
		if i, ok := known[code]; ok {
			return i, nil
		}
		if code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' || len(g.codes) == 256 {
			return 0, fmt.Errorf("%q is no country", code)
		}
		known[code] = uint8(len(g.codes))
		g.codes = append(g.codes, code)
		return known[code], nil
	}
	err := errors.Join(
		readRanges(v4, func(first, last netip.Addr, code string) error {
			if !first.Is4() || !last.Is4() {
				return errors.New("not an IPv4 address")
			}
			l, err := land(code)
			a, b := first.As4(), last.As4()
			from, to := binary.BigEndian.Uint32(a[:]), binary.BigEndian.Uint32(b[:])
			g.from4, g.land4 = add(g.from4, g.land4, from, to, l)
			return err
		}),
		readRanges(v6, func(first, last netip.Addr, code string) error {
			if !first.Is6() || !last.Is6() {
				return errors.New("not an IPv6 address")
			}
			l, err := land(code)
			a, b := first.As16(), last.As16()
			g.from6, g.land6 = add(g.from6, g.land6, binary.BigEndian.Uint64(a[:8]), binary.BigEndian.Uint64(b[:8]), l)
			return err
		}))
	if err != nil {
		return nil, err
	}
	g.from4, g.land4, g.from6, g.land6 = slices.Clip(g.from4), slices.Clip(g.land4), slices.Clip(g.from6), slices.Clip(g.land6)
	return g, nil
}

// add puts a range behind the others. What lies behind it belongs to nobody until the next one comes.
func add[N uint32 | uint64](from []N, land []uint8, first, last N, l uint8) ([]N, []uint8) {
	put := func(n N, l uint8) {
		k := len(from)
		switch {
		case k > 0 && from[k-1] == n:
			land[k-1] = l
			if k > 1 && land[k-2] == l {
				from, land = from[:k-1], land[:k-1]
			}
		case k == 0 || land[k-1] != l:
			from, land = append(from, n), append(land, l)
		}
	}
	if k := len(from); last < first || k > 0 && first < from[k-1] {
		return from, land // out of order
	}
	put(first, l)
	if last+1 != 0 {
		put(last+1, 0)
	}
	return from, land
}

func readRanges(r io.Reader, each func(first, last netip.Addr, code string) error) error {
	b := bufio.NewReader(r)
	if m, _ := b.Peek(2); bytes.Equal(m, packed) {
		z, err := gzip.NewReader(b)
		if err != nil {
			return err
		}
		b = bufio.NewReader(z)
	}
	lines := bufio.NewScanner(io.LimitReader(b, maxList))
	for lines.Scan() {
		f := strings.FieldsFunc(lines.Text(), func(r rune) bool { return r == '\t' || r == ',' })
		if len(f) < 3 {
			continue
		}
		first, err1 := netip.ParseAddr(f[0])
		last, err2 := netip.ParseAddr(f[1])
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		if err := each(first, last, f[2]); err != nil {
			return err
		}
	}
	return lines.Err()
}

func (g *geo) complete(least int) error {
	if len(g.from4) < least || len(g.from6) < least/4 || len(g.codes) < min(fewLands, least) {
		return fmt.Errorf("the list is not complete: %d and %d ranges, %d countries", len(g.from4), len(g.from6), len(g.codes)-1)
	}
	return nil
}

// loadGeo reads the lists of an earlier download.
func (s *Service) loadGeo() (*geo, error) {
	var f [2]*os.File
	for i, name := range geoFiles {
		var err error
		if f[i], err = os.Open(filepath.Join(s.o.Dir, name)); err != nil {
			return nil, err
		}
		defer f[i].Close()
	}
	g, err := readGeo(f[0], f[1])
	if err == nil {
		err = g.complete(s.few)
	}
	if err != nil {
		return nil, err
	}
	if i, err := f[0].Stat(); err == nil {
		g.at = i.ModTime()
	}
	return g, nil
}

// fetchGeo downloads the lists anew. The old ones stay when anything is wrong with the new ones.
func (s *Service) fetchGeo(ctx context.Context) (*geo, error) {
	if err := os.MkdirAll(s.o.Dir, 0o700); err != nil {
		return nil, err
	}
	var all error
	for _, src := range s.sources {
		g, err := s.fetchFrom(ctx, src)
		if err == nil {
			return g, nil
		}
		all = errors.Join(all, err)
	}
	return nil, all
}

func (s *Service) fetchFrom(ctx context.Context, src source) (*geo, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for i, u := range src {
		if err := download(ctx, u, filepath.Join(s.o.Dir, geoFiles[i]+".new")); err != nil {
			return nil, err
		}
	}
	var f [2]*os.File
	for i, name := range geoFiles {
		var err error
		if f[i], err = os.Open(filepath.Join(s.o.Dir, name+".new")); err != nil {
			return nil, err
		}
		defer f[i].Close()
	}
	g, err := readGeo(f[0], f[1])
	if err == nil {
		err = g.complete(s.few)
	}
	if err != nil {
		return nil, err
	}
	for i, name := range geoFiles {
		_ = f[i].Close() // Windows renames no open file
		if err := os.Rename(filepath.Join(s.o.Dir, name+".new"), filepath.Join(s.o.Dir, name)); err != nil {
			return nil, err
		}
	}
	g.at = s.now()
	return g, nil
}

func download(ctx context.Context, url, file string) error {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	r.Header.Set("User-Agent", "gocker")
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, res.Status)
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	body := bufio.NewReader(io.LimitReader(res.Body, maxList))
	var to io.WriteCloser = f
	if m, _ := body.Peek(2); !bytes.Equal(m, packed) {
		to = gzip.NewWriter(f)
	}
	n, err := io.Copy(to, body)
	if n == maxList {
		err = errors.New("the list is too long")
	}
	if to != io.WriteCloser(f) {
		err = errors.Join(err, to.Close())
	}
	return errors.Join(err, f.Close())
}
