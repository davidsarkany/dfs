package turns

import (
	"context"
	"slices"
	"testing"
	"testing/synctest"
)

// A writer is running and a discard waits for its end. A later request must not
// supersede the discard, but wait for it.
func TestDiscardPrevailsOverLaterRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := New()
		wasCut := false
		endWriter, err := all.TakeOver(t.Context(), "x", func() { wasCut = true })
		if err != nil {
			t.Fatal(err)
		}

		turns := make(chan string, 2)
		var endDiscard, endLater func()
		go func() {
			endDiscard = all.TakeAndPrevail("x")
			turns <- "discard"
		}()
		synctest.Wait()
		if !wasCut {
			t.Error("the discard has not cut the writer")
		}
		go func() {
			var err error
			if endLater, err = all.TakeOver(t.Context(), "x", func() {}); err != nil {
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
		if len(all.entries) != 0 {
			t.Error("something is left behind")
		}
	})
}

// The first request runs, the second waits for it, and then comes a third.
func TestNewestRequestWins(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := New()
		type result struct {
			name string
			err  error
			cut  bool
			end  func()
		}
		results := make(chan *result, 3)
		request := func(name string) {
			r := &result{name: name}
			end, err := all.TakeOver(t.Context(), "x", func() { r.cut = true })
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
		if r := next(); r == nil || r.name != "second" || r.err != ErrSuperseded {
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

// Somebody who is gone while waiting must not keep the others from their turn.
func TestGivingUpWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := New()
		end, err := all.TakeOver(t.Context(), "x", func() {})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		gaveUp := make(chan error, 1)
		go func() {
			_, err := all.TakeOver(ctx, "x", func() { t.Error("it was cut without having the turn") })
			gaveUp <- err
		}()
		synctest.Wait()
		cancel()
		if err := <-gaveUp; err != context.Canceled {
			t.Errorf("it gave up with %v", err)
		}
		if _, ok := all.TakeIfIdle("x"); ok {
			t.Error("the first request still has the turn")
		}
		end()
		if len(all.entries) != 0 {
			t.Error("something is left behind")
		}
	})
}

func TestTakeIfIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := New()
		end, ok := all.TakeIfIdle("x")
		if !ok {
			t.Fatal("it is not idle")
		}
		if _, ok := all.TakeIfIdle("x"); ok {
			t.Error("two have the turn")
		}
		endOther, ok := all.TakeIfIdle("y")
		if !ok {
			t.Fatal("another key is not idle")
		}
		endOther()

		later := make(chan func(), 1)
		go func() {
			end, err := all.TakeOver(t.Context(), "x", func() {})
			if err != nil {
				t.Error(err)
			}
			later <- end
		}()
		synctest.Wait()
		if len(later) > 0 {
			t.Error("a later request did not wait")
		}
		end()
		(<-later)()
		if len(all.entries) != 0 {
			t.Error("something is left behind")
		}
	})
}

func TestCutAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		all := New()
		var cut []string
		ends := map[string]func(){}
		for _, key := range []string{"1/a", "1/b", "1/ended", "11/a"} {
			end, err := all.TakeOver(t.Context(), key, func() { cut = append(cut, key) })
			if err != nil {
				t.Fatal(err)
			}
			ends[key] = end
		}
		ends["1/ended"]() // so there is nothing to cut any more
		all.CutAll("1/")
		slices.Sort(cut) // they are cut in any order
		if !slices.Equal(cut, []string{"1/a", "1/b"}) {
			t.Errorf("cut: %q", cut)
		}

		// Whoever waits is not cut, but gets the turn.
		later := make(chan func(), 1)
		go func() {
			end, err := all.TakeOver(t.Context(), "11/a", func() { t.Error("the waiting request was cut") })
			if err != nil {
				t.Error(err)
			}
			later <- end
		}()
		synctest.Wait()
		all.CutAll("11/")
		ends["11/a"]()
		(<-later)()
	})
}

// After the end of a request, the next one still has to wake up. Until then, nobody runs.
func TestCutAllBetweenTwoRequests(t *testing.T) {
	all := New()
	all.entries["x"] = &entry{newest: newRequest(func() { t.Error("the waiting request was cut") })}
	all.CutAll("x")
}
