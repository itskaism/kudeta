// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"fmt"
	"sync"

	"github.com/itskaism/kudeta/db"
)

// BroadcastEvent pairs an Activity with its pre-marshaled SSE frame so
// concurrent SSE subscribers share one JSON serialization per publish.
type BroadcastEvent struct {
	Activity db.Activity
	SSEFrame []byte
}

// Broadcaster is a per-task fan-out for live activity. The engine publishes at
// its single append point; SSE handlers subscribe per task, so the stored event
// and the live stream originate from the same call.
type Broadcaster struct {
	mu      sync.RWMutex
	subs    map[string]map[chan db.Activity]struct{}
	sseSubs map[string]map[chan BroadcastEvent]struct{}
}

func NewBroadcaster() *Broadcaster {
	return &Broadcaster{
		subs:    make(map[string]map[chan db.Activity]struct{}),
		sseSubs: make(map[string]map[chan BroadcastEvent]struct{}),
	}
}

// Subscribe returns a buffered activity channel and an idempotent unsubscribe.
func (b *Broadcaster) Subscribe(task string) (<-chan db.Activity, func()) {
	ch := make(chan db.Activity, 256)
	b.mu.Lock()
	if b.subs == nil {
		b.subs = make(map[string]map[chan db.Activity]struct{})
	}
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

// SubscribeSSE returns a buffered channel carrying pre-marshaled SSE frames
// alongside each Activity, and an idempotent unsubscribe.
func (b *Broadcaster) SubscribeSSE(task string) (<-chan BroadcastEvent, func()) {
	ch := make(chan BroadcastEvent, 256)
	b.mu.Lock()
	if b.sseSubs == nil {
		b.sseSubs = make(map[string]map[chan BroadcastEvent]struct{})
	}
	set := b.sseSubs[task]
	if set == nil {
		set = make(map[chan BroadcastEvent]struct{})
		b.sseSubs[task] = set
	}
	set[ch] = struct{}{}
	b.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			b.mu.Lock()
			if set := b.sseSubs[task]; set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(b.sseSubs, task)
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
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subs[task] {
		select {
		case ch <- a:
		default:
		}
	}
	sseSet := b.sseSubs[task]
	if len(sseSet) == 0 {
		return
	}
	encoded, _ := json.Marshal(activityDTO(a))
	var frame []byte
	if a.Kind == "progress" || a.ID == 0 {
		frame = fmt.Appendf(nil, "data: %s\n\n", encoded)
	} else {
		frame = fmt.Appendf(nil, "id: %d\ndata: %s\n\n", a.ID, encoded)
	}
	ev := BroadcastEvent{Activity: a, SSEFrame: frame}
	for ch := range sseSet {
		select {
		case ch <- ev:
		default:
		}
	}
}
