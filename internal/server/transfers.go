package server

import (
	"net/http"
	"sync"
	"time"
)

// longAgo is a deadline that makes a blocked connection fail at once.
var longAgo = time.Unix(1, 0)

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
