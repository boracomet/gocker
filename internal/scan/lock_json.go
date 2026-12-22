package scan

import (
	"encoding/json"
	"errors"
	"io"
	"strings"
)

var errFormat = errors.New("scan: not the expected format")

// jsonFile reads JSON piece by piece, so a large lock file never lies in memory as a whole.
type jsonFile struct {
	dec *json.Decoder
	in  *newlines
}

func readJSON(r io.Reader) *jsonFile {
	in := &newlines{r: r, line: 1}
	return &jsonFile{json.NewDecoder(in), in}
}

// newlines remembers where lines end in the part that was read but not yet used.
type newlines struct {
	r    io.Reader
	read int64
	ends []int64
	line int
}

func (l *newlines) Read(p []byte) (int, error) {
	n, err := l.r.Read(p)
	for i, c := range p[:n] {
		if c == '\n' {
			l.ends = append(l.ends, l.read+int64(i))
		}
	}
	l.read += int64(n)
	return n, err
}

// line is where the last token stands.
func (j *jsonFile) line() int {
	at, n := j.dec.InputOffset(), 0
	for n < len(j.in.ends) && j.in.ends[n] < at {
		n++
	}
	j.in.ends = j.in.ends[n:]
	j.in.line += n
	return j.in.line
}

// object calls fn after each key; fn reads the value.
func (j *jsonFile) object(fn func(key string) error) error { return j.group('{', fn) }

// list calls fn before each element; fn reads it.
func (j *jsonFile) list(fn func(string) error) error { return j.group('[', fn) }

func (j *jsonFile) group(open json.Delim, fn func(string) error) error {
	t, err := j.dec.Token()
	if err != nil {
		return err
	}
	if t == nil {
		return nil // null
	}
	if t != open {
		return errFormat
	}
	for j.dec.More() {
		key := ""
		if open == '{' {
			t, err := j.dec.Token()
			if err != nil {
				return err
			}
			key, _ = t.(string)
		}
		if err := fn(key); err != nil {
			return err
		}
	}
	_, err = j.dec.Token()
	return err
}

// skip passes over one value.
func (j *jsonFile) skip() error {
	for depth := 0; ; {
		t, err := j.dec.Token()
		if err != nil {
			return err
		}
		switch t {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

// parseNPM reads package-lock.json versions 1 to 3, https://docs.npmjs.com/cli/configuring-npm/package-lock-json.
func parseNPM(l *lockFile) error {
	j, modern := readJSON(l.r), false
	return j.object(func(key string) error {
		switch {
		case key == "packages":
			modern = true
			return j.object(func(place string) error {
				line := j.line()
				var p struct {
					Name, Version, Resolved string
					Dev, Link               bool
				}
				if err := j.dec.Decode(&p); err != nil {
					return err
				}
				at := strings.LastIndex(place, "node_modules/")
				if at < 0 || p.Link || !fromRegistry(p.Resolved) {
					return nil // the project itself or one of its own folders
				}
				if p.Name == "" {
					p.Name = place[at+len("node_modules/"):]
				}
				l.add(p.Name, p.Version, line, p.Dev)
				return nil
			})
		case key == "dependencies" && !modern: // version 2 repeats everything here for old clients
			return npmTree(j, l, 0)
		}
		return j.skip()
	})
}

func fromRegistry(address string) bool {
	return address == "" || strings.HasPrefix(address, "https://") || strings.HasPrefix(address, "http://")
}

// npmTree reads the nested form of version 1.
func npmTree(j *jsonFile, l *lockFile, depth int) error {
	if depth > 200 {
		return errFormat
	}
	return j.object(func(name string) error {
		line, version, dev := j.line(), "", false
		err := j.object(func(key string) error {
			switch key {
			case "version":
				return j.dec.Decode(&version)
			case "dev":
				return j.dec.Decode(&dev)
			case "dependencies":
				return npmTree(j, l, depth+1)
			}
			return j.skip()
		})
		if alias, ok := strings.CutPrefix(version, "npm:"); ok {
			name, version = splitAt(alias)
		}
		l.add(name, version, line, dev)
		return err
	})
}

// splitAt cuts name@version at the last @, which is not the first letter.
func splitAt(s string) (name, version string) {
	if i := strings.LastIndex(s, "@"); i > 0 {
		return s[:i], s[i+1:]
	}
	return s, ""
}

// parseComposer reads composer.lock, https://getcomposer.org/doc/01-basic-usage.md.
func parseComposer(l *lockFile) error {
	j := readJSON(l.r)
	return j.object(func(group string) error {
		if group != "packages" && group != "packages-dev" {
			return j.skip()
		}
		return j.list(func(string) error {
			var name, version string
			line := 0
			err := j.object(func(key string) error {
				switch key {
				case "name":
					line = j.line()
					return j.dec.Decode(&name)
				case "version":
					return j.dec.Decode(&version)
				}
				return j.skip()
			})
			l.add(name, version, line, group == "packages-dev")
			return err
		})
	})
}

// parseNuGet reads packages.lock.json: a list of packages for every target framework.
func parseNuGet(l *lockFile) error {
	j := readJSON(l.r)
	return j.object(func(key string) error {
		if key != "dependencies" {
			return j.skip()
		}
		return j.object(func(string) error {
			return j.object(func(name string) error {
				line := j.line()
				var p struct{ Type, Resolved string }
				if err := j.dec.Decode(&p); err != nil {
					return err
				}
				if p.Type != "Project" {
					l.add(name, p.Resolved, line, false)
				}
				return nil
			})
		})
	})
}
