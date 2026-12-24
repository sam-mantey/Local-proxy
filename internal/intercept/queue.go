// Package intercept holds requests/responses paused by the proxy until the
// user (or an AI agent) decides to forward, modify or drop them.
package intercept

import (
	"context"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Kind of intercepted message.
type Kind string

const (
	KindRequest  Kind = "request"
	KindResponse Kind = "response"
)

// Action chosen for an intercepted message.
type Action string

const (
	Forward Action = "forward"
	Drop    Action = "drop"
)

// Item is a paused message.
type Item struct {
	ID      int64     `json:"id"`
	Kind    Kind      `json:"kind"`
	Time    time.Time `json:"time"`
	Method  string    `json:"method"`
	URL     string    `json:"url"`
	Host    string    `json:"host"`
	Port    int       `json:"port"`
	TLS     bool      `json:"tls"`
	Status  int       `json:"status,omitempty"` // responses only
	Raw     string    `json:"raw"`
	Request string    `json:"request,omitempty"` // for responses: the request that produced it
	// ClientProto is the HTTP version between the client and LightProxy;
	// UpstreamProto the one LightProxy uses (or used) towards the server.
	// For a request they differ when it will be translated (HTTP/2 client,
	// HTTP/1.1 upstream); a response's Raw is as the server sent it.
	ClientProto   string `json:"clientProto"`
	UpstreamProto string `json:"upstreamProto"`

	done chan Decision
}

// Decision is the outcome for an item.
type Decision struct {
	Action Action
	// Raw replaces the message if non-empty (edited by the user).
	Raw []byte
	// InterceptResponse asks to also pause the response to this request.
	InterceptResponse bool
}

// ErrNotFound is returned when resolving an unknown/already-resolved item.
var ErrNotFound = errors.New("intercept: item not found")

// Queue is a set of pending items.
type Queue struct {
	mu       sync.Mutex
	items    map[int64]*Item
	nextID   atomic.Int64
	onChange func()
}

// New creates a Queue. onChange (may be nil) is called after every change.
func New(onChange func()) *Queue {
	return &Queue{items: map[int64]*Item{}, onChange: onChange}
}

func (q *Queue) changed() {
	if q.onChange != nil {
		go q.onChange()
	}
}

// Wait adds it to the queue and blocks until resolved or ctx is done. On ctx
// cancellation (e.g. client disconnected) the item is removed and dropped.
func (q *Queue) Wait(ctx context.Context, it *Item) Decision {
	it.ID = q.nextID.Add(1)
	it.Time = time.Now()
	it.done = make(chan Decision, 1)
	q.mu.Lock()
	q.items[it.ID] = it
	q.mu.Unlock()
	q.changed()
	select {
	case d := <-it.done:
		return d
	case <-ctx.Done():
		q.mu.Lock()
		delete(q.items, it.ID)
		q.mu.Unlock()
		q.changed()
		return Decision{Action: Drop}
	}
}

// Resolve applies a decision to a pending item.
func (q *Queue) Resolve(id int64, d Decision) error {
	q.mu.Lock()
	it, ok := q.items[id]
	if ok {
		delete(q.items, id)
	}
	q.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	it.done <- d
	q.changed()
	return nil
}

// ForwardAll forwards every pending item unchanged.
func (q *Queue) ForwardAll() int {
	q.mu.Lock()
	items := q.items
	q.items = map[int64]*Item{}
	q.mu.Unlock()
	for _, it := range items {
		it.done <- Decision{Action: Forward}
	}
	if len(items) > 0 {
		q.changed()
	}
	return len(items)
}

// List returns a snapshot of pending items, oldest first.
func (q *Queue) List() []Item {
	q.mu.Lock()
	out := make([]Item, 0, len(q.items))
	for _, it := range q.items {
		out = append(out, *it)
	}
	q.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Get returns a pending item by id.
func (q *Queue) Get(id int64) (Item, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	it, ok := q.items[id]
	if !ok {
		return Item{}, false
	}
	return *it, true
}

// Len returns the number of pending items.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}
