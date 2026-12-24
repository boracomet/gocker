package gitsrc

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestExtract(t *testing.T) {
	dir := t.TempDir()
	note, err := extract(bytes.NewReader(archive(t,
		file{name: "pax", kind: tar.TypeXGlobalHeader},
		file{name: "acme-blog-1/", kind: tar.TypeDir},
		file{name: "acme-blog-1/run.sh", body: "echo hi", mode: 0o4755},
		file{name: "acme-blog-1/deep/er/main.go", body: "package main"},
		file{name: "acme-blog-1/deep/link", kind: tar.TypeSymlink, link: "../run.sh"},
		file{name: "acme-blog-1/hard", kind: tar.TypeLink, link: "acme-blog-1/run.sh"},
		file{name: "acme-blog-1/deep/big.bin", body: pointerText(strings.Repeat("ab", 32), 5)},
		file{name: "acme-blog-1/no.bin", body: string(lfsPrefix) + "oid sha256:0\nsize 5\n"},
	)), dir, fullTree)
	if err != nil || len(note.pointers) != 1 || note.pointers[0] != (pointer{"deep/big.bin", strings.Repeat("ab", 32), 5}) || note.entries < 6 || note.bytes < 100 {
		t.Fatalf("%+v, %v", note, err)
	}
	for name, want := range map[string]string{"run.sh": "echo hi", "deep/er/main.go": "package main", "hard": "echo hi"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != want {
			t.Errorf("%s: %q, %v", name, b, err)
		}
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(dir, "run.sh")); fi.Mode()&os.ModeSetuid != 0 || fi.Mode().Perm()&0o100 == 0 {
			t.Errorf("mode %v", fi.Mode())
		}
		if l, err := os.Readlink(filepath.Join(dir, "deep/link")); err != nil || l != "../run.sh" {
			t.Errorf("link %q, %v", l, err)
		}
	}
}

func TestExtractRefusesTricks(t *testing.T) {
	ok := file{name: "r/ok", body: "x"}
	cases := map[string]struct {
		files []file
		want  string
	}{
		"absolute":              {[]file{{name: "/etc/passwd", body: "x"}}, "repo_unsafe_file"},
		"dot dot":               {[]file{{name: "r/../../evil", body: "x"}}, "repo_unsafe_file"},
		"dot dot inside":        {[]file{{name: "r/a/../b", body: "x"}}, "repo_unsafe_file"},
		"git folder":            {[]file{{name: "r/.git/config", body: "x"}}, "repo_unsafe_file"},
		"link up":               {[]file{{name: "r/l", kind: tar.TypeSymlink, link: "../x"}}, "repo_unsafe_file"},
		"link absolute":         {[]file{{name: "r/l", kind: tar.TypeSymlink, link: "/etc"}}, "repo_unsafe_file"},
		"link down and up":      {[]file{{name: "r/l", kind: tar.TypeSymlink, link: "a/../../x"}}, "repo_unsafe_file"},
		"up through a link":     {[]file{{name: "r/d/s", kind: tar.TypeSymlink, link: ".."}, {name: "r/d/t", kind: tar.TypeSymlink, link: "s/../x"}}, "repo_unsafe_file"},
		"write through link":    {[]file{{name: "r/l", kind: tar.TypeSymlink, link: "."}, {name: "r/l/x", body: "x"}}, "repo_unsafe_file"},
		"link below a link":     {[]file{{name: "r/l", kind: tar.TypeSymlink, link: "."}, {name: "r/l/x", kind: tar.TypeSymlink, link: "../y"}}, "repo_unsafe_file"},
		"hard link up":          {[]file{{name: "r/l", kind: tar.TypeLink, link: "r/../../etc/passwd"}}, "repo_unsafe_file"},
		"hard link missing":     {[]file{{name: "r/l", kind: tar.TypeLink, link: "r/none"}}, "repo_unsafe_file"},
		"device":                {[]file{{name: "r/dev", kind: tar.TypeChar}}, "repo_unsafe_file"},
		"pipe":                  {[]file{{name: "r/fifo", kind: tar.TypeFifo}}, "repo_unsafe_file"},
		"file replaces folder":  {[]file{{name: "r/a/b", body: "x"}, {name: "r/a", body: "x"}}, "repo_unsafe_file"},
		"nothing in it":         {[]file{{name: "r/", kind: tar.TypeDir}}, "repo_empty"},
		"too many bytes":        {[]file{ok, {name: "r/big", body: strings.Repeat("x", 100)}}, "repo_too_big"},
		"claims too many bytes": {[]file{ok, {name: "r/big", size: 1 << 40}}, "repo_too_big"},
		"too many files":        {[]file{ok, {name: "r/2", body: ""}, {name: "r/3", body: ""}, {name: "r/4", body: ""}}, "repo_too_big"},
	}
	for name, c := range cases {
		outer := t.TempDir()
		dir := filepath.Join(outer, "in", "side")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := extract(bytes.NewReader(archive(t, c.files...)), dir, treeOptions{bytes: 50, entries: 3})
		if code(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
		if list, _ := os.ReadDir(outer); len(list) != 1 {
			t.Errorf("%s: something was written outside: %v", name, list)
		}
		if list, _ := os.ReadDir(filepath.Join(outer, "in")); len(list) != 1 {
			t.Errorf("%s: something was written outside: %v", name, list)
		}
	}
}

func TestExtractDamagedAndPeek(t *testing.T) {
	whole := archive(t, file{name: "r/a", body: strings.Repeat("random? ", 4000)})
	for _, b := range [][]byte{nil, []byte("<html>"), whole[:len(whole)/2]} {
		if _, err := extract(bytes.NewReader(b), t.TempDir(), fullTree); code(err) != "download_failed" {
			t.Errorf("%d bytes: %v", len(b), err)
		}
	}
	dir := t.TempDir()
	o := fullTree
	o.peek, o.under = true, "apps/web"
	if _, err := extract(bytes.NewReader(archive(t,
		file{name: "r/README", body: "x"},
		file{name: "r/apps/api/go.mod", body: "x"},
		file{name: "r/apps/web/package.json", body: "{}"},
		file{name: "r/apps/web/package-lock.json", body: strings.Repeat("x", peekFileBytes+10)},
		file{name: "r/apps/web/1/2/3/4/5", body: "x"},
	)), dir, o); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"README": false, "apps/api": false, "apps/web/package.json": true, "apps/web/package-lock.json": true, "apps/web/1": false} {
		if _, err := os.Stat(filepath.Join(dir, name)); (err == nil) != want {
			t.Errorf("%s: present=%v", name, err == nil)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "apps/web/package-lock.json")); fi == nil || fi.Size() != peekFileBytes {
		t.Error("a big file was not cut")
	}
}

func TestExtractLimitsNames(t *testing.T) {
	deep := "r" + strings.Repeat("/"+strings.Repeat("n", 200), 20)
	many := make([]file, maxTreeNames/len(deep)+1)
	for i := range many {
		many[i] = file{name: deep, kind: tar.TypeDir}
	}
	peek := fullTree
	peek.peek = true // writes nothing that deep
	for name, c := range map[string]struct {
		files []file
		o     treeOptions
		want  string
	}{
		"one long path":               {[]file{{name: "r/" + strings.Repeat("n/", maxPath/2) + "x"}}, fullTree, "repo_bad_file_name"},
		"long link":                   {[]file{{name: "r/l", kind: tar.TypeSymlink, link: strings.Repeat("n", maxPath+1)}}, fullTree, "repo_bad_file_name"},
		"all paths together":          {many, peek, "repo_too_big"},
		"folders that are not listed": {[]file{{name: "r/a/b/c/d/e/f/x", body: "x"}}, treeOptions{bytes: 50, entries: 5}, "repo_too_big"},
	} {
		if _, err := extract(bytes.NewReader(archive(t, c.files...)), t.TempDir(), c.o); code(err) != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
		}
	}
}
