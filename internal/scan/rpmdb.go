package scan

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/boracomet/gocker/internal/core"
)

var errOldStore = errors.New("a store of packages that only rpm itself can read")

// readRPM reads the packages out of the SQLite database that rpm keeps since version 4.16.
func readRPM(ctx context.Context, open reader, dir string, add func(name, source, version string)) error {
	type one struct{ name, source, version string }
	var list []one
	for n, folder := range []string{"/var/lib/rpm/", "/usr/lib/sysimage/rpm/"} {
		to := filepath.Join(dir, strconv.Itoa(n))
		file, err := save(ctx, open, folder+"rpmdb.sqlite", to, maxRPMStore)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		// What was written last may stand only here, until rpm tidies up.
		if _, err := save(ctx, open, folder+"rpmdb.sqlite-wal", to, maxRPMStore); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var here []one
		if err := readRPMFile(ctx, file, func(name, source, version string) { here = append(here, one{name, source, version}) }); err != nil {
			return err
		}
		if len(here) > len(list) { // some images carry a second, nearly empty one
			list = here
		}
	}
	if len(list) > 0 {
		for _, p := range list {
			add(p.name, p.source, p.version)
		}
		return nil
	}
	for _, name := range []string{"/var/lib/rpm/Packages", "/usr/lib/sysimage/rpm/Packages.db", "/var/lib/rpm/Packages.db"} {
		if f, body, err := openFile(ctx, open, name); err == nil {
			body.Close()
			if f.Kind == core.FileFile {
				return errOldStore
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return errNoListKnown
}

// readRPMFile opens our own copy, so SQLite may write what it needs to take in the -wal file.
func readRPMFile(ctx context.Context, file string, add func(name, source, version string)) error {
	at := url.URL{Path: filepath.ToSlash(file)}
	db, err := sql.Open("sqlite", "file:"+at.EscapedPath()+"?mode=rw")
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT blob FROM Packages`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var blob sql.RawBytes
		if err := rows.Scan(&blob); err != nil {
			return err
		}
		h, ok := readHeader(blob)
		if !ok || h.name == "gpg-pubkey" { // a key, kept like a package
			continue
		}
		version := h.version + "-" + h.release
		if h.epoch > 0 {
			version = strconv.FormatUint(uint64(h.epoch), 10) + ":" + version
		}
		add(h.name, h.sourceName(), version)
	}
	return rows.Err()
}

type rpmHeader struct {
	name, version, release, source string
	epoch                          uint32
}

// sourceName is openssl for openssl-3.0.7-24.el9.src.rpm.
func (h rpmHeader) sourceName() string {
	s := strings.TrimSuffix(h.source, ".src.rpm")
	for range 2 {
		i := strings.LastIndexByte(s, '-')
		if i <= 0 {
			return h.name
		}
		s = s[:i]
	}
	return s
}

// readHeader takes a header apart as the RPM file format describes it: two numbers, an index with 16 bytes per entry
// (tag, type, offset, count), and the values.
func readHeader(b []byte) (h rpmHeader, ok bool) {
	if len(b) < 8 {
		return h, false
	}
	n, size := int64(binary.BigEndian.Uint32(b)), int64(binary.BigEndian.Uint32(b[4:]))
	if n > 1<<16 || 8+16*n+size > int64(len(b)) {
		return h, false
	}
	index, data := b[8:8+16*n], b[8+16*n:8+16*n+size]
	for ; len(index) > 0; index = index[16:] {
		tag, at := binary.BigEndian.Uint32(index), int64(binary.BigEndian.Uint32(index[8:]))
		if at >= size {
			continue
		}
		value := data[at:]
		text := func() string {
			s, _, _ := strings.Cut(string(value[:min(len(value), 300)]), "\x00")
			return s
		}
		switch tag {
		case 1000:
			h.name = text()
		case 1001:
			h.version = text()
		case 1002:
			h.release = text()
		case 1003:
			if len(value) >= 4 {
				h.epoch = binary.BigEndian.Uint32(value)
			}
		case 1044:
			h.source = text()
		}
	}
	return h, h.name != "" && h.version != ""
}
