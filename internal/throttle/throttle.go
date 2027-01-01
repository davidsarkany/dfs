// Package throttle makes those wait who fail too often, for example with wrong passwords.
package throttle

import (
	"container/list"
	"crypto/sha256"
	"net/netip"
	"sync"
	"time"
)

// What a Failures may remember. The first two keep it at a few MB, even if somebody
// uses very many addresses.
const (
	maxFailureKeys  = 10_000
	maxFailureTimes = 200_000
	// If more targets than this fail from one address, the others count as one, until
	// that shared entry expires. So nobody can make the server forget one target by
	// failing at many others.
	maxTargetsPerAddress = 100
)

// Failures makes an address wait for a target after too many failures there: limit
// of them within period make it wait for period.
//
// It is only in memory. If it has to remember too much, it forgets the oldest. It is safe for
// concurrent use.
type Failures struct {
	limit  int
	period time.Duration
	now    func() time.Duration // since the start, which takes less memory than a time.Time; read once per operation

	mu      sync.Mutex
	entries map[Key]*list.Element // of byAge
	byAge   *list.List            // of *failureEntry, the oldest last failure first
	targets map[netip.Prefix]int  // how many entries an address has
	times   int                   // how many times all entries have
}

// Key says who has failed at what.
type Key struct {
	address netip.Prefix
	target  [sha256.Size]byte // zero if there is only one, or for those beyond maxTargetsPerAddress
}

type failureEntry struct {
	key   Key
	times []time.Duration // of the failures that count
	last  time.Duration   // the last failure
	waits bool            // until period after last
}

// New returns a Failures that remembers nothing yet.
func New(limit int, period time.Duration, now func() time.Time) *Failures {
	start := now()
	return &Failures{limit: limit, period: period, now: func() time.Duration { return now().Sub(start) },
		entries: map[Key]*list.Element{}, byAge: list.New(), targets: map[netip.Prefix]int{}}
}

// NewKey returns the Key of an address at a target. The address is a prefix, because somebody
// can have many: all of them count as one. An empty target stands for the only one.
func NewKey(address netip.Prefix, target string) Key {
	key := Key{address: address.Masked()}
	if target != "" {
		key.target = sha256.Sum256([]byte(target)) // whoever fails chooses its length
	}
	return key
}

// Wait returns how long key still has to wait, or 0.
func (f *Failures) Wait(key Key) time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.forgetOld(now)
	_, entry := f.find(key)
	return f.waitOf(entry, now)
}

// Failed counts a failure of key, unless it has to wait already: then it returns for
// how long, and the failure must not be revealed. So attempts that have started at the
// same time cannot get around the limit.
func (f *Failures) Failed(key Key) time.Duration {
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

// Succeeded forgets the failures of key, unless it has to wait: a success that was
// allowed before does not end a wait that has begun meanwhile. It does not forget
// failures that key shares with others either.
func (f *Failures) Succeeded(key Key) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.forgetOld(now)
	key, entry := f.find(key)
	if entry != nil && f.waitOf(entry, now) == 0 && key.target != (Key{}).target {
		f.forget(f.entries[key])
	}
}

// find returns the entry of key, or nil, and the key under which it is.
func (f *Failures) find(key Key) (Key, *failureEntry) {
	if element := f.entries[key]; element != nil {
		return key, element.Value.(*failureEntry)
	}
	shared := Key{address: key.address}
	if element := f.entries[shared]; element != nil {
		return shared, element.Value.(*failureEntry)
	}
	if f.targets[key.address] >= maxTargetsPerAddress {
		return shared, nil
	}
	return key, nil
}

func (f *Failures) waitOf(entry *failureEntry, now time.Duration) time.Duration {
	if entry == nil || !entry.waits {
		return 0
	}
	return f.period - (now - entry.last)
}

// forgetOld forgets the entries that no longer matter. Those are always the oldest.
func (f *Failures) forgetOld(now time.Duration) {
	for front := f.byAge.Front(); front != nil; front = f.byAge.Front() {
		if now-front.Value.(*failureEntry).last < f.period {
			return
		}
		f.forget(front)
	}
}

func (f *Failures) forget(element *list.Element) {
	entry := f.byAge.Remove(element).(*failureEntry)
	delete(f.entries, entry.key)
	f.times -= len(entry.times)
	if f.targets[entry.key.address]--; f.targets[entry.key.address] == 0 {
		delete(f.targets, entry.key.address)
	}
}
