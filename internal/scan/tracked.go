package scan

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"path"
	"path/filepath"
)

const maxIndex = 64 << 20 // Git's list of about half a million files

var errIndex = errors.New("this Git index cannot be read")

// readTracked returns the files Git already has, with the folders they are in. .gitignore says nothing about those:
// a file that was committed once stays in the repository, whatever is written there later.
func (s *scanner) readTracked() (map[string]bool, error) {
	f, err := s.root.Open(filepath.FromSlash(".git/index"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxIndex+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxIndex {
		return nil, errIndex
	}
	hash := 20
	if c, err := s.root.ReadFile(filepath.FromSlash(".git/config")); err == nil && bytes.Contains(bytes.ToLower(c), []byte("sha256")) {
		hash = 32
	}
	names, err := parseIndex(b, hash)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(names))
	for _, n := range names {
		for ; n != "." && n != "/" && !out[n]; n = path.Dir(n) {
			out[n] = true
		}
	}
	return out, nil
}

// parseIndex reads the names in a Git index, see https://git-scm.com/docs/index-format. hash is the length of an object's name.
func parseIndex(b []byte, hash int) ([]string, error) {
	if len(b) < 12+hash || string(b[:4]) != "DIRC" {
		return nil, errIndex
	}
	version, count := binary.BigEndian.Uint32(b[4:]), binary.BigEndian.Uint32(b[8:])
	if version < 2 || version > 4 {
		return nil, errIndex
	}
	b = b[12 : len(b)-hash] // a checksum ends the file
	var names []string
	last := ""
	for range count {
		head := 40 + hash + 2 // times, owner, size; the object's name; flags
		if len(b) < head {
			return nil, errIndex
		}
		if b[head-2]&0x40 != 0 { // more flags
			head += 2
		}
		rest := b[min(head, len(b)):]
		name := ""
		if version == 4 { // only what differs from the name before
			drop, n := indexNumber(rest)
			if n == 0 || drop > len(last) {
				return nil, errIndex
			}
			name, rest = last[:len(last)-drop], rest[n:]
			head += n
		}
		end := bytes.IndexByte(rest, 0)
		if end < 0 {
			return nil, errIndex
		}
		name += string(rest[:end])
		size := head + end + 1
		if version < 4 { // filled up with zeros to a multiple of 8
			size = (head + end + 8) &^ 7
		}
		if name < last || size > len(b) { // the names are sorted
			return nil, errIndex
		}
		names, last, b = append(names, name), name, b[size:]
	}
	for len(b) >= 8 { // extensions
		size := uint64(binary.BigEndian.Uint32(b[4:]))
		if string(b[:4]) == "link" || size > uint64(len(b)-8) { // the other names are in a second file
			return nil, errIndex
		}
		b = b[8+size:]
	}
	return names, nil
}

// indexNumber reads Git's number with 7 bits in a byte. n is its length, 0 when it does not end.
func indexNumber(b []byte) (v, n int) {
	for i, c := range b[:min(len(b), 4)] {
		if i > 0 {
			v = (v + 1) << 7
		}
		v |= int(c & 0x7f)
		if c&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}
