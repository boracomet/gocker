package runtime

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/boracomet/gocker/internal/core"
)

func TestExecNeighbor(t *testing.T) {
	s, d := newStreet(t)
	db := s.moveIn("db", true, `{"Config":{"Labels":{"coolify.managed":"true"}}}`)
	s.exec = func(on string, r execRequest, in io.Reader, out io.Writer) int {
		if on != db || !slices.Contains(r.Env, "GOCKER_DB=shop") {
			t.Errorf("%s %+v", on, r)
		}
		if r.AttachStdin {
			_, _ = io.Copy(io.Discard, in)
		}
		_, _ = io.WriteString(out, frame(1, "dump")+frame(2, "a warning"))
		return 7
	}
	var out, said bytes.Buffer
	code, err := d.ExecNeighbor(bg, "db", core.ExecSpec{Cmd: []string{"sh"}, Env: []string{"GOCKER_DB=shop"}, Stdout: &out, Stderr: &said})
	if err != nil || code != 7 || out.String() != "dump" || said.String() != "a warning" {
		t.Fatalf("%d %v %q %q", code, err, &out, &said)
	}
	broken := errors.New("damaged")
	if _, err := d.ExecNeighbor(bg, "db", core.ExecSpec{Cmd: []string{"sh"}, Env: []string{"GOCKER_DB=shop"}, Stdin: iotest.ErrReader(broken)}); !errors.Is(err, broken) {
		t.Errorf("%v", err)
	}
	s.moveIn("asleep", false, `{}`)
	_, err = d.ExecNeighbor(bg, "asleep", core.ExecSpec{Cmd: []string{"sh"}})
	wantCode(t, err, "not_running")
	ours := s.add(panelLabels(sharedPanel, labels{labelApp: "app_1"}))
	if _, err := d.ExecNeighbor(bg, ours, core.ExecSpec{Cmd: []string{"sh"}}); !errors.Is(err, core.ErrNotFound) {
		t.Errorf("a container of ours: %v", err)
	}
}

func TestReadNeighborData(t *testing.T) {
	s, d := newStreet(t)
	s.images[helperImage] = &image{}
	s.volumes["pg"] = labels{"theirs": "1"}
	s.archives[oldSide] = makeTar(t, entry{name: "from/", kind: tar.TypeDir}, entry{name: "from/a", body: "1"}, entry{name: "from/up/", kind: tar.TypeDir}, entry{name: "from/up/hidden", body: "x"},
		entry{name: "from/h", kind: tar.TypeLink, link: "from/a"})
	whole := core.NeighborMount{Kind: core.MountVolume, Name: "pg"}
	folder := core.NeighborMount{Kind: core.MountBind, Source: "/srv/up"}
	read := func(parts ...core.NeighborPart) ([]byte, error) {
		r, err := d.ReadNeighborData(bg, parts)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		return io.ReadAll(r)
	}
	raw, err := read(core.NeighborPart{From: whole}, core.NeighborPart{From: folder, Into: "up"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := listTar(t, bytes.NewReader(raw)), []string{"./", "a=1", "h->a", "up/", "up/a=1", "up/h->up/a", "up/up/", "up/up/hidden=x"}; !sameItems(got, want) {
		t.Errorf("got %q", got)
	}
	if h := tarHeaders(t, raw)["up/a"]; h.Uid != 70 || h.Gid != 71 {
		t.Error("the owners were lost")
	}
	if len(s.containers) != 0 || s.did("POST /containers/create") != true || s.did("PUT ") || strings.Contains(s.bodies["POST /containers/create"], `"ReadOnly":false`) {
		t.Errorf("%d helpers are left, calls %q", len(s.containers), s.calls)
	}

	// A single file has the name it is given.
	s.archives[oldSide] = makeTar(t, entry{name: "from", body: "conf"})
	if raw, err = read(core.NeighborPart{From: folder, Into: "etc/app.conf"}); err != nil {
		t.Fatal(err)
	}
	if got := listTar(t, bytes.NewReader(raw)); !sameItems(got, []string{"./", "etc/", "etc/app.conf=conf"}) {
		t.Errorf("got %q", got)
	}

	_, err = read(core.NeighborPart{From: core.NeighborMount{Kind: core.MountVolume, Name: "gone"}})
	wantCode(t, err, "data_missing")
	_, err = read(core.NeighborPart{From: folder, Into: "../x"})
	wantCode(t, err, "data_missing")
	s.archives[oldSide] = s.archives[oldSide][:700]
	if _, err = read(core.NeighborPart{From: folder, Into: "x"}); err == nil {
		t.Error("half an archive looks like a whole one")
	}
	if len(s.containers) != 0 {
		t.Error("a helper is left")
	}
}
