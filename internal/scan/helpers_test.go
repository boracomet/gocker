package scan

import (
	"context"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	alnum  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	base32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	digits = "0123456789"
	hexes  = "0123456789abcdef"
)

// random makes the part of a key a machine would make. Every secret in these tests is put together while they
// run, so the repository holds nothing that looks like one. The seed is fixed: a test never fails by chance.
func random(letters string, n int, seed uint64) string {
	r := rand.New(rand.NewPCG(seed, 7))
	b := make([]byte, n)
	for i := range b {
		b[i] = letters[r.IntN(len(letters))]
	}
	return string(b)
}

func folderWith(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func scanFiles(t *testing.T, files map[string]string, change ...func(*options)) result {
	t.Helper()
	o := options{lim: defaultLimits, committed: true}
	for _, f := range change {
		f(&o)
	}
	r, err := scanDir(context.Background(), folderWith(t, files), o)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// brief lists findings as "severity rule-title file:line" in a form that is easy to compare.
func brief(list []Finding) string {
	var out []string
	for _, f := range list {
		s := f.Severity + " " + f.File
		if f.Package != "" {
			s += " " + f.Package + " " + f.Version + " " + f.Advisory + " fixed:" + f.FixedIn
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

func has(list []Finding, title string) *Finding {
	for i := range list {
		if strings.Contains(list[i].Title.EN, title) {
			return &list[i]
		}
	}
	return nil
}
