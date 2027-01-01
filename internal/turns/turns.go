// Package turns lets only one request at a time work on something, and always the newest one.
package turns

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// ErrSuperseded means that a newer request with the same key has arrived.
var ErrSuperseded = errors.New("a newer request has taken over")

// Turns makes sure that only one request at a time has the turn of a key, and that it is the
// newest one. It is safe for concurrent use.
type Turns struct {
	mu      sync.Mutex
	entries map[string]*entry
}

// entry is what is known about a key. There is none if nobody runs or waits.
type entry struct {
	newest  *request // running or waiting; nil if it has given up
	running *request // may still be busy, even if it is not the newest
}

type request struct {
	cut        func()        // makes the request end soon, if it is running
	superseded chan struct{} // closed when a newer request arrives
	done       chan struct{} // closed when the turn of the request has ended
	prevails   bool          // newer requests wait for the end instead of superseding it
}

func newRequest(cut func()) *request {
	return &request{cut: cut, superseded: make(chan struct{}), done: make(chan struct{})}
}

// New returns Turns that nobody has.
func New() *Turns {
	return &Turns{entries: map[string]*entry{}}
}

// TakeOver cuts the running request with this key and waits for its end.
// Then it is the caller's turn, until it calls end. If a newer request arrives,
// the function cut must make the caller end soon; it is not called after end.
// If that happens while the caller is still waiting, the error is ErrSuperseded.
//
// The function cut can be called several times. It must return at once and not use these
// Turns, or both would wait for each other.
func (ts *Turns) TakeOver(ctx context.Context, key string, cut func()) (end func(), err error) {
	return ts.take(ctx, key, newRequest(cut))
}

// TakeAndPrevail is like TakeOver, but newer requests wait until the caller calls
// end. So it is always the caller's turn in the end.
func (ts *Turns) TakeAndPrevail(key string) (end func()) {
	me := newRequest(func() {})
	me.prevails = true
	end, err := ts.take(context.Background(), key, me)
	if err != nil {
		panic(err) // nothing can supersede or cancel it
	}
	return end
}

func (ts *Turns) take(ctx context.Context, key string, me *request) (end func(), err error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for turn := ts.entries[key]; turn != nil && turn.newest != nil && turn.newest.prevails; turn = ts.entries[key] {
		done := turn.newest.done
		ts.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		ts.mu.Lock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	turn := ts.entries[key]
	if turn == nil {
		turn = &entry{}
		ts.entries[key] = turn
	}
	if turn.newest != nil {
		close(turn.newest.superseded)
		if turn.newest == turn.running {
			turn.running.cut()
		}
	}
	turn.newest = me

	if running := turn.running; running != nil {
		ts.mu.Unlock()
		select {
		case <-running.done:
		case <-me.superseded:
		case <-ctx.Done():
		}
		ts.mu.Lock()
		if turn.newest != me {
			return nil, ErrSuperseded
		}
		// Nobody else can have started, because only the newest request does.
		if err := ctx.Err(); err != nil {
			turn.newest = nil
			ts.tidy(key, turn)
			return nil, err
		}
	}
	turn.running = me
	return func() { ts.end(key, turn, me) }, nil
}

// TakeIfIdle is like TakeOver, but does nothing if there is any request with this
// key. Newer requests wait for the end, they cannot cut the caller.
func (ts *Turns) TakeIfIdle(key string) (end func(), ok bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.entries[key] != nil {
		return nil, false
	}
	me := newRequest(func() {})
	turn := &entry{newest: me, running: me}
	ts.entries[key] = turn
	return func() { ts.end(key, turn, me) }, true
}

// CutAll cuts the running requests of all keys that begin with prefix, without
// waiting for their end. Those that are waiting for their turn then get it.
func (ts *Turns) CutAll(prefix string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for key, turn := range ts.entries {
		if strings.HasPrefix(key, prefix) && turn.running != nil {
			turn.running.cut()
		}
	}
}

func (ts *Turns) end(key string, turn *entry, me *request) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	close(me.done)
	turn.running = nil
	if turn.newest == me {
		turn.newest = nil
	}
	ts.tidy(key, turn)
}

func (ts *Turns) tidy(key string, turn *entry) {
	if turn.newest == nil && turn.running == nil {
		delete(ts.entries, key)
	}
}
