// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"sync"

	"github.com/itskaism/kudeta/db"
)

// Broadcaster is a per-task fan-out for live activity. The engine publishes at
// its single append point; SSE handlers subscribe per task, so the stored event
// and the live stream originate from the same call.
type Broadcaster struct {
	mu   sync.Mutex
	subs map[string]map[chan db.Activity]struct{}
}

func NewBroadcaster() *Broadcaster {
	return &Broadcaster{subs: make(map[string]map[chan db.Activity]struct{})}
}

// Subscribe returns a buffered activity channel and an idempotent unsubscribe.
func (b *Broadcaster) Subscribe(task string) (<-chan db.Activity, func()) {
	ch := make(chan db.Activity, 256)
	b.mu.Lock()
	set := b.subs[task]
	if set == nil {
		set = make(map[chan db.Activity]struct{})
		b.subs[task] = set
	}
	set[ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if set := b.subs[task]; set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(b.subs, task)
				}
			}
			b.mu.Unlock()
			close(ch)
		})
	}
}

// Publish is non-blocking: a full subscriber buffer drops the event, and the
// client reconnects with its cursor to catch up from the database.
func (b *Broadcaster) Publish(task string, a db.Activity) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs[task] {
		select {
		case ch <- a:
		default:
		}
	}
}
