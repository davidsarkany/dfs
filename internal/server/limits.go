package server

import (
	"container/list"
	"crypto/sha256"
	"net/netip"
	"sync"
	"time"
)

// What a failures may remember. The first two keep it at a few MB, even if somebody
// uses very many addresses.
const (
	maxFailureKeys  = 10_000
	maxFailureTimes = 200_000
	// If more targets than this fail from one address, the others count as one, until
	// that shared entry expires. So nobody can make the server forget one target by
	// failing at many others.
	maxTargetsPerAddress = 100
)

// failures makes an address wait for a target after too many failures there: limit
// of them within period make it wait for period.
//
// It is only in memory. If it has to remember too much, it forgets the oldest.
type failures struct {
	limit  int
	period time.Duration
	now    func() time.Duration // since the start, which takes less memory than a time.Time; read once per operation

	mu      sync.Mutex
	entries map[failureKey]*list.Element // of byAge
	byAge   *list.List                   // of *failureEntry, the oldest last failure first
	targets map[netip.Prefix]int         // how many entries an address has
	times   int                          // how many times all entries have
}

// failureKey says who has failed at what.
type failureKey struct {
	address netip.Prefix
	target  [sha256.Size]byte // zero if there is only one, or for those beyond maxTargetsPerAddress
}

type failureEntry struct {
	key   failureKey
	times []time.Duration // of the failures that count
	last  time.Duration   // the last failure
	waits bool            // until period after last
}

func newFailures(limit int, period time.Duration, now func() time.Time) *failures {
	start := now()
	return &failures{limit: limit, period: period, now: func() time.Duration { return now().Sub(start) },
		entries: map[failureKey]*list.Element{}, byAge: list.New(), targets: map[netip.Prefix]int{}}
}

// newFailureKey counts IPv6 addresses by network. An empty target stands for the
// only one.
func newFailureKey(address netip.Addr, target string) failureKey {
	key := failureKey{address: addressGroup(address)}
	if target != "" {
		key.target = sha256.Sum256([]byte(target)) // whoever fails chooses its length
	}
	return key
}

// wait returns how long key still has to wait, or 0.
func (f *failures) wait(key failureKey) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.forgetOld(now)
	_, entry := f.find(key)
	return f.waitOf(entry, now)
}

// failed counts a failure of key, unless it has to wait already: then it returns for
// how long, and the failure must not be revealed. So attempts that have started at the
// same time cannot get around the limit.
func (f *failures) failed(key failureKey) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.forgetOld(now)
	key, entry := f.find(key)
	if wait := f.waitOf(entry, now); wait > 0 {
		return wait
	}
	if entry == nil {
		entry = &failureEntry{key: key}
		f.entries[key] = f.byAge.PushBack(entry)
		f.targets[key.address]++
	}
	recent := 0
	for recent < len(entry.times) && now-entry.times[recent] >= f.period {
		recent++
	}
	f.times -= recent
	entry.times = append(entry.times[recent:], now)
	f.times++
	entry.last = now
	f.byAge.MoveToBack(f.entries[key])
	if len(entry.times) >= f.limit {
		entry.waits = true
		f.times -= len(entry.times)
		entry.times = nil
	}
	for len(f.entries) > maxFailureKeys || f.times > maxFailureTimes {
		f.forget(f.byAge.Front())
	}
	return 0
}

// succeeded forgets the failures of key, unless it has to wait: a success that was
// allowed before does not end a wait that has begun meanwhile. It does not forget
// failures that key shares with others either.
func (f *failures) succeeded(key failureKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.forgetOld(now)
	key, entry := f.find(key)
	if entry != nil && f.waitOf(entry, now) == 0 && key.target != (failureKey{}).target {
		f.forget(f.entries[key])
	}
}

// find returns the entry of key, or nil, and the key under which it is.
func (f *failures) find(key failureKey) (failureKey, *failureEntry) {
	if element := f.entries[key]; element != nil {
		return key, element.Value.(*failureEntry)
	}
	shared := failureKey{address: key.address}
	if element := f.entries[shared]; element != nil {
		return shared, element.Value.(*failureEntry)
	}
	if f.targets[key.address] >= maxTargetsPerAddress {
		return shared, nil
	}
	return key, nil
}

func (f *failures) waitOf(entry *failureEntry, now time.Duration) time.Duration {
	if entry == nil || !entry.waits {
		return 0
	}
	return f.period - (now - entry.last)
}

// forgetOld forgets the entries that no longer matter. Those are always the oldest.
func (f *failures) forgetOld(now time.Duration) {
	for front := f.byAge.Front(); front != nil; front = f.byAge.Front() {
		if now-front.Value.(*failureEntry).last < f.period {
			return
		}
		f.forget(front)
	}
}

func (f *failures) forget(element *list.Element) {
	entry := f.byAge.Remove(element).(*failureEntry)
	delete(f.entries, entry.key)
	f.times -= len(entry.times)
	if f.targets[entry.key.address]--; f.targets[entry.key.address] == 0 {
		delete(f.targets, entry.key.address)
	}
}
