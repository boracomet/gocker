package share

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func TestKeep(t *testing.T) {
	b := newBench(t)
	ctx, cancel := context.WithCancel(t.Context())
	states, ended := make(chan bool, 10), make(chan error, 1)
	go func() { ended <- b.Keep(ctx, "tunnel-1", "the-token", func(up bool) { states <- up }) }()
	next := func(want bool) {
		t.Helper()
		select {
		case got := <-states:
			if got != want {
				t.Fatal("connected:", got)
			}
		case err := <-ended:
			t.Fatal("ended:", err)
		case <-time.After(10 * time.Second):
			t.Fatal("nothing happened")
		}
	}
	next(true)
	if got := b.visit("/"); !strings.HasPrefix(got, "name ") {
		t.Errorf("a visitor got %q", got)
	}
	b.mode("offline")
	next(false)
	b.mode("")
	next(true)
	cancel()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(b.o.Dir, "tunnel-*")); len(left) != 0 || b.notes() != 0 {
		t.Error("left behind:", left, b.notes())
	}

	b.mode("deleted")
	var e *core.Error
	if err := b.Keep(t.Context(), "tunnel-1", "the-token", func(bool) { t.Error("connected") }); !errors.As(err, &e) || e.Code != "tunnel_gone" {
		t.Error(err)
	}
	if err := b.Keep(t.Context(), "../x", "the-token", nil); err == nil {
		t.Error("a strange name was taken")
	}
}
