package runtime

import (
	"archive/tar"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/boracomet/gocker/internal/core"
)

func TestDockerFiles(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	id := f.runs(t, d)
	answer, code := "", 0
	f.exec = func(_ string, r execRequest, _ io.Reader, out io.Writer) int {
		if len(r.Cmd) != 5 || r.Cmd[2] != listScript { // the one that ends another
			return 0
		}
		if r.Cmd[4] != "/a; rm -rf /" || r.User != "0" {
			t.Errorf("%+v", r)
		}
		_, _ = io.WriteString(out, frame(1, answer)+frame(2, "find: no access"))
		return code
	}
	answer = "81a4 5 1700000000 /x/b file//\n81a4 6 1700000000 /x/two\nlines//\na1ff 7 1700000001 /x/Link//\n41ed 4096 1700000002 /x/z//\nc1ff 0 1 /x/socket//\n81a4 9 17000"
	list, more, err := d.Files(bg, id, "/a; rm -rf /")
	if err != nil || more {
		t.Fatal(more, err)
	}
	if want := []core.File{{Name: "z", Kind: "folder", Size: 4096, ChangedAt: 1700000002000}, {Name: "b file", Kind: "file", Size: 5, ChangedAt: 1700000000000}, {Name: "Link", Kind: "link", Size: 7, ChangedAt: 1700000001000},
		{Name: "socket", Kind: "other", ChangedAt: 1000}, {Name: "two\nlines", Kind: "file", Size: 6, ChangedAt: 1700000000000}}; !slices.Equal(list, want) {
		t.Errorf("%+v", list)
	}
	for c, want := range map[int]string{3: "not_a_folder", 127: "no_shell", 1: "no_shell"} {
		answer, code = "", c
		_, _, err := d.Files(bg, id, "/a; rm -rf /")
		wantCode(t, err, want)
	}
	answer, code = strings.Repeat("81a4 5 1700000000 /x/file//\n", maxFiles+1), 0
	if list, more, err := d.Files(bg, id, "/a; rm -rf /"); err != nil || !more || len(list) != maxFiles {
		t.Errorf("%d %v %v", len(list), more, err)
	}
	answer = strings.Repeat("81a4 5 1700000000 /x/"+strings.Repeat("n", 200)+"//\n", 9000)
	if list, more, err := d.Files(bg, id, "/a; rm -rf /"); err != nil || !more || len(list) != maxFiles {
		t.Errorf("a huge folder: %d %v %v", len(list), more, err)
	}
}

func TestDockerReadFile(t *testing.T) {
	f := newFakeEngine(t)
	d := f.driver(t.TempDir())
	id := f.runs(t, d)
	const folder, link = "2147484141", "134218239"
	f.pathStats = map[string]string{
		"/a.txt": `{"name":"a.txt","size":5,"mode":420,"mtime":"2026-01-02T03:04:05Z"}`,
		"/link":  `{"name":"link","size":5,"mode":` + link + `,"mtime":"2026-01-02T03:04:05Z","linkTarget":"/a.txt"}`,
		"/loop":  `{"name":"loop","size":5,"mode":` + link + `,"mtime":"2026-01-02T03:04:05Z","linkTarget":"/loop"}`,
		"/dir":   `{"name":"dir","size":4096,"mode":` + folder + `,"mtime":"2026-01-02T03:04:05Z"}`,
	}
	f.archives["/a.txt"] = makeTar(t, entry{name: "a.txt", body: "hello"})
	f.archives["/dir"] = makeTar(t, entry{name: "dir/", kind: tar.TypeDir}, entry{name: "dir/x", body: "1"})
	for _, name := range []string{"/a.txt", "/link"} {
		file, r, err := d.ReadFile(bg, id, name)
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(text) != "hello" || file.Size != 5 || file.Name != "a.txt" || file.Kind != core.FileFile {
			t.Errorf("%s: %q %+v %v", name, text, file, err)
		}
	}
	file, r, err := d.ReadFile(bg, id, "/dir")
	if err != nil || file.Kind != core.FileFolder {
		t.Fatal(file, err)
	}
	if got := listTar(t, r); !slices.Equal(got, []string{"dir/", "dir/x=1"}) {
		t.Errorf("%q", got)
	}
	r.Close()
	_, _, err = d.ReadFile(bg, id, "/none")
	wantCode(t, err, "no_file")
	_, _, err = d.ReadFile(bg, id, "/loop")
	wantCode(t, err, "not_a_file")
	if _, _, err := d.ReadFile(bg, f.add(labels{labelApp: "app_1"}), "/a.txt"); err != core.ErrNotFound && !strings.Contains(err.Error(), "belong") {
		t.Errorf("somebody else's container: %v", err)
	}
}
