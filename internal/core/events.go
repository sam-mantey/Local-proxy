package core

import "sync"

// Event types emitted by the engine.
const (
	EventFlow           = "flow"            // Data: FlowSummary
	EventQueue          = "queue"           // Data: []intercept.Item
	EventStatus         = "status"          // Data: Status
	EventRepeaterOpen   = "repeater:open"   // Data: RepeaterTab
	EventHistoryClear   = "history:clear"   // Data: nil
	EventHistoryRefresh = "history:refresh" // Data: nil; rows changed in bulk, reload
	EventSettings       = "settings"        // Data: Settings
	EventScope          = "scope"           // Data: []scope.Rule; the scope changed
	EventSiteMapReload  = "sitemap:reload"  // Data: nil; site map entries were removed
	EventConfig         = "config"          // Data: ConfigReport; a configuration file was loaded (or failed to)
)

// Event is a notification for UIs.
type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

// Bus fans events out to subscribers. Delivery is synchronous; subscribers
// must not block.
type Bus struct {
	mu   sync.RWMutex
	subs map[int]func(Event)
	next int
}

func newBus() *Bus { return &Bus{subs: map[int]func(Event){}} }

// Subscribe registers fn and returns an unsubscribe function.
func (b *Bus) Subscribe(fn func(Event)) func() {
	b.mu.Lock()
	id := b.next
	b.next++
	b.subs[id] = fn
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		delete(b.subs, id)
		b.mu.Unlock()
	}
}

// Emit publishes an event.
func (b *Bus) Emit(typ string, data any) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, fn := range b.subs {
		fn(Event{Type: typ, Data: data})
	}
}
