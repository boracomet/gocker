package startup

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/boracomet/gocker/internal/core"
	"github.com/boracomet/gocker/internal/secret"
	"github.com/boracomet/gocker/internal/store"
)

type machine struct {
	State
	set     []bool
	fail    error
	settled chan struct{}
	noted   []any
}

func (m *machine) Record(_ context.Context, _ *core.Principal, action, _, _ string, d map[string]any) {
	m.noted = append(m.noted, action, d["on"])
}

func start(t *testing.T, m *machine) func(method, body string) (int, view) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	dir := t.TempDir()
	box, err := secret.Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "test.db"), box)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	m.settled = make(chan struct{}, 1)
	s := New(Options{
		Store: st, Audit: m, Confirm: func(*gin.Context) {}, Look: func(context.Context) State { return m.State },
		Set: func(on bool) error {
			if m.fail == nil {
				m.set, m.On = append(m.set, on), on
			}
			return m.fail
		},
		Settle: func() { m.settled <- struct{}{} }, Busy: func() core.Text { return core.T("busy", "meşgul") },
	})
	s.leave = 0
	e := gin.New()
	e.GET("/", s.get)
	e.PUT("/", s.put)
	return func(method, body string) (int, view) {
		w, r := httptest.NewRecorder(), httptest.NewRequest(method, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		e.ServeHTTP(w, r)
		var v view
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v
	}
}

func TestServiceSwitch(t *testing.T) {
	m := &machine{State: State{Possible: true, Service: true, On: true}}
	call := start(t, m)
	if code, v := call("GET", ""); code != 200 || v.Ask || !v.Busy.IsZero() {
		t.Fatalf("a server that starts by itself asks nobody: %d %+v", code, v)
	}
	if code, v := call("PUT", `{"on":false}`); code != 200 || v.On || v.Settling || v.Ask {
		t.Fatalf("%d %+v", code, v)
	}
	if code, v := call("PUT", `{"on":true}`); code != 200 || !v.On || v.Settling {
		t.Fatalf("%d %+v", code, v)
	}
	if len(m.set) != 2 || m.set[0] || !m.set[1] || len(m.noted) != 4 {
		t.Fatalf("set %v, noted %v", m.set, m.noted)
	}
	if code, _ := call("PUT", `{"on":true}`); code != 200 || len(m.set) != 2 || len(m.noted) != 4 {
		t.Fatal("the same answer again changes nothing")
	}
	m.fail = errors.New("no")
	if code, _ := call("PUT", `{"on":false}`); code != 500 || !m.On {
		t.Fatalf("%d %v", code, m.On)
	}
}

func TestTerminalMoves(t *testing.T) {
	m := &machine{State: State{Possible: true}}
	call := start(t, m)
	if _, v := call("GET", ""); !v.Ask || v.Busy.IsZero() {
		t.Fatalf("%+v", v)
	}
	if code, v := call("PUT", `{"on":false}`); code != 200 || v.Ask || len(m.noted) > 0 {
		t.Fatalf("a no is an answer too: %d %+v %v", code, v, m.noted)
	}
	select {
	case <-m.settled:
		t.Fatal("it moved although nobody wanted that")
	case <-time.After(20 * time.Millisecond):
	}
	code, v := call("PUT", `{"on":true}`)
	if code != 200 || !v.Settling || len(m.set) > 0 {
		t.Fatalf("%d %+v %v", code, v, m.set)
	}
	select {
	case <-m.settled:
	case <-time.After(5 * time.Second):
		t.Fatal("it did not move")
	}
}

func TestImpossible(t *testing.T) {
	m := &machine{State: State{Why: core.T("Not here.", "Burada olmaz.")}}
	call := start(t, m)
	if _, v := call("GET", ""); v.Ask {
		t.Fatal("nobody can answer that")
	}
	if code, _ := call("PUT", `{"on":true}`); code != 409 {
		t.Fatal(code)
	}
	if code, _ := call("PUT", `{"on":false}`); code != 200 {
		t.Fatal(code)
	}
}
