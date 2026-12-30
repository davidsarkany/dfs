package server

import (
	"testing"
	"testing/synctest"
)

// A writer is running and a discard waits for its end. A later request must not
// supersede the discard, but wait for it.
func TestDiscardPrevailsOverLaterRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		uploads := newUploadTurns()
		wasCut := false
		endWriter, err := uploads.takeOver(t.Context(), "x", func() { wasCut = true })
		if err != nil {
			t.Fatal(err)
		}

		turns := make(chan string, 2)
		var endDiscard, endLater func()
		go func() {
			endDiscard = uploads.takeAndPrevail("x")
			turns <- "discard"
		}()
		synctest.Wait()
		if !wasCut {
			t.Error("the discard has not cut the writer")
		}
		go func() {
			var err error
			if endLater, err = uploads.takeOver(t.Context(), "x", func() {}); err != nil {
				t.Error(err)
			}
			turns <- "later request"
		}()
		expectTurn := func(when, want string) {
			t.Helper()
			synctest.Wait()
			got := ""
			select {
			case got = <-turns:
			default:
			}
			if got != want || len(turns) > 0 {
				t.Fatalf("%s, it is the turn of %q, want %q", when, got, want)
			}
		}
		expectTurn("while the writer is running", "")
		endWriter()
		expectTurn("after the writer", "discard")
		expectTurn("during the discard", "")
		endDiscard()
		expectTurn("after the discard", "later request")
		endLater()
		if len(uploads.uploads) != 0 {
			t.Error("something is left behind")
		}
	})
}

// The first request runs, the second waits for it, and then comes a third.
func TestNewestUploadRequestWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		uploads := newUploadTurns()
		type result struct {
			name string
			err  error
			cut  bool
			end  func()
		}
		results := make(chan *result, 3)
		request := func(name string) {
			r := &result{name: name}
			end, err := uploads.takeOver(t.Context(), "x", func() { r.cut = true })
			if r.err = err; err == nil {
				r.end = end
			}
			results <- r
		}
		next := func() *result {
			synctest.Wait()
			select {
			case r := <-results:
				return r
			default:
				return nil
			}
		}

		go request("first")
		first := next()
		go request("second")
		if r := next(); r != nil || !first.cut {
			t.Fatalf("the second request did not cut the first and wait for it: %+v", r)
		}
		go request("third")
		if r := next(); r == nil || r.name != "second" || r.err == nil {
			t.Fatalf("the second request did not give up: %+v", r)
		}
		if r := next(); r != nil {
			t.Fatalf("%s did not wait for the first", r.name)
		}
		first.end()
		third := next()
		if third == nil || third.name != "third" || third.err != nil || third.cut {
			t.Fatalf("the third request has not taken over: %+v", third)
		}
		third.end()
	})
}
