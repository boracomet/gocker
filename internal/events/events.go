// Package events carries live lines (build logs, status changes) from the module
// that makes them to every browser that is watching.
package events

import "sync"

// Message is one live update.
type Message struct {
	Event string `json:"event"` // e.g. "log", "status", "end"
	Data  any    `json:"data"`
}

// Bus is an in-memory publish/subscribe hub. The zero value is not usable; call New.
type Bus struct {
	mu   sync.Mutex
	subs map[string]map[chan Message]struct{}
}

// New returns an empty bus.
func New() *Bus { return &Bus{subs: map[string]map[chan Message]struct{}{}} }

// Topics.
const TopicPanel = "panel" // app and deployment status changes: Data has appId (and repoId for access checks)

// DeployTopic carries the log lines and the final status of one deployment.
func DeployTopic(deploymentID string) string { return "deploy:" + deploymentID }

// Publish never blocks: a browser that cannot keep up misses messages.
func (b *Bus) Publish(topic string, m Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[topic] {
		select {
		case ch <- m:
		default:
		}
	}
}

// Subscribe returns a channel of messages and the function that ends the subscription and closes it.
func (b *Bus) Subscribe(topic string) (<-chan Message, func()) {
	ch := make(chan Message, 256)
	b.mu.Lock()
	if b.subs[topic] == nil {
		b.subs[topic] = map[chan Message]struct{}{}
	}
	b.subs[topic][ch] = struct{}{}
	b.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.subs[topic], ch)
			if len(b.subs[topic]) == 0 {
				delete(b.subs, topic)
			}
			close(ch)
			b.mu.Unlock()
		})
	}
}
