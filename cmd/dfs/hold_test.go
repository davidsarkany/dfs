package main

import (
	"database/sql"
	"database/sql/driver"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// hold stops the server's database at test_hold(name), which a test puts into a view or
// a trigger, until the test releases it. So the test decides what happens meanwhile.
//
// If the test does not release it, for example because one of its own requests is held
// too, the server goes on after holdTimeout and the test fails.
type hold struct {
	reach    func()
	reached  chan struct{}
	release  func()
	released chan struct{}
	timedOut atomic.Bool // reported at the end of the test, because only then is t safe to use
}

const holdTimeout = time.Minute

var holds sync.Map // by name

// registerHold must be called before any database is opened.
func registerHold() {
	sqlite.MustRegisterScalarFunction("test_hold", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		if h, ok := holds.Load(args[0]); ok {
			h.(*hold).wait()
		}
		return int64(1), nil
	})
}

func (h *hold) wait() {
	h.reach()
	select {
	case <-h.released:
	case <-time.After(holdTimeout):
		h.timedOut.Store(true)
		h.release()
	}
}

func newHold(t *testing.T, name string) *hold {
	h := &hold{reached: make(chan struct{}), released: make(chan struct{})}
	h.reach = sync.OnceFunc(func() { close(h.reached) })
	h.release = sync.OnceFunc(func() { close(h.released) })
	holds.Store(name, h)
	t.Cleanup(func() {
		h.release() // or the server could not stop
		holds.Delete(name)
		if h.timedOut.Load() {
			t.Errorf("the server was held at %q for %v, because the test did not release it", name, holdTimeout)
		}
	})
	return h
}

func (h *hold) waitUntilReached(t *testing.T) {
	t.Helper()
	select {
	case <-h.reached:
	case <-time.After(holdTimeout):
		t.Fatal("the server has not come to the place where it is held")
	}
}

// sendInBackground returns the answer later. If there is none, it has no Response.
func (d *device) sendInBackground(r *http.Request) <-chan page {
	answer := make(chan page, 1)
	go func() {
		resp, err := d.http.Do(r)
		if err != nil {
			d.t.Error(err)
			answer <- page{}
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			d.t.Error(err)
		}
		answer <- page{resp, string(body)}
	}()
	return answer
}

// whileWaiting makes the server wait for its next transaction that writes, because
// somebody else is writing. begin starts what needs it, without waiting for the end. Once
// the server waits, meanwhile is called, and then the server can go on.
//
// It recognises that by the name of BeginTx in database/sql. If that ever changes, the
// tests that use it fail.
//
// Tests that use it must not run in parallel with others.
func (s *service) whileWaiting(t *testing.T, begin, meanwhile func()) {
	t.Helper()
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)&_txlock=immediate"))
	defer db.Close()
	tx := must(db.Begin())
	defer tx.Rollback()
	begin()
	waitFor(t, "a transaction that has to wait", func() bool {
		return strings.Contains(allStacks(), "sql.(*DB).BeginTx(")
	})
	meanwhile()
}

// afterChange changes the database while n requests that want to write are waiting for that.
// The function begin starts them, without waiting for the end. So whatever they have read
// before is no longer true when it is their turn.
//
// It recognises that by the name of a function in SQLite. If that ever changes, the tests
// that use it fail. They must not run in parallel with others.
func (s *service) afterChange(t *testing.T, n int, begin func(), statements ...string) {
	t.Helper()
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"))
	defer db.Close()
	tx := must(db.Begin())
	defer tx.Rollback()
	for _, statement := range statements {
		must(tx.Exec(statement))
	}
	begin()
	waitFor(t, "the requests that have to wait", func() bool {
		return strings.Count(allStacks(), "sqlite.busyHandler(") >= n
	})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// allStacks says what all goroutines are doing.
func allStacks() string {
	stacks := make([]byte, 4<<20)
	return string(stacks[:runtime.Stack(stacks, true)])
}
