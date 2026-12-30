package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"
)

// longAgo is a deadline that makes a blocked connection fail at once.
var longAgo = time.Unix(1, 0)

// errSuperseded means that a newer request for the same Upload has arrived.
var errSuperseded = errors.New("a newer request has taken over")

// uploadTurns makes sure that only one request at a time writes to an Upload,
// and that it is the newest one.
type uploadTurns struct {
	mu      sync.Mutex
	uploads map[string]*uploadTurn
}

type uploadTurn struct {
	newest  *uploadRequest // running or waiting; nil if it has given up
	running *uploadRequest // may still be writing, even if it is not the newest
}

type uploadRequest struct {
	cut        func()        // makes the request end soon, if it is running
	superseded chan struct{} // closed when a newer request arrives
	done       chan struct{} // closed when the request no longer writes
	prevails   bool          // newer requests wait for the end instead of superseding it
}

func newUploadRequest(cut func()) *uploadRequest {
	return &uploadRequest{cut: cut, superseded: make(chan struct{}), done: make(chan struct{})}
}

func newUploadTurns() *uploadTurns {
	return &uploadTurns{uploads: map[string]*uploadTurn{}}
}

// takeOver cuts the running request for the Upload key and waits for its end.
// Then it is the caller's turn, until it calls end. If a newer request arrives,
// the function cut must make the caller end soon; it is not called after end.
// If that happens while the caller is still waiting, the error is errSuperseded.
func (ts *uploadTurns) takeOver(ctx context.Context, key string, cut func()) (end func(), err error) {
	return ts.take(ctx, key, newUploadRequest(cut))
}

// takeAndPrevail is like takeOver, but newer requests wait until the caller calls
// end. So it is always the caller's turn in the end.
func (ts *uploadTurns) takeAndPrevail(key string) (end func()) {
	me := newUploadRequest(func() {})
	me.prevails = true
	end, err := ts.take(context.Background(), key, me)
	if err != nil {
		panic(err) // nothing can supersede or cancel it
	}
	return end
}

func (ts *uploadTurns) take(ctx context.Context, key string, me *uploadRequest) (end func(), err error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for turn := ts.uploads[key]; turn != nil && turn.newest != nil && turn.newest.prevails; turn = ts.uploads[key] {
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
	turn := ts.uploads[key]
	if turn == nil {
		turn = &uploadTurn{}
		ts.uploads[key] = turn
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
			return nil, errSuperseded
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

// takeIfIdle is like takeOver, but does nothing if there is any request for the
// Upload key. Newer requests wait for the end, they cannot cut the caller.
func (ts *uploadTurns) takeIfIdle(key string) (end func(), ok bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.uploads[key] != nil {
		return nil, false
	}
	me := newUploadRequest(func() {})
	turn := &uploadTurn{newest: me, running: me}
	ts.uploads[key] = turn
	return func() { ts.end(key, turn, me) }, true
}

// cutAll cuts the running requests for all Uploads whose keys begin with prefix, without
// waiting for their end. Those that are waiting for their turn then get it.
func (ts *uploadTurns) cutAll(prefix string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for key, turn := range ts.uploads {
		if strings.HasPrefix(key, prefix) && turn.running != nil {
			turn.running.cut()
		}
	}
}

func (ts *uploadTurns) end(key string, turn *uploadTurn, me *uploadRequest) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	close(me.done)
	turn.running = nil
	if turn.newest == me {
		turn.newest = nil
	}
	ts.tidy(key, turn)
}

func (ts *uploadTurns) tidy(key string, turn *uploadTurn) {
	if turn.newest == nil && turn.running == nil {
		delete(ts.uploads, key)
	}
}

// cuttableAnswer answers a request whose body can be cut while it arrives.
//
// If a connection is cut, Go cancels the context of its request, and also of all
// later requests on the same connection. So it must be closed after the answer.
// Once that has begun, there is nothing left to cut.
type cuttableAnswer struct {
	http.ResponseWriter
	mu       sync.Mutex
	isCut    bool
	hasBegun bool
}

func (a *cuttableAnswer) cut() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.hasBegun {
		a.isCut = true
		http.NewResponseController(a.ResponseWriter).SetReadDeadline(longAgo)
	}
}

// allowUntil lets the body arrive until t, or at any time if t is zero, unless the request was
// cut.
func (a *cuttableAnswer) allowUntil(t time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.isCut {
		http.NewResponseController(a.ResponseWriter).SetReadDeadline(t)
	}
}

func (a *cuttableAnswer) wasCut() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.isCut
}

func (a *cuttableAnswer) WriteHeader(status int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.hasBegun = true
	if a.isCut {
		a.Header().Set("Connection", "close")
	}
	a.ResponseWriter.WriteHeader(status)
}

// transfers are running requests that can be cut: those for the content of Files, by the ID in
// the link, or those with an API Key, by its ID. They can take hours.
type transfers struct {
	mu      sync.Mutex
	running map[string]map[*transfer]bool
}

type transfer struct {
	cut   func()
	isCut bool
}

func newTransfers() *transfers {
	return &transfers{running: map[string]map[*transfer]bool{}}
}

// start registers a transfer until end is called, which reports whether it was
// cut. The function cut must make it end soon; it is not called after end.
func (ds *transfers) start(id string, cut func()) (end func() (wasCut bool)) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	d := &transfer{cut: cut}
	if ds.running[id] == nil {
		ds.running[id] = map[*transfer]bool{}
	}
	ds.running[id][d] = true
	return func() bool {
		ds.mu.Lock()
		defer ds.mu.Unlock()
		delete(ds.running[id], d)
		if len(ds.running[id]) == 0 {
			delete(ds.running, id)
		}
		return d.isCut
	}
}

// isRunning reports whether there is a transfer with this ID.
func (ds *transfers) isRunning(id string) bool {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	return len(ds.running[id]) > 0
}

// cutAll cuts all transfers with this ID, without waiting for their end.
func (ds *transfers) cutAll(id string) {
	ds.mu.Lock()
	defer ds.mu.Unlock()
	for d := range ds.running[id] {
		if !d.isCut {
			d.isCut = true
			d.cut()
		}
	}
}
