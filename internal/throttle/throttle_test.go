package throttle

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"runtime"
	"testing"
	"time"
)

func testFailures(limit int) (f *Failures, clock *time.Time) {
	clock = new(time.Time)
	*clock = time.Unix(1_800_000_000, 0)
	return New(limit, 10*time.Minute, func() time.Time { return *clock }), clock
}

func fail(t *testing.T, f *Failures, key Key, times int) {
	t.Helper()
	for i := range times {
		if wait := f.Failed(key); wait != 0 {
			t.Fatalf("failure %d has to wait %v", i+1, wait)
		}
	}
}

func expectWaits(t *testing.T, f *Failures, key Key, want time.Duration) {
	t.Helper()
	if got := f.Wait(key); got != want {
		t.Fatalf("the wait is %v, want %v", got, want)
	}
}

func testAddress(n int) netip.Prefix {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte(binary.BigEndian.AppendUint32(nil, uint32(n)))), 32)
}

func TestAddressesOfOnePrefixCountTogether(t *testing.T) {
	f, _ := testFailures(2)
	key := func(prefix string) Key { return NewKey(netip.MustParsePrefix(prefix), "") }
	fail(t, f, key("2001:db8::1/64"), 1)
	fail(t, f, key("2001:db8::2/64"), 1)
	expectWaits(t, f, key("2001:db8::/64"), 10*time.Minute)
	expectWaits(t, f, key("2001:db8:0:1::1/64"), 0)
}

// The period slides: what counts is whether the failures are close to each other.
func TestFailuresWithinThePeriod(t *testing.T) {
	f, clock := testFailures(3)
	key := NewKey(testAddress(1), "")
	fail(t, f, key, 1)
	*clock = clock.Add(9 * time.Minute)
	fail(t, f, key, 1)
	*clock = clock.Add(time.Minute) // the first one no longer counts
	fail(t, f, key, 1)
	expectWaits(t, f, key, 0)
	*clock = clock.Add(8 * time.Minute)
	fail(t, f, key, 1)
	expectWaits(t, f, key, 10*time.Minute)

	*clock = clock.Add(10*time.Minute - time.Second)
	if got := f.Failed(key); got != time.Second {
		t.Errorf("a further failure waits %v", got)
	}
	f.Succeeded(key) // must not end the wait
	expectWaits(t, f, key, time.Second)
	*clock = clock.Add(time.Second)
	fail(t, f, key, 2) // starts from zero
	expectWaits(t, f, key, 0)
}

// Time goes on during an operation. If a wait ends in the middle of one, a single
// failure must not start it again.
func TestWaitThatEndsDuringAFailure(t *testing.T) {
	now, step := time.Unix(1_800_000_000, 0), time.Duration(0)
	f := New(3, 10*time.Minute, func() time.Time {
		now = now.Add(step)
		return now.Add(-step)
	})
	key := NewKey(testAddress(1), "")
	fail(t, f, key, 3)

	now, step = now.Add(10*time.Minute-time.Second), time.Second
	if wait := f.Failed(key); wait != time.Second {
		t.Errorf("one second before the end, a failure waits %v", wait)
	}
	step = 0
	now = now.Add(time.Second)
	expectWaits(t, f, key, 0)
	fail(t, f, key, 2)
	expectWaits(t, f, key, 0)
}

// Whoever fails at many targets waits for the others too, but the server does not
// forget the one that matters.
func TestManyTargetsFromOneAddress(t *testing.T) {
	f, _ := testFailures(2)
	address := testAddress(1)
	fail(t, f, NewKey(address, "david"), 2)
	for i := range 3 * maxFailureKeys {
		f.Failed(NewKey(address, fmt.Sprint(i)))
	}
	expectWaits(t, f, NewKey(address, "david"), 10*time.Minute)
	expectWaits(t, f, NewKey(address, "new"), 10*time.Minute)
	expectWaits(t, f, NewKey(testAddress(2), "new"), 0)
	if n := len(f.entries); n > maxTargetsPerAddress+1 {
		t.Errorf("%d entries", n)
	}
}

// failAtMany makes an address fail once at each of these targets.
func failAtMany(t *testing.T, f *Failures, address netip.Prefix, from, to int) {
	t.Helper()
	for i := range to - from {
		fail(t, f, NewKey(address, fmt.Sprint(from+i)), 1)
	}
}

// What many targets share lasts for its own time, even if there is room for further
// targets again by then.
func TestSharedWaitOutlastsOtherFailures(t *testing.T) {
	address := testAddress(1)
	a, b, c := NewKey(address, "a"), NewKey(address, "b"), NewKey(address, "c")

	t.Run("others expire", func(t *testing.T) {
		f, clock := testFailures(2)
		failAtMany(t, f, address, 0, maxTargetsPerAddress/2)
		*clock = clock.Add(4 * time.Minute)
		failAtMany(t, f, address, maxTargetsPerAddress/2, maxTargetsPerAddress)
		*clock = clock.Add(4 * time.Minute)
		fail(t, f, a, 1)
		fail(t, f, b, 1)
		expectWaits(t, f, c, 10*time.Minute)
		*clock = clock.Add(2 * time.Minute) // the first half expires
		expectWaits(t, f, c, 8*time.Minute)
		*clock = clock.Add(4 * time.Minute) // the second half expires
		expectWaits(t, f, c, 4*time.Minute)
		if wait := f.Failed(c); wait != 4*time.Minute {
			t.Errorf("a failure waits %v", wait)
		}
		f.Succeeded(c)
		expectWaits(t, f, c, 4*time.Minute)

		*clock = clock.Add(4 * time.Minute) // from now on, each target counts for itself again
		fail(t, f, a, 1)
		fail(t, f, b, 1)
		expectWaits(t, f, c, 0)
	})
	t.Run("others succeed", func(t *testing.T) {
		f, clock := testFailures(2)
		failAtMany(t, f, address, 0, maxTargetsPerAddress)
		fail(t, f, a, 1)
		fail(t, f, b, 1)
		*clock = clock.Add(time.Minute)
		for i := range 10 {
			f.Succeeded(NewKey(address, fmt.Sprint(i)))
			expectWaits(t, f, c, 9*time.Minute)
		}
		*clock = clock.Add(9 * time.Minute)
		expectWaits(t, f, c, 0)
	})
}

// A success at one target must not clear what many others share.
func TestSuccessDoesNotClearSharedFailures(t *testing.T) {
	f, _ := testFailures(3)
	address := testAddress(1)
	for i := range maxTargetsPerAddress {
		fail(t, f, NewKey(address, fmt.Sprint(i)), 1)
	}
	fail(t, f, NewKey(address, "a"), 1)
	fail(t, f, NewKey(address, "b"), 1)
	f.Succeeded(NewKey(address, "own"))
	fail(t, f, NewKey(address, "c"), 1)
	expectWaits(t, f, NewKey(address, "d"), 10*time.Minute)
}

func TestFailuresUseLittleMemory(t *testing.T) {
	heap := func() int {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int(m.HeapAlloc)
	}
	for name, c := range map[string]struct{ addresses, each int }{
		"many addresses": {3 * maxFailureKeys, 1},
		"many failures":  {2 * maxFailureTimes / 99, 99},
	} {
		t.Run(name, func(t *testing.T) {
			f, clock := testFailures(100)
			before := heap()
			for i := range c.addresses {
				fail(t, f, NewKey(testAddress(i), ""), c.each)
			}
			used := heap() - before
			t.Logf("%d entries, %d times, %d KB", len(f.entries), f.times, used>>10)
			if len(f.entries) > maxFailureKeys || f.times > maxFailureTimes || used > 10<<20 {
				t.Error("too much")
			}
			newest := NewKey(testAddress(c.addresses-1), "")
			fail(t, f, newest, 100-c.each) // it is still there
			expectWaits(t, f, newest, 10*time.Minute)

			*clock = clock.Add(24 * time.Hour)
			f.Wait(Key{})
			if len(f.entries)+f.byAge.Len()+len(f.targets)+f.times != 0 {
				t.Errorf("it still remembers %d entries, %d addresses and %d times", len(f.entries), len(f.targets), f.times)
			}
		})
	}
}
