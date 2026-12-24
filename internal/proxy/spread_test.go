package proxy

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/boracomet/gocker/internal/core"
)

func several(t *testing.T, targets ...string) *Proxy {
	t.Helper()
	r := route("blog", targets[0], plain("blog.test"))
	r.Also = targets[1:]
	p := New(Options{})
	p.Apply([]core.Route{r})
	return p
}

func TestVisitorsAreSpreadOverTheCopies(t *testing.T) {
	a, b, c := backend(t, says("a")), backend(t, says("b")), backend(t, says("c"))
	p, count, first := several(t, a, b, c), map[string]int{}, map[int]string{}
	for i := range 600 {
		got := ask(p, "GET", "http://blog.test/", from(fmt.Sprintf("198.51.%d.%d", i/250, i%250+1))).Body.String()
		first[i] = got
		count[got]++
	}
	for _, x := range []string{"a", "b", "c"} {
		if count[x] < 140 {
			t.Fatalf("visitors: %v", count)
		}
	}
	p = several(t, c, a) // one copy is gone, and the order is another one
	for i := range 600 {
		got := ask(p, "GET", "http://blog.test/", from(fmt.Sprintf("198.51.%d.%d", i/250, i%250+1))).Body.String()
		if first[i] != "b" && got != first[i] {
			t.Fatalf("visitor %d moved from %s to %s", i, first[i], got)
		}
	}
}

func TestAnotherCopyAnswers(t *testing.T) {
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	refuses := gone.Addr().String()
	_ = gone.Close()
	silent, err := net.Listen("tcp", "127.0.0.1:0") // takes the connection and drops it, as Docker does while a program starts
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			_, _ = c.Read(make([]byte, 1))
			_ = c.Close()
		}
	}()
	echo := backend(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s %s %d", r.Method, r.Host, len(b))
	})
	send := func(p *Proxy, i int, method string, size int) *httptest.ResponseRecorder {
		return ask(p, method, "http://blog.test/", func(r *http.Request) {
			from(fmt.Sprintf("198.51.100.%d", i+1))(r)
			if size > 0 {
				r.Body, r.ContentLength = io.NopCloser(strings.NewReader(strings.Repeat("x", size))), int64(size)
			}
		})
	}
	p := several(t, refuses, echo)
	for i := range 20 {
		if w := send(p, i, "GET", 0); w.Body.String() != "GET blog.test 0" {
			t.Fatalf("page: %d %q", w.Code, w.Body)
		}
		for _, size := range []int{10, 3 << 20} { // nothing of it was sent yet, so it can go to the other one
			if w := send(p, i, "POST", size); w.Body.String() != fmt.Sprintf("POST blog.test %d", size) {
				t.Fatalf("form of %d bytes: %d %q", size, w.Code, w.Body)
			}
		}
	}
	p = several(t, silent.Addr().String(), echo)
	once, both := 0, 0
	for i := range 20 {
		if w := send(p, i, "GET", 0); w.Code != 200 {
			t.Fatalf("page: %d", w.Code)
		}
		if w := send(p, i, "POST", 10); w.Code == 200 {
			both++
		} else {
			once++ // the first copy may have done something with it
		}
	}
	if once == 0 || both == 0 {
		t.Fatalf("%d forms were not sent twice, %d arrived", once, both)
	}
	if w := send(several(t, refuses, refuses), 1, "GET", 0); w.Code != http.StatusBadGateway {
		t.Fatalf("no copy at all: %d", w.Code)
	}
}

// Docker answers for a container that has just ended: it takes the connection and closes it at once, often before
// the request was written. Go has several errors for that, depending on who was faster.
func TestAnotherCopyAnswersWhenTheDoorCloses(t *testing.T) {
	door, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer door.Close()
	go func() {
		for {
			c, err := door.Accept()
			if err != nil {
				return
			}
			go func() {
				time.Sleep(20 * time.Microsecond)
				_ = c.Close()
			}()
		}
	}()
	p := several(t, door.Addr().String(), backend(t, says("here")))
	var failed atomic.Int64
	var visitors sync.WaitGroup
	for n := range 4 { // the moment is met only when several come at once
		visitors.Go(func() {
			for i := range 1000 {
				if w := ask(p, "GET", "http://blog.test/", from(fmt.Sprintf("198.%d.%d.%d", 51+n, i/250, i%250+1))); w.Body.String() != "here" {
					failed.Add(1)
				}
			}
		})
	}
	visitors.Wait()
	if failed.Load() > 0 {
		t.Fatalf("%d of 4000 visitors saw an error", failed.Load())
	}
}
