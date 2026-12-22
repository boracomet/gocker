package events

import (
	"sync"
	"testing"
)

func TestBus(t *testing.T) {
	b := New()
	a, endA := b.Subscribe("x")
	other, endOther := b.Subscribe("y")
	defer endOther()
	b.Publish("x", Message{Event: "log", Data: 1})
	if m := <-a; m.Event != "log" || m.Data != 1 {
		t.Fatalf("got %+v", m)
	}
	select {
	case m := <-other:
		t.Fatalf("a message reached the wrong topic: %+v", m)
	default:
	}
	endA()
	endA() // ending twice is fine
	if _, open := <-a; open {
		t.Fatal("the channel must be closed")
	}
	b.Publish("x", Message{}) // nobody listens, nothing happens
	if len(b.subs) != 1 {
		t.Fatalf("an empty topic stays in memory: %d", len(b.subs))
	}
}

// A slow browser must never hold up a deployment.
func TestPublishNeverBlocks(t *testing.T) {
	b := New()
	ch, end := b.Subscribe("x")
	for i := range 1000 {
		b.Publish("x", Message{Data: i})
	}
	if len(ch) != cap(ch) {
		t.Fatalf("%d of %d kept", len(ch), cap(ch))
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 200 {
				b.Publish("x", Message{})
			}
		})
	}
	end()
	wg.Wait()
}
