package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func hashOf(content string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
}

// expectHash expects that the database has the SHA-256 of content for the File that an
// Upload has become. The interface does not show it.
func expectHash(t *testing.T, dataDir string, state uploadState, content string) {
	t.Helper()
	db := must(sql.Open("sqlite", filepath.Join(dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	var got []byte
	if err := db.QueryRow("SELECT sha256 FROM files WHERE upload_id = ?", state.ID).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := hashOf(content); hex.EncodeToString(got) != want {
		t.Fatalf("the SHA-256 is %x, want %s", got, want)
	}
}

// anotherWindow is the same browser, still signed in, but another page.
func (d *device) anotherWindow() *device {
	return &device{t: d.t, base: d.base, claims: map[string]string{}, user: d.user, http: d.http}
}

func TestHashIsStoredButNotShown(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	for _, content := range []string{"", "hello", testContent(chunkSize), testContent(2*chunkSize + 77)} {
		state := d.upload("x", content)
		expectHash(t, s.dataDir, state, content)
		for _, page := range []string{path(t, state.File.Link), "/-/", "/api/v1/files?user=" + d.userID(), "/api/v1/files/" + state.File.ID + "?user=" + d.userID()} {
			if p := d.get(page); p.StatusCode != http.StatusOK || strings.Contains(p.body, hashOf(content)) || strings.Contains(p.body, "SHA-256") {
				t.Errorf("%s: %s\n%s", page, p.Status, p.body)
			}
		}
	}
}

func TestCorruptChunkIsSentAgain(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(3 * chunkSize)
	id := d.startUpload("x", int64(len(content))).ID
	for offset := 0; offset < len(content); offset += chunkSize {
		chunk := content[offset : offset+chunkSize]
		damaged := chunk[:chunkSize/2] + "!" + chunk[chunkSize/2+1:]
		for name, body := range map[string]string{"changed": damaged, "shorter": chunk[1:], "empty": ""} {
			state := d.putBody(d.chunkPath(id, int64(offset), chunk), strings.NewReader(body))
			if state.status != http.StatusUnprocessableEntity || state.Received != int64(offset) || !strings.Contains(state.Error, "damaged") {
				t.Fatalf("%s chunk at %d: %+v", name, offset, state)
			}
		}
		for _, sum := range []string{"", "&sha256=", "&sha256=12", "&sha256=" + strings.Repeat("x", 64)} {
			target := fmt.Sprintf("/api/v1/uploads/%s?user=%s&offset=%d&claim=%s%s", id, d.userID(), offset, d.claims[id], sum)
			if state := d.putBody(target, strings.NewReader(chunk)); state.status != http.StatusBadRequest {
				t.Fatalf("with %q: %+v", sum, state)
			}
		}
		if state := d.askUpload(id); state.status != http.StatusOK || state.Received != int64(offset) {
			t.Fatalf("after corrupt chunks at %d: %+v", offset, state)
		}
		if state := d.putChunk(id, int64(offset), chunk); state.status != http.StatusOK {
			t.Fatalf("chunk at %d: %+v", offset, state)
		}
	}
	state := d.askUpload(id)
	if state.File == nil {
		t.Fatalf("not finished: %+v", state)
	}
	d.expectContent(state, content)
	expectHash(t, s.dataDir, state, content)
}

func TestSameFileContinuesUpload(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d, eve := signedInDevice(t, s.URL), s.secondUser(t)
	content := testContent(2*chunkSize + 5)
	size := int64(len(content))
	first := d.startUploadOf("x", size, 1000)
	d.putChunk(first.ID, 0, content[:chunkSize])

	reloaded := d.anotherWindow()
	for name, other := range map[string]uploadState{
		"another name":  reloaded.startUploadOf("X", size, 1000),
		"another size":  reloaded.startUploadOf("x", size+1, 1000),
		"modified":      reloaded.startUploadOf("x", size, 1001),
		"another User":  eve.startUploadOf("x", size, 1000),
		"before 1970":   reloaded.startUploadOf("x", size, -1000),
		"modified in 0": reloaded.startUploadOf("x", size, 0),
	} {
		if other.status != http.StatusOK || other.ID == first.ID || other.Received != 0 {
			t.Errorf("%s: %+v", name, other)
		}
	}
	again := reloaded.startUploadOf("x", size, 1000)
	if again.ID != first.ID || again.Received != chunkSize {
		t.Fatalf("the Upload does not go on: %+v", again)
	}
	state := reloaded.continueUpload(again.ID, again.Received, content)
	d.expectContent(state, content)

	// It is not an Upload any more, so this is the beginning of another File.
	if next := d.startUploadOf("x", size, 1000); next.status != http.StatusOK || next.ID == first.ID || next.Received != 0 {
		t.Errorf("after the end: %+v", next)
	}
	p := d.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": 1})
	expectPage(t, p, http.StatusBadRequest, "error")
}

// putSlowly starts to send a chunk and returns when its first bytes are on disk.
// The function finish sends the rest and returns the answer. The request ends in
// any case, even if the test fails before finish.
func (d *device) putSlowly(dataDir, id string, offset int64, chunk string) (finish func() uploadState) {
	d.t.Helper()
	body, rest := io.Pipe()
	d.t.Cleanup(func() { rest.CloseWithError(errors.New("the test is over")) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	d.t.Cleanup(cancel)
	req := must(http.NewRequestWithContext(ctx, http.MethodPut, d.base+d.chunkPath(id, offset, chunk), body))
	type result struct {
		resp *http.Response
		err  error
	}
	answer := make(chan result, 1)
	go func() {
		resp, err := d.http.Do(req)
		answer <- result{resp, err}
	}()
	io.WriteString(rest, chunk[:1000])
	waitFor(d.t, "the chunk to arrive", func() bool {
		info, err := os.Stat(filepath.Join(dataDir, "content", id))
		return err == nil && info.Size() > offset
	})
	return func() uploadState {
		d.t.Helper()
		io.WriteString(rest, chunk[1000:])
		rest.Close()
		r := <-answer
		if r.err != nil {
			d.t.Fatalf("the chunk was cut: %v", r.err)
		}
		defer r.resp.Body.Close()
		return readState(d.t, page{r.resp, string(must(io.ReadAll(r.resp.Body)))})
	}
}

// Two windows with the same file must neither disturb each other forever nor mix
// their chunks. The one that came last goes on.
func TestOnlyOneWindowContinuesUpload(t *testing.T) {
	t.Parallel()
	s := startService(t)
	old := signedInDevice(t, s.URL)
	current := old.anotherWindow()
	content := testContent(chunkSize + chunkSize/2)
	id := old.startUpload("x", int64(len(content))).ID
	old.putChunk(id, 0, content[:chunkSize])
	if state := current.startUpload("x", int64(len(content))); state.ID != id {
		t.Fatalf("another Upload: %+v", state)
	}

	// While the current window is sending, the old one tries to.
	finish := current.putSlowly(s.dataDir, id, chunkSize, content[chunkSize:])
	if state := old.putChunk(id, chunkSize, content[chunkSize:]); state.status != http.StatusLocked || !strings.Contains(state.Error, "another window") {
		t.Errorf("the old window: %+v", state)
	}
	state := finish()
	if state.File == nil {
		t.Fatalf("the current window: %+v", state)
	}
	current.expectContent(state, content)

	// Now the old one learns what has become of the Upload.
	for _, late := range []uploadState{old.askUpload(id), old.putChunk(id, chunkSize, "x")} {
		if late.File == nil || *late.File != *state.File {
			t.Errorf("the old window afterwards: %+v", late)
		}
	}
}

// The claim is checked when a chunk begins to arrive. It must still be the same
// when the chunk is recorded.
func TestClaimChangesWhileChunkArrives(t *testing.T) {
	t.Parallel()
	s := startService(t)
	old := signedInDevice(t, s.URL)
	content := testContent(2 * chunkSize)
	for name, offset := range map[string]int64{"first chunk": 0, "last chunk": chunkSize} {
		id := old.startUpload(name, 2*chunkSize).ID
		if offset > 0 {
			old.putChunk(id, 0, content[:offset])
		}
		finish := old.putSlowly(s.dataDir, id, offset, content[offset:offset+chunkSize])
		current := old.anotherWindow()
		if state := current.startUpload(name, 2*chunkSize); state.ID != id || state.Received != offset {
			t.Fatalf("%s: the other window got %+v", name, state)
		}
		late := finish()
		if late.status != http.StatusLocked || late.File != nil || !strings.Contains(late.Error, "another window") {
			t.Errorf("%s of the old window: %+v", name, late)
		}
		if state := current.askUpload(id); state.File != nil || state.Received != offset {
			t.Errorf("%s was recorded: %+v", name, state)
			continue
		}
		current.expectContent(current.continueUpload(id, offset, content), content)
	}
}

// A window may want to continue what another one has just finished.
func TestFinishedUploadIsNotStartedAgain(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d, eve := signedInDevice(t, s.URL), s.secondUser(t)
	first := d.startUpload("x", 5)
	other := d.anotherWindow()
	finished := other.upload("x", "hello")
	if finished.ID != first.ID {
		t.Fatalf("another Upload: %+v", finished)
	}
	again := d.startUploadAgain(first.ID, "x", 5, 1_700_000_000_123)
	if again.File == nil || *again.File != *finished.File {
		t.Errorf("the window does not learn of the File: %+v", again)
	}
	if n := len(d.files().Files); n != 1 {
		t.Errorf("there are %d Files", n)
	}
	// Whoever knows only the ID learns nothing.
	if state := eve.startUploadAgain(first.ID, "x", 5, 1_700_000_000_123); state.File != nil || state.ID == first.ID {
		t.Errorf("another User: %+v", state)
	}
	// Without the ID, it is meant to be another File.
	if state := d.upload("x", "hello"); state.File.ID == finished.File.ID {
		t.Error("the same File")
	}
}

// Somebody else signs in while a page still has files to send.
func TestPageOfAnotherUserCannotUpload(t *testing.T) {
	t.Parallel()
	s := startService(t)
	s.secondUser(t)
	d := signedInDevice(t, s.URL)
	d.upload("first", "hello")
	id := d.startUpload("half", 10).ID
	d.putChunk(id, 0, "hello")
	david := d.userID()
	expectDone(t, d.signOut())
	expectDone(t, d.signIn("eve", adminPassword)) // in another window
	d.user = david

	for name, state := range map[string]uploadState{
		"start": d.startUpload("second", 5),
		"ask":   d.askUpload(id),
		"chunk": d.putChunk(id, 5, "hello"),
	} {
		if state.status != http.StatusPreconditionFailed || !strings.Contains(state.Error, "reload") {
			t.Errorf("%s: %+v", name, state)
		}
	}
	p := d.api(http.MethodPost, "uploads", startBody("x"), "Accept-Language", "hu")
	expectPage(t, p, http.StatusPreconditionFailed, "töltse újra")
	expectPage(t, d.api(http.MethodPost, "uploads?user=", startBody("x")), http.StatusPreconditionFailed, "reload")
	d.user = ""
	if state := d.startUpload("second", 5); state.status != http.StatusOK || state.Received != 0 {
		t.Errorf("after reloading: %+v", state)
	}
}

func TestAbandonedUploadIsRemoved(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	kept := d.upload("kept", "kept")
	content := strings.Repeat("!", 1000)
	expectUpload := func(id string, status int) {
		t.Helper()
		s.RemoveAbandonedUploads()
		_, err := os.Stat(filepath.Join(s.dataDir, "content", id))
		if state := d.askUpload(id); state.status != status || (err == nil) != (status == http.StatusOK) {
			t.Fatalf("got %+v, and on disk: %v", state, err)
		}
	}
	id := d.startUpload("x", 3000).ID
	s.wait(23 * time.Hour)
	d.putChunk(id, 0, content)
	s.wait(23 * time.Hour)
	expectUpload(id, http.StatusOK)

	// The next chunk takes so long that its Upload would be too old.
	conn := d.sendHalfChunkAt(id, 1000, len(content))
	waitFor(t, "the chunk to arrive", func() bool {
		info, err := os.Stat(filepath.Join(s.dataDir, "content", id))
		return err == nil && info.Size() > 1000
	})
	s.wait(23 * time.Hour)
	expectUpload(id, http.StatusOK)
	io.WriteString(conn, content[len(content)/2:])
	waitFor(t, "the rest of the chunk", func() bool { return d.askUpload(id).Received == 2000 })
	s.wait(23 * time.Hour)
	expectUpload(id, http.StatusOK)

	never := d.startUpload("no chunk at all", 10).ID
	s.wait(2 * time.Hour)
	expectUpload(id, http.StatusNotFound)
	if state := d.putChunk(id, 2000, content); state.status != http.StatusNotFound || !strings.Contains(state.Error, "start again") {
		t.Errorf("a chunk after the removal: %+v", state)
	}
	if again := d.startUpload("x", 3000); again.ID == id || again.Received != 0 {
		t.Errorf("the removed Upload goes on: %+v", again)
	}
	s.wait(23 * time.Hour)
	expectUpload(never, http.StatusNotFound)
	d.expectContent(kept, "kept")
}

// startHalf starts an Upload of 10 bytes and sends the first 5.
func (d *device) startHalf(dataDir, name string) (id string) {
	d.t.Helper()
	id = d.startUpload(name, 10).ID
	if state := d.putChunk(id, 0, "hello"); state.status != http.StatusOK || state.Received != 5 {
		d.t.Fatalf("the first chunk: %+v", state)
	}
	d.expectHalf(dataDir, id)
	return id
}

// expectHalf expects an Upload as startHalf has left it.
func (d *device) expectHalf(dataDir, id string) {
	d.t.Helper()
	if state := d.askUpload(id); state.status != http.StatusOK || state.Received != 5 || state.File != nil {
		d.t.Errorf("the Upload is not there: %+v", state)
	}
	if content, err := os.ReadFile(filepath.Join(dataDir, "content", id)); err != nil || string(content) != "hello" {
		d.t.Errorf("its content is %q, %v", content, err)
	}
}

func (d *device) expectRemoval(dataDir, id string) {
	d.t.Helper()
	waitFor(d.t, "the removal", func() bool {
		_, err := os.Stat(filepath.Join(dataDir, "content", id))
		return os.IsNotExist(err)
	})
	if state := d.askUpload(id); state.status != http.StatusNotFound {
		d.t.Errorf("the removed Upload: %+v", state)
	}
}

func TestServerRemovesAbandonedUploadsAtStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	var ids []string
	for _, name := range []string{"abandoned", "recent"} {
		ids = append(ids, d.startHalf(dir, name))
	}
	cookies := d.http.Jar.Cookies(must(url.Parse(base)))
	kill()
	damageIn(t, dir, "UPDATE uploads SET last_chunk_at = last_chunk_at - 25 * 3600 WHERE id = ?", ids[0])

	// The regular removal comes only a minute later, so this is the one at the start.
	base, _ = startProcess(t, dir)
	d = newDevice(t, base)
	d.http.Jar.SetCookies(must(url.Parse(base)), cookies)
	d.expectRemoval(dir, ids[0])
	d.expectHalf(dir, ids[1])
}

func TestServerRemovesAbandonedUploadsRegularly(t *testing.T) {
	t.Parallel() // it takes a few seconds
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, _ := startProcess(t, dir, "DFS_UPLOAD_TTL=3s")
	d := signedInDevice(t, base)
	d.expectRemoval(dir, d.startHalf(dir, "x"))
}

// smallDisk returns a directory on a filesystem of its own that is small enough
// to be filled. Containers have one. All tests share its space, also those in other
// processes on this machine, so only one test at a time can have it. A test must not
// ask twice: it would wait for itself.
func smallDisk(t *testing.T) string {
	t.Helper()
	const mount = "/dev/shm"
	var disk syscall.Statfs_t
	if err := syscall.Statfs(mount, &disk); err != nil || disk.Blocks*uint64(disk.Bsize) > 256<<20 {
		t.Skip("there is no small filesystem at " + mount)
	}
	// The system unlocks it too when the process ends in whatever way.
	lock := must(os.Open(mount))
	t.Cleanup(func() { lock.Close() }) // the last cleanup, after the space is free again
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	dir := must(os.MkdirTemp(mount, "dfs-test-"))
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

func freeSpace(t *testing.T, dir string) int64 {
	t.Helper()
	var disk syscall.Statfs_t
	if err := syscall.Statfs(dir, &disk); err != nil {
		t.Fatal(err)
	}
	return int64(disk.Bavail) * int64(disk.Bsize)
}

func TestUploadsReserveSpace(t *testing.T) {
	const mb = 1 << 20
	dir := smallDisk(t)
	// The database takes a little of these 17 MB too.
	s := startServiceIn(t, dir, "", freeSpace(t, dir)-17*mb)
	d := signedInDevice(t, s.URL)

	// Of many simultaneous Uploads, only two fit.
	started := make(chan uploadState, 10)
	var all sync.WaitGroup
	for i := range cap(started) {
		window := d.anotherWindow()
		all.Go(func() { started <- window.startUpload(fmt.Sprint(i), 7*mb) })
	}
	all.Wait()
	close(started)
	var running []uploadState
	for state := range started {
		if state.status == http.StatusOK {
			d.claims[state.ID] = state.Claim
			running = append(running, state)
		} else if state.status != http.StatusInsufficientStorage || !strings.Contains(state.Error, "At most") {
			t.Errorf("got %+v", state)
		}
	}
	if len(running) != 2 {
		t.Fatalf("%d Uploads have started", len(running))
	}

	// What has arrived is not reserved any more, because it is no longer free.
	expect := func(when string, size int64, status int) {
		t.Helper()
		if state := d.startUpload(when, size); state.status != status {
			t.Errorf("%s, %d bytes: %+v", when, size, state)
		}
	}
	content := testContent(7 * mb)
	for offset := int64(0); offset < 5*mb; offset += chunkSize {
		d.putChunk(running[0].ID, offset, content[offset:offset+chunkSize])
	}
	expect("half arrived", 4*mb, http.StatusInsufficientStorage)
	d.continueUpload(running[0].ID, 5*mb, content)
	expect("finished", 4*mb, http.StatusInsufficientStorage)
	expect("fits", mb, http.StatusOK)

	// To continue needs no more space than was reserved.
	s.wait(23 * time.Hour)
	d.putChunk(running[1].ID, 0, content[:chunkSize])
	s.wait(2 * time.Hour)
	s.RemoveAbandonedUploads() // the one that fitted
	expect("still reserved", 4*mb, http.StatusInsufficientStorage)
	s.wait(24 * time.Hour)
	s.RemoveAbandonedUploads()
	expect("abandoned", 7*mb, http.StatusOK)
}

// What another chunk has left behind is not a reason to promise its space again:
// it can disappear at any moment. A sparse file is like content that was there
// when its size was read, but not when the free space was.
func TestOnlyRecordedContentHasArrived(t *testing.T) {
	const mb = 1 << 20
	dir := smallDisk(t)
	s := startServiceIn(t, dir, "", freeSpace(t, dir)-10*mb)
	d := signedInDevice(t, s.URL)
	id := d.startUpload("running", 7*mb).ID
	d.putChunk(id, 0, strings.Repeat("x", chunkSize))
	if err := os.Truncate(filepath.Join(dir, "content", id), 7*mb); err != nil {
		t.Fatal(err)
	}
	if state := d.startUpload("too much", 5*mb); state.status != http.StatusInsufficientStorage {
		t.Errorf("space was promised twice: %+v", state)
	}
	if state := d.startUpload("fits", mb); state.status != http.StatusOK {
		t.Errorf("got %+v", state)
	}
}

func TestLimitsOfReserve(t *testing.T) {
	t.Parallel()
	const huge = "INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at) " +
		"VALUES (?1, 1, ?1, 9223372036854775807, 1, ?1, 0, x'00', 9999999999)"
	for name, c := range map[string]struct {
		minFree int64
		running []string
	}{
		"less than the reserve is free": {minFree: 1 << 60},
		"largest reserve":               {minFree: math.MaxInt64, running: []string{"a"}},
		"huge Uploads":                  {running: []string{"a", "b", "c"}},
	} {
		s := startServiceIn(t, t.TempDir(), "", c.minFree)
		for _, id := range c.running {
			s.damage(t, huge, id)
		}
		d := signedInDevice(t, s.URL)
		for _, size := range []int64{0, 1, maxFileSize} {
			state := d.startUpload("x", size)
			if state.status != http.StatusInsufficientStorage || !strings.Contains(state.Error, "At most 0 B") {
				t.Errorf("%s, a file of %d bytes: %+v", name, size, state)
			}
		}
	}
}

// fill takes all the space of a disk except for the last bytes.
func fill(t *testing.T, dir string, except int64) (free func()) {
	t.Helper()
	name := filepath.Join(dir, "ballast")
	f := must(os.Create(name))
	defer f.Close()
	block := make([]byte, 1<<20)
	for size := len(block); size > 0; {
		if _, err := f.Write(block[:size]); errors.Is(err, syscall.ENOSPC) {
			size /= 2
		} else if err != nil {
			t.Fatal(err)
		}
	}
	size := must(f.Seek(0, io.SeekEnd))
	if err := f.Truncate(size - except); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFullDisk(t *testing.T) {
	dir := smallDisk(t)
	s := startServiceIn(t, dir, "", 0)
	d := signedInDevice(t, s.URL)
	old := d.upload("old", testContent(1000))
	content := testContent(4*chunkSize + 10)
	id := d.startUpload("x", int64(len(content))).ID
	d.putChunk(id, 0, content[:chunkSize])

	free := fill(t, dir, chunkSize/2)
	for range 2 {
		state := d.putChunk(id, chunkSize, content[chunkSize:2*chunkSize])
		if state.status != http.StatusInsufficientStorage || state.Received != chunkSize || !strings.Contains(state.Error, "disk is full") {
			t.Fatalf("on a full disk: %+v", state)
		}
	}
	// The rejected chunk has left enough room to make more.
	expectDone(t, d.deleteFile(old.File.ID))
	free()

	other := d.upload("other", "other")
	free = fill(t, dir, 0)
	p := d.deleteFile(other.File.ID)
	expectPage(t, p, http.StatusInsufficientStorage, "disk is full, so the File could not be deleted")
	p = d.deleteFile(other.File.ID, "Accept-Language", "hu")
	expectPage(t, p, http.StatusInsufficientStorage, "ezért a fájlt nem sikerült törölni")
	if state := d.putChunk(id, chunkSize, content[chunkSize:2*chunkSize]); state.status != http.StatusInsufficientStorage {
		t.Errorf("without a single free byte: %+v", state)
	}
	if state := d.askUpload(id); state.status != http.StatusOK || state.Received != chunkSize {
		t.Errorf("confirmed content is lost: %+v", state)
	}
	free()
	state := d.continueUpload(id, chunkSize, content)
	d.expectContent(state, content)
	expectHash(t, s.dataDir, state, content)
}

// The chunk itself is safely on disk, but it does not count without its record.
func TestNoRoomToRecordChunk(t *testing.T) {
	dir := smallDisk(t)
	s := startServiceIn(t, dir, "", 0)
	d := signedInDevice(t, s.URL)
	content := testContent(3 * chunkSize)
	id := d.startUpload("x", int64(len(content))).ID
	for offset := int64(0); offset < int64(len(content)); offset += chunkSize {
		free := fill(t, dir, chunkSize)
		state := d.putChunk(id, offset, content[offset:offset+chunkSize])
		if state.status != http.StatusInsufficientStorage || state.Received != offset || state.File != nil {
			t.Errorf("chunk at %d: %+v", offset, state)
		}
		if info, err := os.Stat(filepath.Join(dir, "content", id)); err != nil || info.Size() != offset+chunkSize {
			t.Errorf("the chunk at %d did not fit: %v", offset, err)
		}
		if state := d.askUpload(id); state.status != http.StatusOK || state.Received != offset {
			t.Errorf("after the chunk at %d: %+v", offset, state)
		}
		free()
		if state := d.putChunk(id, offset, content[offset:offset+chunkSize]); state.status != http.StatusOK {
			t.Fatalf("with free space, chunk at %d: %+v", offset, state)
		}
	}
	state := d.askUpload(id)
	d.expectContent(state, content)
	expectHash(t, s.dataDir, state, content)
}

// SHA-256 works on blocks of 64 bytes, so the saved state must include a part of
// a block.
func TestHashOfUnevenChunks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	content := testContent(5000)
	id := d.startUpload("x", int64(len(content))).ID
	offset := 0
	put := func(size int) (state uploadState) {
		t.Helper()
		chunk := content[offset : offset+size]
		if state := d.putBody(d.chunkPath(id, int64(offset), chunk), strings.NewReader(chunk[1:]+"!")); state.status != http.StatusUnprocessableEntity {
			t.Fatalf("a corrupt chunk at %d: %+v", offset, state)
		}
		if state = d.putChunk(id, int64(offset), chunk); state.status != http.StatusOK {
			t.Fatalf("chunk at %d: %+v", offset, state)
		}
		offset += size
		return state
	}
	put(1001)
	cookies, claims, user := d.http.Jar.Cookies(must(url.Parse(base))), d.claims, d.user
	kill()
	base, _ = startProcess(t, dir, "DFS_CHUNK_SIZE=1KB")
	d = newDevice(t, base)
	d.http.Jar.SetCookies(must(url.Parse(base)), cookies)
	d.claims, d.user = claims, user
	for _, size := range []int{1, 63, 64, 65, 1024, 7, 1024, 1024} {
		put(size)
	}
	state := put(len(content) - offset)
	d.expectContent(state, content)
	expectHash(t, dir, state, content)
}

// Before migration 3, Files had no SHA-256 and Uploads could not be continued.
func TestDataFromBeforeHashes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	db := must(sql.Open("sqlite", filepath.Join(dir, "dfs.db")))
	for _, statement := range []string{
		string(must(os.ReadFile("../../internal/store/migrations/0001_users.sql"))),
		string(must(os.ReadFile("../../internal/store/migrations/0002_files.sql"))),
		`PRAGMA user_version = 2;
		INSERT INTO users VALUES (1, 'old', 0, 'x');
		INSERT INTO uploads VALUES ('UPLOAD', 1, 'half', 10, 5);
		INSERT INTO used_ids VALUES ('AAAAAAAA');
		INSERT INTO files VALUES ('AAAAAAAA', 'FILE', 1, 'whole', 5, 0);`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	if err := os.Mkdir(filepath.Join(dir, "content"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"UPLOAD", "FILE"} {
		if err := os.WriteFile(filepath.Join(dir, "content", name), []byte("hello"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	env, stop := startServer(t, dir)
	defer stop()
	d := newDevice(t, "http://"+env["DFS_LISTEN"])
	expectPage(t, d.get("/AAAAAAAA/whole"), http.StatusOK, "whole")
	expectPage(t, d.get("/d/AAAAAAAA/whole"), http.StatusOK, "hello")
	if entries := must(os.ReadDir(filepath.Join(dir, "content"))); len(entries) != 1 || entries[0].Name() != "FILE" {
		t.Errorf("on disk: %v", entries)
	}
}
