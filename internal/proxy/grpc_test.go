package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

// An app that speaks gRPC only understands HTTP/2 without encryption. Both sides talk in turns, and how a call went
// stands in the trailers.
func TestGRPC(t *testing.T) {
	app := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/grpc")
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		b := make([]byte, 5)
		for {
			if _, err := io.ReadFull(r.Body, b); err != nil {
				break
			}
			_, _ = w.Write([]byte("re:" + string(b)))
			_ = http.NewResponseController(w).Flush()
		}
		w.Header().Set(http.TrailerPrefix+"Grpc-Status", "0")
	}))
	app.Config.Protocols = new(http.Protocols)
	app.Config.Protocols.SetUnencryptedHTTP2(true) // and nothing else
	app.Start()
	defer app.Close()

	p := New(Options{})
	p.stall = 50 * time.Millisecond // a call that is quiet for longer goes on
	p.Apply([]core.Route{route("rpc", app.Listener.Addr().String(), plain("rpc.example.com"))})
	front := httptest.NewUnstartedServer(p)
	front.EnableHTTP2 = true
	front.StartTLS()
	defer front.Close()

	in, out := io.Pipe()
	r, _ := http.NewRequest("POST", front.URL+"/greet.Greeter/Hello", in)
	r.Host = "rpc.example.com"
	r.Header.Set("Content-Type", "application/grpc+proto")
	r.Header.Set("Te", "trailers")
	res, err := front.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.ProtoMajor != 2 {
		t.Fatalf("%d over %s", res.StatusCode, res.Proto)
	}
	for _, word := range []string{"hello", "again"} {
		time.Sleep(120 * time.Millisecond)
		if _, err := io.WriteString(out, word); err != nil {
			t.Fatal(err)
		}
		b := make([]byte, 8)
		if _, err := io.ReadFull(res.Body, b); err != nil || string(b) != "re:"+word {
			t.Fatalf("%q %v", b, err)
		}
	}
	_ = out.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil || res.Trailer.Get("Grpc-Status") != "0" {
		t.Errorf("how it went: %v %v", res.Trailer, err)
	}
}
