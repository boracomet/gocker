package cli

import (
	"net/http"
	"strings"
	"testing"
)

func TestMCP(t *testing.T) {
	f := newFake(t)
	signIn(t, f)
	f.json("POST /mcp", `{"jsonrpc":"2.0","id":7,"result":{}}`)
	r := runWith(t, stdin("{\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"ping\"}\n\n{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n"), "mcp")
	r.want(t, 0, `{"jsonrpc":"2.0","id":7,"result":{}}`+"\n")
	if got := f.body("POST /mcp"); got != `{"jsonrpc":"2.0","id":7,"method":"ping"}` {
		t.Errorf("the panel got %q", got)
	}
	f.handle("POST /mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"unauthorized","message":{"en":"no","tr":"yok"}}}`))
	})
	r = runWith(t, stdin(`{"jsonrpc":"2.0","id":"a","method":"ping"}`), "mcp")
	r.want(t, 0, `"id":"a"`, `"code":-32000`)
	if strings.Count(r.out, "\n") != 1 {
		t.Errorf("more than one line: %q", r.out)
	}
}
