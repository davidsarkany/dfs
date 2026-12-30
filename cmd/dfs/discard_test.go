package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestListOfUnfinishedUploads(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d, eve := signedInDevice(t, s.URL), s.secondUser(t)
	if list := d.unfinished(); list != "" {
		t.Errorf("without any Upload: %s", list)
	}

	d.upload("whole", "hello")
	id := d.startUpload("a <b> & c.bin", 3*chunkSize).ID
	s.wait(5 * time.Hour)
	d.putChunk(id, 0, testContent(chunkSize + chunkSize/2)[:chunkSize])
	chunkAt := time.Now().Add(5 * time.Hour)
	s.wait(7 * time.Hour) // looking at the list changes nothing

	list := d.uploads()
	if len(list) != 1 {
		t.Fatalf("the list is %+v", list)
	}
	if u := list[0]; u.ID != id || u.Name != "a <b> & c.bin" || u.Size != 3*chunkSize || u.Received != chunkSize || u.Claim != "" || u.HasPassword {
		t.Errorf("the list has %+v", u)
	}
	if off := must(time.Parse(time.RFC3339, list[0].RemoveAt)).Sub(chunkAt.Add(24 * time.Hour)); off.Abs() > time.Minute {
		t.Errorf("the time of removal is off by %s", off)
	}
	for lang, wants := range map[string][]string{
		"en": {"%s of %s has arrived.", "Discard", "Not complete. To continue it here, choose the same file again."},
		"hu": {"%s / %s érkezett meg.", "Elvetés", "Még nem teljes. Ha itt folytatná, válassza ki újra ugyanazt a fájlt."},
	} {
		for _, want := range wants {
			expectPage(t, d.get("/-/", "Accept-Language", lang), http.StatusOK, want)
		}
	}
	if list := eve.unfinished(); list != "" {
		t.Errorf("another User sees %s", list)
	}
}

// discard asks the server to discard an Upload, like the button does.
func (d *device) discard(id string, headers ...string) uploadState {
	d.t.Helper()
	return readState(d.t, d.api(http.MethodDelete, "uploads/"+id, nil, headers...))
}

// discardRequest is for tests that send it in another goroutine.
func (d *device) discardRequest(id string) *http.Request {
	d.t.Helper()
	return d.apiRequest(http.MethodDelete, "uploads/"+id, nil)
}

// expectDiscarded expects that nothing is left of an Upload.
func (d *device) expectDiscarded(dataDir, id string, answer uploadState) {
	d.t.Helper()
	if answer.status != http.StatusOK || !answer.Discarded || answer.File != nil {
		d.t.Errorf("the discard was answered with %+v", answer)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "content", id)); !os.IsNotExist(err) {
		d.t.Errorf("the content is still there: %v", err)
	}
	if state := d.askUpload(id); state.status != http.StatusNotFound || !strings.Contains(state.Error, "discarded") {
		d.t.Errorf("the discarded Upload: %+v", state)
	}
	if list := d.unfinished(); strings.Contains(list, id) {
		d.t.Errorf("it is still in the list: %s", list)
	}
}

func TestDiscardUpload(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	kept := d.startHalf(s.dataDir, "kept")
	id := d.startHalf(s.dataDir, "x")
	d.expectDiscarded(s.dataDir, id, d.discard(id))
	never := d.startUpload("no chunk at all", 10).ID
	d.expectDiscarded(s.dataDir, never, d.discard(never))

	if state := d.discard(id); state.status != http.StatusNotFound || state.Discarded {
		t.Errorf("discarded twice: %+v", state)
	}
	if state := d.putChunk(id, 5, "world"); state.status != http.StatusNotFound || state.File != nil {
		t.Errorf("a chunk afterwards: %+v", state)
	}
	d.expectHalf(s.dataDir, kept)

	// The same file can be uploaded again, from the beginning.
	again := d.startUpload("x", 10)
	if again.status != http.StatusOK || again.ID == id || again.Received != 0 {
		t.Fatalf("starting again: %+v", again)
	}
	d.expectContent(d.continueUpload(again.ID, 0, "helloworld"), "helloworld")
}

func TestFinishedUploadIsNotDiscarded(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	finished := d.upload("x", "hello")
	for lang, want := range map[string]string{"en": "is now a File", "hu": "már fájl lett"} {
		state := d.discard(finished.ID, "Accept-Language", lang)
		if state.status != http.StatusConflict || state.Discarded || state.File == nil || *state.File != *finished.File ||
			!strings.Contains(state.Error, want) {
			t.Errorf("%s: %+v", lang, state)
		}
	}
	d.expectContent(finished, "hello")
}

func TestDiscardUploadOfAnotherUser(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d, eve := signedInDevice(t, s.URL), s.secondUser(t)
	id := d.startHalf(s.dataDir, "x")
	finished := d.upload("whole", "hello")

	// She learns nothing: it is as if there had never been such an Upload.
	never := eve.discard("NEVER")
	if never.status != http.StatusNotFound {
		t.Errorf("an Upload that never was: %+v", never)
	}
	for _, id := range []string{id, finished.ID} {
		if state := eve.discard(id); state != never {
			t.Errorf("another User's Upload: %+v, want %+v", state, never)
		}
	}
	// Nor can she cut a chunk that is arriving.
	big := testContent(2000)
	arriving := d.startUpload("big", 2000).ID
	finish := d.putSlowly(s.dataDir, arriving, 0, big)
	eve.discard(arriving)
	if state := finish(); state.File == nil {
		t.Errorf("the chunk was disturbed: %+v", state)
	}

	// The page was made for David, but Eve has signed in.
	other := &device{t: t, base: d.base, claims: d.claims, user: d.user, http: eve.http}
	if state := other.discard(id); state.status != http.StatusPreconditionFailed || !strings.Contains(state.Error, "reload") {
		t.Errorf("the page of another User: %+v", state)
	}
	nobody := newDevice(t, s.URL)
	nobody.user = d.user
	if state := nobody.discard(id); state.status != http.StatusUnauthorized {
		t.Errorf("signed out: %+v", state)
	}
	expectPage(t, d.api(http.MethodDelete, "uploads/"+id, nil, "Origin", "https://evil.example"),
		http.StatusForbidden, "another site")
	d.expectHalf(s.dataDir, id)
}

// The rest of the chunk never comes, so the discard must not wait for it.
func TestDiscardWhileChunkArrives(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(2 * chunkSize)
	for name, offset := range map[string]int64{"first chunk": 0, "last chunk": chunkSize} {
		id := d.startUpload(name, 2*chunkSize).ID
		if offset > 0 {
			d.putChunk(id, 0, content[:offset])
		}
		conn := d.sendHalfChunkAt(id, offset, chunkSize)
		waitFor(t, "the chunk to arrive", func() bool {
			info, err := os.Stat(filepath.Join(s.dataDir, "content", id))
			return err == nil && info.Size() > offset
		})
		begin := time.Now()
		d.expectDiscarded(s.dataDir, id, d.anotherWindow().discard(id))
		if took := time.Since(begin); took > 5*time.Second {
			t.Errorf("%s: it took %s", name, took)
		}
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if answer, err := io.ReadAll(conn); errors.Is(err, os.ErrDeadlineExceeded) || strings.Contains(string(answer), "200 OK") {
			t.Errorf("%s: the sender got %q, %v", name, answer, err)
		}
	}
}

// While a discard waits for the end of a chunk, the sender tries again. That
// must neither replace the discard nor bring the content back.
//
// Two discards are waiting, and the later chunk can get its turn between them. Then
// both of its answers are right: 404 if it has found out in time that the Upload is
// gone, or 409 if the second discard has cut it before that.
func TestDiscardPrevailsOverLaterChunk(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	whole := testContent(1000)
	id := d.startUpload("x", int64(len(whole))).ID

	// Opening a pipe for writing blocks until somebody reads from it.
	content := filepath.Join(s.dataDir, "content", id)
	if err := syscall.Mkfifo(content, 0o600); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(t.TempDir(), "pipe")
	release := sync.OnceFunc(func() {
		if err := os.Rename(content, pipe); err != nil {
			t.Error(err)
			return
		}
		must(os.OpenFile(pipe, os.O_RDONLY|syscall.O_NONBLOCK, 0)).Close()
	})
	defer release()

	// Nothing shows from outside when a request has begun to wait, so give each
	// some time. If that is too short, the order is another one; the same with a
	// certain order is TestDiscardPrevailsOverLaterRequest.
	const soon = 200 * time.Millisecond
	d.sendHalfChunk(id, len(whole))
	time.Sleep(soon)
	discards := make(chan uploadState, 2)
	for range cap(discards) {
		window := d.anotherWindow()
		go func() { discards <- window.discard(id) }()
	}
	time.Sleep(soon)
	chunk := make(chan uploadState, 1)
	go func() { chunk <- d.putChunk(id, 0, whole) }()
	time.Sleep(soon)
	release()

	first, second := <-discards, <-discards
	if !first.Discarded {
		first, second = second, first
	}
	if second.status != http.StatusNotFound {
		t.Errorf("the other discard: %+v", second)
	}
	state := <-chunk
	isCut := state.status == http.StatusConflict && strings.Contains(state.Error, "newer request")
	if state.status != http.StatusNotFound && !isCut || state.File != nil {
		t.Errorf("the later chunk: %+v", state)
	}
	d.expectDiscarded(s.dataDir, id, first)
}

// Whichever of the two is first, there is either a File or nothing.
func TestDiscardRacesWithLastChunk(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(chunkSize)
	files := 0
	for i := range 15 {
		id := d.startUpload("x", chunkSize).ID
		last := make(chan string, 1)
		go func() {
			// The connection can break, which is an answer too.
			resp, err := d.http.Do(must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(id, 0, content), strings.NewReader(content))))
			if err != nil {
				last <- err.Error()
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			last <- string(body)
		}()
		time.Sleep(time.Duration(2*i) * time.Millisecond)
		state := d.anotherWindow().discard(id)
		answer := <-last
		if state.File != nil {
			files++
			if state.status != http.StatusConflict || !strings.Contains(answer, state.File.ID) {
				t.Errorf("the discard: %+v, the chunk: %s", state, answer)
			}
			d.expectContent(state, content)
			continue
		}
		d.expectDiscarded(s.dataDir, id, state)
		if strings.Contains(answer, `"link"`) {
			t.Errorf("discarded, but the chunk got %s", answer)
		}
	}
	t.Logf("%d of 15 became Files", files)
	if entries := must(os.ReadDir(filepath.Join(s.dataDir, "content"))); len(entries) != files {
		t.Errorf("%d Files, but on disk: %v", files, entries)
	}
}

// tryToStart starts an Upload like a window that repeats this until it gets an
// answer. Each time, attempt is the same.
func (d *device) tryToStart(attempt, previous, name string, size int64) uploadState {
	d.t.Helper()
	return d.sendStart(attempt, previous, name, size, unchanged)
}

// The answer to the start of an Upload gets lost, and before the window tries
// again, the Upload is discarded in another one.
func TestRepeatedStartDoesNotBringUploadBack(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d, eve := signedInDevice(t, s.URL), s.secondUser(t)
	other := d.anotherWindow()
	first := d.tryToStart("A", "", "x", 10)
	if again := d.tryToStart("A", "", "x", 10); again.status != http.StatusOK || again.ID != first.ID {
		t.Fatalf("a repeated start: %+v", again)
	}
	// Even if the other window has continued it before.
	if state := other.startUpload("x", 10); state.ID != first.ID {
		t.Fatalf("the other window has another Upload: %+v", state)
	}
	d.expectDiscarded(s.dataDir, first.ID, other.discard(first.ID))
	for _, previous := range []string{"", first.ID} {
		if state := d.tryToStart("A", previous, "x", 10); state.status != http.StatusNotFound || !strings.Contains(state.Error, "discarded") {
			t.Errorf("it is back: %+v", state)
		}
	}
	if state := eve.tryToStart("A", "", "x", 10); state.status != http.StatusOK {
		t.Errorf("another User with the same attempt: %+v", state)
	}

	// The User wants it again.
	second := d.tryToStart("B", first.ID, "x", 10)
	if second.status != http.StatusOK || second.ID == first.ID || second.Received != 0 {
		t.Fatalf("a new attempt: %+v", second)
	}
	// The late repetition of an old attempt does not touch the new Upload.
	if state := d.tryToStart("A", "", "x", 10); state.status != http.StatusNotFound {
		t.Errorf("the old attempt: %+v", state)
	}
	finished := d.continueUpload(second.ID, 0, "helloworld")
	if state := d.tryToStart("B", "", "x", 10); state.File == nil || *state.File != *finished.File {
		t.Errorf("the attempt does not learn of the File: %+v", state)
	}
	if state := d.tryToStart(strings.Repeat("x", 65), "", "y", 10); state.status != http.StatusBadRequest {
		t.Errorf("an endless attempt: %+v", state)
	}
}

// A window wants to continue what has become a File meanwhile. The answer that
// says so gets lost, and before the window tries again, the File is deleted.
func TestRepeatedStartDoesNotBringDeletedFileBack(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	first := d.tryToStart("A", "", "x", 5)
	finished := d.anotherWindow().upload("x", "hello")
	if lost := d.tryToStart("B", first.ID, "x", 5); lost.File == nil || *lost.File != *finished.File {
		t.Fatalf("the window does not learn of the File: %+v", lost)
	}
	expectDone(t, d.deleteFile(finished.File.ID))
	if state := d.tryToStart("B", first.ID, "x", 5); state.status != http.StatusNotFound {
		t.Errorf("it is back: %+v", state)
	}
	if list := d.unfinished(); list != "" {
		t.Errorf("a new Upload has started: %s", list)
	}
	if state := d.tryToStart("C", first.ID, "x", 5); state.status != http.StatusOK || state.ID == first.ID {
		t.Errorf("a new attempt: %+v", state)
	}
}

// Attempts are deliberately remembered for 30 days only.
func TestOldAttemptsAreForgotten(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	d.discard(d.tryToStart("A", "", "x", 10).ID)
	for _, step := range []struct{ days, status int }{{29, http.StatusNotFound}, {2, http.StatusOK}} {
		s.wait(time.Duration(step.days) * 24 * time.Hour)
		s.RemoveAbandonedUploads()
		if state := d.tryToStart("A", "", "x", 10); state.status != step.status {
			t.Errorf("%d days later: %+v", step.days, state)
		}
	}
}

func TestAnswersSayWhenUploadIsRemoved(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	expect := func(what string, state uploadState, after time.Duration) {
		t.Helper()
		at, err := time.Parse(time.RFC3339, state.RemoveAt)
		if off := time.Until(at) - after; err != nil || off.Abs() > time.Minute {
			t.Errorf("%s: %+v, off by %s, %v", what, state, off, err)
		}
	}
	started := d.startUpload("x", 10)
	expect("start", started, 24*time.Hour)
	s.wait(5 * time.Hour)
	expect("no chunk yet", d.askUpload(started.ID), 24*time.Hour)
	expect("chunk", d.putChunk(started.ID, 0, "hello"), 29*time.Hour)
	s.wait(5 * time.Hour)
	expect("continued", d.startUpload("x", 10), 29*time.Hour)
	expect("ask", d.askUpload(started.ID), 29*time.Hour)
	if state := d.putChunk(started.ID, 5, "world"); state.File == nil || state.RemoveAt != "" {
		t.Errorf("a File is not removed: %+v", state)
	}
}

func TestDiscardFreesSpace(t *testing.T) {
	const mb = 1 << 20
	dir := smallDisk(t)
	s := startServiceIn(t, dir, "", freeSpace(t, dir)-10*mb)
	d := signedInDevice(t, s.URL)
	id := d.startUpload("x", 7*mb).ID
	content := testContent(4 * mb)
	for offset := int64(0); offset < 4*mb; offset += chunkSize {
		d.putChunk(id, offset, content[offset:offset+chunkSize])
	}
	if state := d.startUpload("y", 7*mb); state.status != http.StatusInsufficientStorage {
		t.Fatalf("it should not fit yet: %+v", state)
	}
	before := freeSpace(t, dir)
	d.expectDiscarded(dir, id, d.discard(id))
	if freed := freeSpace(t, dir) - before; freed < 7*mb/2 {
		t.Errorf("only %d bytes are free again", freed)
	}
	if state := d.startUpload("y", 7*mb); state.status != http.StatusOK {
		t.Errorf("the space is still reserved: %+v", state)
	}
}

func TestDiscardOnFullDisk(t *testing.T) {
	dir := smallDisk(t)
	d := signedInDevice(t, startServiceIn(t, dir, "", 0).URL)
	id := d.startHalf(dir, "x")
	free := fill(t, dir, 0)
	for lang, want := range map[string]string{"en": "could not be discarded", "hu": "nem sikerült elvetni"} {
		if state := d.discard(id, "Accept-Language", lang); state.status != http.StatusInsufficientStorage || !strings.Contains(state.Error, want) {
			t.Errorf("%s: %+v", lang, state)
		}
	}
	free()
	d.expectHalf(dir, id)
	d.expectDiscarded(dir, id, d.discard(id))
}

// endlessly makes the server look into a table until the request is cancelled. The
// returned hold tells when it has begun to. The function restore is for later requests:
// it does not end what has begun.
func (s *service) endlessly(t *testing.T, table string) (begun *hold, restore func()) {
	t.Helper()
	begun = newHold(t, "endless "+table)
	begun.release()
	s.damage(t, "ALTER TABLE "+table+" RENAME TO all_"+table)
	// It has an end only so that a failing test has one too.
	s.damage(t, `CREATE VIEW `+table+` AS SELECT a.* FROM (
		WITH RECURSIVE c(n) AS (SELECT test_hold('endless `+table+`') UNION ALL SELECT n + 1 FROM c WHERE n < 100000000) SELECT max(n) AS n FROM c
	) AS endless CROSS JOIN all_`+table+` AS a WHERE endless.n > 0`)
	return begun, func() {
		t.Helper()
		s.damage(t, "DROP VIEW "+table)
		s.damage(t, "ALTER TABLE all_"+table+" RENAME TO "+table)
	}
}

// A discard cuts a chunk that has just got its turn and is still looking for its
// Upload, or for the File that this has become. That is no failure of the server.
func TestDiscardCutsLookupOfChunk(t *testing.T) {
	for name, c := range map[string]struct {
		table       string
		chunk       string // if it is empty, a cut can cancel even the first lookup
		isDiscarded bool   // by somebody else, before the chunk gets its turn
	}{
		"Upload": {"uploads", "", false},
		"File":   {"files", "hello", true},
	} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
			d := signedInDevice(t, s.URL)
			id := d.startHalf(s.dataDir, "x")

			// The server looks for the Upload before the chunk gets its turn, and again
			// after that. Meanwhile, prepare the database for the second time.
			before := newHold(t, "before the turn")
			s.damage(t, "ALTER TABLE uploads RENAME TO all_uploads")
			s.damage(t, "CREATE VIEW uploads AS SELECT * FROM all_uploads WHERE test_hold('before the turn')")
			chunk := d.sendInBackground(must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(id, 5, c.chunk), strings.NewReader(c.chunk))))
			before.waitUntilReached(t)
			s.damage(t, "DROP VIEW uploads")
			s.damage(t, "ALTER TABLE all_uploads RENAME TO uploads")
			if c.isDiscarded {
				d.expectDiscarded(s.dataDir, id, d.discard(id))
			}
			begun, restore := s.endlessly(t, c.table)
			before.release()
			begun.waitUntilReached(t)
			restore()

			discard := d.discard(id)
			p := <-chunk
			if p.Response == nil {
				t.FailNow()
			}
			if state := readState(t, p); state.status != http.StatusConflict || !strings.Contains(state.Error, "newer request") || state.File != nil {
				t.Errorf("the chunk: %+v", state)
			}
			if c.isDiscarded {
				if discard.status != http.StatusNotFound {
					t.Errorf("the second discard: %+v", discard)
				}
			} else {
				d.expectDiscarded(s.dataDir, id, discard)
			}
			if got := log.String(); strings.Contains(got, "request failed") || strings.Contains(got, "level=ERROR") {
				t.Errorf("the log is:\n%s", got)
			}
		})
	}
}

// If the database fails, that remains a failure although the chunk is cut meanwhile.
func TestFailureOfCutChunkIsReported(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
	d := signedInDevice(t, s.URL)
	id := d.startHalf(s.dataDir, "x")
	h := newHold(t, "failure")
	s.damage(t, "CREATE TRIGGER fail BEFORE INSERT ON files BEGIN SELECT test_hold('failure'); SELECT raise(ABORT, 'broken database'); END")

	// This address leads to the same server, but shows when a request is cut.
	requests := make(chan context.Context, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Context()
		s.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	chunk := d.sendInBackground(must(http.NewRequest(http.MethodPut, front.URL+d.chunkPath(id, 5, "world"), strings.NewReader("world"))))
	h.waitUntilReached(t)
	discard := d.sendInBackground(d.apiRequest(http.MethodDelete, "uploads/"+id, nil))
	select {
	case <-(<-requests).Done():
	case <-time.After(holdTimeout):
		t.Fatal("the discard has not cut the chunk")
	}
	h.release()

	answers := []page{<-chunk, <-discard}
	if answers[0].Response == nil || answers[1].Response == nil {
		t.FailNow()
	}
	if state := readState(t, answers[0]); state.status != http.StatusInternalServerError || state.File != nil {
		t.Errorf("the chunk: %+v", state)
	}
	if got := log.String(); !strings.Contains(got, "request failed") || !strings.Contains(got, "broken database") {
		t.Errorf("the log is:\n%s", got)
	}
	d.expectDiscarded(s.dataDir, id, readState(t, answers[1]))
}
