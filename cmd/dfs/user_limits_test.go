package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

const day = 24 * time.Hour

type userLimits struct {
	MaxStorage    int64 `json:"max_storage"`
	MaxFileSize   int64 `json:"max_file_size"`
	MaxExpiryDays int64 `json:"max_expiry_days"`
}

// allowance is what the server says to a User about what they may do.
type allowance struct {
	userLimits
	Used          int64
	ReservedSize  int64 `json:"reserved_size"`
	DefaultLimits struct {
		ExpiryDays   int64 `json:"expiry_days"`
		MaxDownloads int64 `json:"max_downloads"`
	} `json:"default_limits"`
}

func (d *device) allowance() (a allowance) {
	d.t.Helper()
	p := d.ask("allowance")
	if decode(d.t, p, &a); p.StatusCode != http.StatusOK {
		d.t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return a
}

func (d *device) expectUsed(used, reserved int64) {
	d.t.Helper()
	if a := d.allowance(); a.Used != used || a.ReservedSize != reserved {
		d.t.Fatalf("%d bytes are used, %d of them for Uploads, want %d and %d", a.Used, a.ReservedSize, used, reserved)
	}
}

// setUserLimits gives the User with this path User Limits. "" stands for none.
func (d *device) setUserLimits(path string, storage, fileSize, days any) {
	d.t.Helper()
	expectDone(d.t, d.api(http.MethodPut, path+"/limits", userLimitsBody{storage, fileSize, days}))
}

func (d *device) userLimits(path string) userLimits {
	d.t.Helper()
	return d.listedUser(path).Limits
}

func (d *device) listedUser(path string) (user listedUser) {
	d.t.Helper()
	p := d.ask(path)
	if decode(d.t, p, &user); p.StatusCode != http.StatusOK || path != fmt.Sprintf("users/%d", user.ID) {
		d.t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return user
}

func (d *device) managedFile(id string) (file managedFile) {
	d.t.Helper()
	p := d.ask("files/" + id)
	if decode(d.t, p, &file); p.StatusCode != http.StatusOK || file.ID != id {
		d.t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return file
}

// expectStarted expects the answer to the start of an Upload that goes on.
func expectStarted(t *testing.T, state uploadState) uploadState {
	t.Helper()
	if state.status != http.StatusOK || state.ID == "" || state.File != nil {
		t.Fatalf("it has not started: %+v", state)
	}
	return state
}

// expectRefused expects that an Upload does not start.
func expectRefused(t *testing.T, state uploadState, status int, code string, maximum int64) {
	t.Helper()
	if state.status != status || state.Problem.Code != code || state.Problem.Maximum != maximum || state.ID != "" || strings.Contains(state.Error, "%!") {
		t.Fatalf("want %d, %s and %d: %+v", status, code, maximum, state)
	}
}

const (
	tooLarge  = http.StatusRequestEntityTooLarge
	noRoom    = http.StatusInsufficientStorage
	cannotUse = http.StatusUnprocessableEntity
)

func TestSettingUserLimits(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	if got := admin.userLimits(path); got != (userLimits{}) {
		t.Errorf("without defaults, a new User has %+v", got)
	}
	// What was set comes back exactly.
	for _, c := range []struct {
		body any
		want userLimits
	}{
		{userLimitsBody{"1536MB", "1025B", "30"}, userLimits{1536 << 20, 1025, 30}},
		{userLimitsBody{1025, 1, 36500}, userLimits{1025, 1, 36500}},
		{userLimitsBody{"8192TB", "8mb", 1}, userLimits{1 << 53, 8 << 20, 1}},
		{userLimitsBody{int64(1 << 53), nil, nil}, userLimits{1 << 53, 0, 0}},
		{userLimitsBody{" 20 GB ", " ", ""}, userLimits{20 << 30, 0, 0}},
		{userLimitsBody{"", "7KB", ""}, userLimits{0, 7 << 10, 0}},
		{`{"max_expiry_days": 5}`, userLimits{0, 0, 5}},
		{`{}`, userLimits{}},
		{userLimitsBody{"2GB", "3MB", 4}, userLimits{2 << 30, 3 << 20, 4}},
	} {
		expectDone(t, admin.api(http.MethodPut, path+"/limits", c.body))
		if got := admin.userLimits(path); got != c.want {
			t.Errorf("%v: got %+v, want %+v", c.body, got, c.want)
		}
	}
	for _, c := range []struct {
		body    userLimitsBody
		code    string
		maximum int64
		text    string
	}{
		{userLimitsBody{"20", "", ""}, "bad-max-storage", 1 << 53, "for example 20GB, and at most 8192TB"},
		{userLimitsBody{"1.5GB", "", ""}, "bad-max-storage", 1 << 53, "whole number"},
		{userLimitsBody{1.5, "", ""}, "bad-max-storage", 1 << 53, "whole number"},
		{userLimitsBody{-1, "", ""}, "bad-max-storage", 1 << 53, "whole number"},
		{userLimitsBody{0, "", ""}, "bad-max-storage", 1 << 53, "whole number"},
		{userLimitsBody{"0GB", "", ""}, "bad-max-storage", 1 << 53, "whole number"},
		{userLimitsBody{"9007199254740993B", "", ""}, "bad-max-storage", 1 << 53, "8192TB"},
		{userLimitsBody{"99999999TB", "", ""}, "bad-max-storage", 1 << 53, "8192TB"},
		{userLimitsBody{"", "lots", ""}, "bad-max-file-size", maxFileSize, "at most 8MB, the maximum of the server"},
		{userLimitsBody{"", "0B", ""}, "bad-max-file-size", maxFileSize, "8MB"},
		{userLimitsBody{"", maxFileSize + 1, ""}, "bad-max-file-size", maxFileSize, "8MB"},
		{userLimitsBody{"", "", "0"}, "bad-max-expiry-days", 36500, "from 1 to 36500"},
		{userLimitsBody{"", "", "36501"}, "bad-max-expiry-days", 36500, "from 1 to 36500"},
		{userLimitsBody{"", "", "1.5"}, "bad-max-expiry-days", 36500, "from 1 to 36500"},
	} {
		got := expectProblem(t, admin.api(http.MethodPut, path+"/limits", c.body), cannotUse, c.code)
		if got.Minimum != 1 || got.Maximum != c.maximum || !strings.Contains(got.Message, c.text) {
			t.Errorf("%+v: %+v", c.body, got)
		}
	}
	for _, body := range []any{"", "[]", `{"max_storage": true}`, `{"max_storage": "1GB", "max_uploads": 3}`} {
		expectProblem(t, admin.api(http.MethodPut, path+"/limits", body), http.StatusBadRequest, "bad-request")
	}
	if got := admin.userLimits(path); got != (userLimits{2 << 30, 3 << 20, 4}) {
		t.Errorf("something has changed: %+v", got)
	}

	// For an Admin they are kept, but do not apply until they are one no longer.
	expectDone(t, admin.act(path, "make-admin"))
	if got := eve.allowance(); got.userLimits != (userLimits{0, maxFileSize, 0}) {
		t.Errorf("an Admin is allowed %+v", got)
	}
	admin.setUserLimits(path, "1GB", "2MB", 3)
	expectPage(t, admin.ask(path), http.StatusOK, `"is_admin":true`)
	if got := admin.userLimits(path); got != (userLimits{1 << 30, 2 << 20, 3}) {
		t.Errorf("the limits of an Admin are %+v", got)
	}
	expectDone(t, admin.act(path, "make-user"))
	if got := eve.allowance(); got.userLimits != (userLimits{1 << 30, 2 << 20, 3}) {
		t.Errorf("eve is allowed %+v", got)
	}
}

func TestAllowance(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) {
		cfg.DefaultLimits = store.ChosenLimits{ExpiryDays: 14, MaxDownloads: 20}
	})
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	expect := func(days, defaultDays int64) {
		t.Helper()
		if a := eve.allowance(); a.MaxExpiryDays != days || a.DefaultLimits.ExpiryDays != defaultDays || a.DefaultLimits.MaxDownloads != 20 {
			t.Errorf("got %+v, want %d days and by default %d", a, days, defaultDays)
		}
	}
	expect(0, 14)
	admin.setUserLimits(path, "", "", 30)
	expect(30, 14)
	admin.setUserLimits(path, "", "", 3)
	expect(3, 3)

	eve.upload("a", "hello")
	admin.upload("of somebody else", "x")
	eve.expectUsed(5, 0)
	id := eve.startUpload("b", 100).ID
	eve.expectUsed(105, 100)
	eve.putChunk(id, 0, "half") // that does not matter
	eve.expectUsed(105, 100)
	eve.discard(id)
	eve.expectUsed(5, 0)
	admin.expectUsed(1, 0)
}

// The smaller one of the User's limit and that of the server applies.
func TestLargestFileOfUser(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	expectRefused(t, eve.startUpload("x", maxFileSize+1), tooLarge, "too-large", maxFileSize)
	admin.setUserLimits(path, "", 1000, "")
	expectStarted(t, eve.startUpload("fits", 1000))
	expectRefused(t, eve.startUpload("x", 1001), tooLarge, "too-large-for-user", 1000)
	expectRefused(t, eve.startUpload("x", maxFileSize+1), tooLarge, "too-large-for-user", 1000)
	p := eve.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": "99999999999999999999", "modified": 1}, "Accept-Language", "hu")
	if got := expectProblem(t, p, tooLarge, "too-large-for-user"); got.Maximum != 1000 || !strings.Contains(got.Message, "legfeljebb 1000 B") {
		t.Errorf("got %+v", got)
	}
	// As large as that of the server is no limit of their own.
	admin.setUserLimits(path, "", maxFileSize, "")
	expectRefused(t, eve.startUpload("x", maxFileSize+1), tooLarge, "too-large", maxFileSize)
	s.damage(t, "UPDATE users SET max_file_size = ? WHERE username = 'eve'", 2*maxFileSize) // from when the server allowed more
	expectRefused(t, eve.startUpload("x", maxFileSize+1), tooLarge, "too-large", maxFileSize)
	if a := eve.allowance(); a.MaxFileSize != maxFileSize {
		t.Errorf("got %+v", a)
	}

	// Not for an Admin.
	admin.setUserLimits(path, "", 1, "")
	expectDone(t, admin.act(path, "make-admin"))
	expectStarted(t, eve.startUpload("now", maxFileSize))
	expectDone(t, admin.act(path, "make-user"))
	expectRefused(t, eve.startUpload("again", maxFileSize), tooLarge, "too-large-for-user", 1)
}

func TestStorageOfUser(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	admin.upload("of somebody else", "0123456789")
	admin.setUserLimits(path, 100, "", "")

	// Files, Expired Files and the full size of Uploads count.
	live := eve.upload("live", strings.Repeat("x", 10)).File
	expired := eve.upload("expired", strings.Repeat("x", 20)).File
	eve.setLimits(expired.ID, "1", "")
	s.wait(day)
	eve.expectRow("expired", "Expired:")
	half := expectStarted(t, eve.startUpload("half", 30)).ID
	eve.putChunk(half, 0, strings.Repeat("x", 20))
	expectRefused(t, eve.startUpload("x", 41), noRoom, "no-storage", 40)
	expectStarted(t, eve.startUpload("exactly", 40))
	eve.expectUsed(100, 70)
	expectRefused(t, eve.startUpload("x", 1), noRoom, "no-storage", 0)
	eve.upload("empty", "") // needs nothing

	// Lowering it deletes nothing. But nothing new starts, not even an empty file.
	admin.setUserLimits(path, 99, "", "")
	eve.expectUsed(100, 70)
	refused := eve.startUpload("also empty", 0)
	expectRefused(t, refused, noRoom, "no-storage", 0)
	if !strings.Contains(refused.Error, "0 B is left") {
		t.Errorf("got %q", refused.Error)
	}
	if state := eve.continueUpload(half, 20, strings.Repeat("x", 30)); state.File == nil {
		t.Errorf("the Upload does not go on: %+v", state)
	}

	// What is deleted, discarded or removed makes room.
	expectDone(t, eve.deleteFile(live.ID))
	expectStarted(t, eve.startUpload("fits", 9))
	expectRefused(t, eve.startUpload("x", 1), noRoom, "no-storage", 0)
	eve.discard(eve.startUpload("exactly", 40).ID)
	expectRefused(t, eve.startUpload("x", 41), noRoom, "no-storage", 40)
	s.wait(8 * day)
	s.RemoveExpiredFiles()
	expectRefused(t, eve.startUpload("x", 61), noRoom, "no-storage", 60)
	s.RemoveAbandonedUploads() // the one of 9 bytes
	expectStarted(t, eve.startUpload("last", 69))

	expectDone(t, admin.act(path, "make-admin"))
	expectStarted(t, eve.startUpload("as an Admin", 1000))
}

// The answers to a User who has several limits, or whose disk has no space either.
func TestLimitsTogether(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 1<<60)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	start := func(size, days string) uploadState { return eve.startWith("x", "size", size, "expiry_days", days) }
	admin.setUserLimits(path, 100, 50, 3)
	expectRefused(t, start("51", "4"), tooLarge, "too-large-for-user", 50)
	expectRefused(t, start("50", "4"), cannotUse, "expiry-too-long", 3)
	expectRefused(t, start("50", "3"), noRoom, "no-space", 0) // on the disk
	admin.setUserLimits(path, 49, 50, 3)
	expectRefused(t, start("50", "3"), noRoom, "no-storage", 49)
	if eve.unfinished() != "" {
		t.Error("something has started")
	}
}

func TestSimultaneousStartsInTheStorageOfAUser(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	admin.setUserLimits(path, 350, "", "")
	started := make(chan int, 20)
	var all sync.WaitGroup
	for i := range cap(started) {
		window := eve.anotherWindow()
		all.Go(func() { started <- window.startUpload(fmt.Sprint(i), 100).status })
	}
	all.Wait()
	close(started)
	count := map[int]int{}
	for status := range started {
		count[status]++
	}
	if count[http.StatusOK] != 3 || count[noRoom] != 17 {
		t.Errorf("got %v", count)
	}
	eve.expectUsed(300, 300)
}

// Sums that no number can hold must not make room.
func TestHugeStorage(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	admin.setUserLimits(path, "8192TB", "", "")
	for _, id := range []string{"a", "b", "c"} {
		s.damage(t, `INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at)
			SELECT ?1, id, ?1, 9223372036854775807, 1, ?1, 0, x'00', 9999999999 FROM users WHERE username = 'eve'`, id)
	}
	expectRefused(t, eve.startUpload("x", 0), noRoom, "no-storage", 0)
	eve.expectUsed(1<<63-1, 1<<63-1)
	s.damage(t, "UPDATE uploads SET owner_id = (SELECT id FROM users WHERE username = '"+adminName+"') WHERE id = 'c'")
	s.damage(t, `INSERT INTO files (id, upload_id, owner_id, name, size, sha256, uploaded_at)
		SELECT 'huge', 'huge', id, 'huge', 9223372036854775807, zeroblob(32), 1 FROM users WHERE username = 'eve'`)
	eve.expectUsed(1<<63-1, 1<<63-1)

	// Admins can still manage everybody.
	var list struct{ Users []listedUser }
	if decode(t, admin.ask("users"), &list); len(list.Users) != 2 {
		t.Fatalf("got %+v", list)
	}
	if user := admin.listedUser(path); user.FilesSize != 1<<63-1 || user.ReservedSize != 1<<63-1 || user.Files != 1 || user.Uploads != 2 {
		t.Errorf("got %+v", user)
	}
	admin.setUserLimits(path, "1GB", "", "")
	if got := admin.userLimits(path); got.MaxStorage != 1<<30 {
		t.Errorf("got %+v", got)
	}
}

// Stricter limits do not stop what has started, whatever happens to it.
func TestStartedUploadGoesOn(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir)
	admin := signedInDevice(t, "http://"+env["DFS_LISTEN"])
	eve, path := admin.addUser("eve", "User")
	content := testContent(3000)
	id := expectStarted(t, eve.startUpload("x", 3000)).ID
	eve.putChunk(id, 0, content[:1000])
	admin.setUserLimits(path, 10, 10, 5)
	eve.putChunk(id, 1000, content[1000:2000])
	stop()

	// The server itself can have become stricter too.
	env, stop = startServer(t, dir, "DFS_MAX_FILE_SIZE", "20B")
	defer stop()
	eve = newDevice(t, "http://"+env["DFS_LISTEN"])
	expectDone(t, eve.signIn("eve", userPassword))
	expectRefused(t, eve.startUpload("y", 3000), tooLarge, "too-large-for-user", 10)
	expectRefused(t, eve.startWith("x", "size", "3000", "modified", fmt.Sprint(unchanged), "expiry_days", "6"), cannotUse, "expiry-too-long", 5)
	// It is chosen again, with new File Limits.
	again := expectStarted(t, eve.startWith("x", "size", "3000", "modified", fmt.Sprint(unchanged), "expiry_days", "2", "max_downloads", "4"))
	if again.ID != id || again.Received != 2000 || again.Limits.ExpiryDays != 2 || again.Limits.MaxDownloads != 4 {
		t.Fatalf("got %+v", again)
	}
	expectStarted(t, eve.startUpload("x", 3000)) // without a new choice
	state := eve.continueUpload(id, 2000, content)
	eve.expectContent(state, content)
	eve.expectRow("x", "Expires:", "at most 4")
}

// If the answer to a start got lost, it is repeated. That is no new choice, and needs no room.
func TestRepeatedStartAfterStricterLimits(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	start := func() uploadState {
		return eve.startWith("x", "size", "3000", "attempt", "1", "expiry_days", "30", "max_downloads", "4")
	}
	first := expectStarted(t, start())
	admin.setUserLimits(path, 10, 10, 5)
	again := expectStarted(t, start())
	if again.ID != first.ID || again.Limits.ExpiryDays != 5 || again.Limits.MaxDownloads != 4 {
		t.Errorf("got %+v", again)
	}
	eve.expectUsed(3000, 3000)
	admin.setUserLimits(path, "", "", "") // the 30 days have only been hidden
	eve.continueUpload(first.ID, 0, strings.Repeat("x", 3000))
	eve.expectRow("x", "Expires: "+inList(s.now().Add(30*day)), "at most 4")
	eve.expectUsed(3000, 0)
}

// A limit that applies only for a while during the Upload takes nothing away.
func TestExpiryLimitDuringUpload(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	for name, before := range map[string]any{"limited before": 60, "unlimited before": ""} {
		for _, isContinued := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, %v", name, isContinued), func(t *testing.T) {
				file := strings.ReplaceAll(t.Name()[strings.Index(t.Name(), "/")+1:], ",", "")
				admin.setUserLimits(path, "", "", before)
				id := expectStarted(t, eve.startWith(file, "expiry_days", "30")).ID
				admin.setUserLimits(path, "", "", 5)
				if got := eve.askUpload(id); got.Limits.ExpiryDays != 5 {
					t.Errorf("in between: %+v", got)
				}
				if isContinued { // the page sends what it has been told
					got := expectStarted(t, eve.startWith(file, "expiry_days", "5", "keep_limits", "1"))
					if got.ID != id || got.Limits.ExpiryDays != 5 {
						t.Errorf("continued: %+v", got)
					}
				}
				admin.setUserLimits(path, "", "", before)
				if got := eve.continueUpload(id, 0, "content"); got.File == nil || got.File.ExpiresAt != rfc3339(s.now().Add(30*day)) {
					t.Errorf("got %+v, %+v", got, got.File)
				}
			})
		}
	}
}

func TestExpiryChosenAtUploadByLimitedUser(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.DefaultLimits.ExpiryDays = 14 })
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	expectDays := func(name string, state uploadState, days int64) {
		t.Helper()
		if expectStarted(t, state); state.Limits.ExpiryDays != days {
			t.Errorf("%s: %+v", name, state)
		}
		s.wait(5 * time.Hour)
		eve.continueUpload(state.ID, 0, "content")
		eve.expectRow(name, "Expires: "+inList(s.now().Add(time.Duration(days)*day)))
	}
	admin.setUserLimits(path, "", "", 30)
	expectDays("shortest", eve.startWith("shortest", "expiry_days", "1"), 1)
	expectDays("longest", eve.startWith("longest", "expiry_days", "30"), 30)
	expectDays("default", eve.startWith("default"), 14)
	for _, days := range []string{"31", "36500", ""} {
		got := eve.startWith("x", "expiry_days", days, "max_downloads", "3")
		expectRefused(t, got, cannotUse, "expiry-too-long", 30)
		if got.Problem.Minimum != 1 || !strings.Contains(got.Error, "at most 30 days") {
			t.Errorf("%q: %+v", days, got.Problem)
		}
	}
	expectRefused(t, eve.startWith("x", "expiry_days", "0"), cannotUse, "bad-expiry-days", 36500)
	expectRefused(t, eve.startWith("x", "max_downloads", "3"), cannotUse, "expiry-too-long", 30)
	// Nothing goes on that could be kept, so it is a new choice.
	expectRefused(t, eve.startWith("x", "expiry_days", "", "keep_limits", "1"), cannotUse, "expiry-too-long", 30)

	admin.setUserLimits(path, "", "", 7)
	expectDays("shorter default", eve.startWith("shorter default"), 7)
	expectDone(t, admin.act(path, "make-admin"))
	eve.continueUpload(expectStarted(t, eve.startWith("of an Admin", "expiry_days", "")).ID, 0, "content")
	eve.expectRow("of an Admin", "File Limits: None")

	// Without a default of the server, it is the limit.
	s = startService(t)
	admin = signedInDevice(t, s.URL)
	eve, path = admin.addUser("eve", "User")
	admin.setUserLimits(path, "", "", 9)
	expectDays("no default", eve.startWith("no default"), 9)
}

// What counts is the limit and the role at the end of the Upload.
func TestExpiryIsShortenedAtTheEnd(t *testing.T) {
	setDays := func(days string) string {
		return "UPDATE users SET max_expiry_days = " + days + " WHERE username = 'eve'"
	}
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	const makeAdmin, makeUser = "UPDATE users SET is_admin = 1 WHERE username = 'eve'", "UPDATE users SET is_admin = 0 WHERE username = 'eve'"
	for name, c := range map[string]struct {
		role       string
		days       any // the limit at the start
		chosen     string
		change     string
		want       int64 // 0 if it never expires
		wantBefore int64 // what the answer about the unfinished Upload says after the change
	}{
		"never, then limited":         {"User", "", "", setDays("5"), 5, 5},
		"long, then limited":          {"User", "", "90", setDays("5"), 5, 5},
		"stricter":                    {"User", 30, "30", setDays("5"), 5, 5},
		"short enough":                {"User", 30, "3", setDays("5"), 3, 3},
		"longer":                      {"User", 30, "30", setDays("90"), 30, 30},
		"no longer limited":           {"User", 30, "30", setDays("NULL"), 30, 30},
		"never, then an Admin":        {"User", "", "", setDays("5") + "; " + makeAdmin, 0, 0},
		"Admin, then a User":          {"Admin", 5, "", makeUser, 5, 5},
		"Admin, then a limited User":  {"Admin", "", "90", setDays("5") + "; " + makeUser, 5, 5},
		"Admin, then unlimited again": {"Admin", 5, "", setDays("NULL") + "; " + makeUser, 0, 0},
	} {
		// The change comes at the last moment: the last chunk has found the Upload before it.
		for _, atTheLastMoment := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, %v", name, atTheLastMoment), func(t *testing.T) {
				expectDone(t, admin.act(path, map[string]string{"User": "make-user", "Admin": "make-admin"}[c.role]))
				admin.setUserLimits(path, "", "", c.days)
				id := expectStarted(t, eve.startWith(t.Name()[strings.Index(t.Name(), "/")+1:], "expiry_days", c.chosen, "max_downloads", "3")).ID
				s.wait(time.Hour)
				var state uploadState
				if atTheLastMoment {
					var answer <-chan page
					chunk := must(http.NewRequest(http.MethodPut, eve.base+eve.chunkPath(id, 0, "content"), strings.NewReader("content")))
					s.afterChange(t, 1, func() { answer = eve.sendInBackground(chunk) }, strings.Split(c.change, "; ")...)
					state = readState(t, answered(t, answer))
				} else {
					s.damage(t, c.change)
					if got := eve.askUpload(id); got.Limits.ExpiryDays != c.wantBefore || got.Limits.MaxDownloads != 3 {
						t.Errorf("before the end: %+v", got)
					}
					state = eve.continueUpload(id, 0, "content")
				}
				var want time.Time
				if c.want > 0 {
					want = s.now().Add(time.Duration(c.want) * day)
				}
				if state.File == nil || state.File.ExpiresAt != rfc3339(want) || state.File.MaxDownloads != 3 {
					t.Errorf("want %q: %+v, %+v", rfc3339(want), state, state.File)
				}
			})
		}
	}
}

// Nothing that the request has read before counts, only what is true when it is its turn.
func TestLimitsChangeWhileAStartWaits(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	for name, c := range map[string]struct {
		limits userLimitsBody
		change string
		status int
	}{
		"storage":       {userLimitsBody{"", "", ""}, "UPDATE users SET max_storage = 6 WHERE username = 'eve'", noRoom},
		"file size":     {userLimitsBody{"", "", ""}, "UPDATE users SET max_file_size = 6 WHERE username = 'eve'", tooLarge},
		"expiry":        {userLimitsBody{"", "", ""}, "UPDATE users SET max_expiry_days = 6 WHERE username = 'eve'", cannotUse},
		"now an Admin":  {userLimitsBody{1, 1, 1}, "UPDATE users SET is_admin = 1 WHERE username = 'eve'", http.StatusOK},
		"none any more": {userLimitsBody{1, 1, 1}, "UPDATE users SET max_storage = NULL, max_file_size = NULL, max_expiry_days = NULL WHERE username = 'eve'", http.StatusOK},
	} {
		admin.setUserLimits(path, c.limits.MaxStorage, c.limits.MaxFileSize, c.limits.MaxExpiryDays)
		var answer <-chan page
		s.afterChange(t, 1, func() {
			answer = eve.sendInBackground(eve.apiRequest(http.MethodPost, "uploads", startBody(name, "expiry_days", "7")))
		}, c.change)
		if state := readState(t, answered(t, answer)); state.status != c.status {
			t.Errorf("%s: %+v", name, state)
		}
		s.damage(t, "DELETE FROM uploads; UPDATE users SET is_admin = 0 WHERE username = 'eve'")
	}
}

// managedFile is what a File's page gets.
type managedFile struct {
	listedFile
	LongestExpiry *struct {
		At     string
		Days   int64
		IsOver bool `json:"is_over"`
	} `json:"longest_expiry"`
}

func TestExpiryOfFileOfLimitedUser(t *testing.T) {
	s := startService(t)
	s.stopClock()
	s.wait(time.Second - time.Duration(s.now().Nanosecond())) // times are kept in whole seconds
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	file := eve.upload("x", "content").File
	end := s.now()
	latest := end.Add(30 * day)
	s.wait(10 * day)
	admin.setUserLimits(path, "", "", 30)

	change := func(d *device, expiry, days, maximum string) page {
		var shown any
		if expiry == "longest" {
			shown = rfc3339(latest)
		}
		return d.api(http.MethodPut, "files/"+file.ID+"/limits", limitsBody{expiry, days, maximum, shown})
	}
	expect := func(expiresAt time.Time, maximum, longestDays int64, isOver bool) {
		t.Helper()
		got := eve.managedFile(file.ID)
		if got.ExpiresAt != rfc3339(expiresAt) || got.MaxDownloads != maximum {
			t.Fatalf("want %q and %d: %+v", rfc3339(expiresAt), maximum, got)
		}
		if l := got.LongestExpiry; l == nil || l.At != rfc3339(latest) || l.Days != longestDays || l.IsOver != isOver {
			t.Fatalf("want %d days: %+v", longestDays, l)
		}
	}
	expectTooLate := func(p page, code string) {
		t.Helper()
		if got := expectProblem(t, p, cannotUse, code); got.Latest != rfc3339(latest) || !strings.Contains(got.Message, got.Latest) {
			t.Errorf("got %+v", got)
		}
	}
	expect(time.Time{}, 0, 20, false) // a new limit changes no File
	expectDone(t, change(eve, "keep", "", "5"))
	expect(time.Time{}, 5, 20, false)
	expectTooLate(change(eve, "never", "", "6"), "expiry-too-late")
	expectTooLate(change(eve, "days", "21", "6"), "expiry-too-late")
	expectProblem(t, change(eve, "longest", "3", "6"), cannotUse, "days-not-chosen")
	expectProblem(t, change(eve, "longest", "", "x"), cannotUse, "bad-max-downloads")
	expect(time.Time{}, 5, 20, false)
	expectDone(t, change(eve, "days", "20", "")) // exactly the latest time
	expect(latest, 0, 20, false)
	s.wait(time.Second)
	expectTooLate(change(eve, "days", "20", ""), "expiry-too-late")
	expect(latest, 0, 19, false)
	expectDone(t, change(eve, "days", "19", ""))
	expect(s.now().Add(19*day), 0, 19, false)

	// The last part of a day.
	s.wait(19*day + 12*time.Hour)
	expect(end.Add(29*day+time.Second), 0, 0, false)
	expectTooLate(change(eve, "days", "1", ""), "expiry-too-late")
	expectDone(t, change(eve, "longest", "", "7"))
	expect(latest, 7, 0, false)

	// An Admin is not limited.
	expectDone(t, change(admin, "never", "", ""))
	expect(time.Time{}, 0, 0, false)
	expectDone(t, change(admin, "days", "365", ""))
	expect(s.now().Add(365*day), 0, 0, false)
	if p := admin.ask("files/" + file.ID); strings.Contains(p.body, "longest_expiry") {
		t.Errorf("an Admin is told %s", p.body)
	}
	expectProblem(t, change(admin, "longest", "", ""), cannotUse, "no-longest-expiry")

	// If the Owner changes it again, the limit applies again. But they can keep it.
	extended := s.now().Add(365 * day)
	expectDone(t, change(eve, "keep", "", "9"))
	expect(extended, 9, 0, false)
	expectTooLate(change(eve, "days", "300", ""), "expiry-too-late")
	s.wait(latest.Sub(s.now()) - time.Second)
	expect(extended, 9, 0, false)
	s.wait(time.Second)
	for _, c := range [][2]string{{"longest", ""}, {"never", ""}, {"days", "1"}} {
		expectTooLate(change(eve, c[0], c[1], ""), "expiry-over")
	}
	expect(extended, 9, 0, true)
	expectDone(t, change(eve, "keep", "", ""))
	expect(extended, 0, 0, true)
	expectDone(t, change(admin, "days", "3", ""))
	expect(s.now().Add(3*day), 0, 0, true)

	expectDone(t, admin.act(path, "make-admin"))
	expectDone(t, change(eve, "never", "", ""))
	expectDone(t, admin.act(path, "make-user"))
	admin.setUserLimits(path, "", "", "")
	expectProblem(t, change(eve, "longest", "", ""), cannotUse, "no-longest-expiry")
	expectDone(t, change(eve, "days", "36500", ""))
}

// The role and the limit count that somebody has when it is the turn of their change.
func TestLimitsChangeWhileAChangeWaits(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "Admin")
	file := eve.upload("x", "content").File
	admin.setUserLimits(path, "", "", 5)
	for _, c := range []struct {
		change string
		status int
	}{
		{"UPDATE users SET is_admin = 0 WHERE username = 'eve'", cannotUse},
		{"UPDATE users SET is_admin = 1 WHERE username = 'eve'", http.StatusNoContent},
		{"UPDATE users SET is_admin = 0, max_expiry_days = NULL WHERE username = 'eve'", http.StatusNoContent},
		{"UPDATE users SET max_expiry_days = 5 WHERE username = 'eve'", cannotUse},
	} {
		var answer <-chan page
		s.afterChange(t, 1, func() {
			answer = eve.sendInBackground(eve.apiRequest(http.MethodPut, "files/"+file.ID+"/limits", limitsBody{"days", 6, "", nil}))
		}, c.change)
		if p := answered(t, answer); p.StatusCode != c.status {
			t.Errorf("%s: %s\n%s", c.change, p.Status, p.body)
		}
	}
}

// Whoever chooses the longest expiry gets the time that they have seen, or none.
func TestLongestExpiryThatWasShown(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	file := eve.upload("x", "content").File
	at := func(days int) string { return rfc3339(s.now().Add(time.Duration(days) * day)) }
	eve.setLimits(file.ID, "3", "8")
	before := at(3)
	choose := func(shown any) *http.Request {
		return eve.apiRequest(http.MethodPut, "files/"+file.ID+"/limits", limitsBody{"longest", "", "3", shown})
	}
	expectChanged := func(p page, latest string) {
		t.Helper()
		if got := expectProblem(t, p, cannotUse, "longest-expiry-changed"); got.Latest != latest || !strings.Contains(got.Message, latest) {
			t.Errorf("want %s: %+v", latest, got)
		}
		if now := eve.managedFile(file.ID); now.ExpiresAt != before || now.MaxDownloads != 8 {
			t.Errorf("it has changed: %+v", now)
		}
	}
	admin.setUserLimits(path, "", "", 10)
	expectChanged(eve.do(choose(at(5))), at(10))  // raised
	expectChanged(eve.do(choose(at(20))), at(10)) // lowered
	expectChanged(eve.do(choose(nil)), at(10))
	for _, body := range []any{limitsBody{"longest", "", "", "soon"}, limitsBody{"longest", "", "", 5}, limitsBody{"keep", "", "", at(10)}, limitsBody{"never", "", "", at(10)}} {
		expectProblem(t, eve.api(http.MethodPut, "files/"+file.ID+"/limits", body), http.StatusBadRequest, "bad-request")
	}

	// The limit changes while the request waits for its turn.
	for change, days := range map[string]int{"5": 5, "20": 20} {
		admin.setUserLimits(path, "", "", 10)
		var answer <-chan page
		s.afterChange(t, 1, func() { answer = eve.sendInBackground(choose(at(10))) },
			"UPDATE users SET max_expiry_days = "+change+" WHERE username = 'eve'")
		expectChanged(answered(t, answer), at(days))
	}
	admin.setUserLimits(path, "", "", 10)
	var answer <-chan page
	s.afterChange(t, 1, func() { answer = eve.sendInBackground(choose(at(10))) }, "UPDATE users SET max_expiry_days = NULL WHERE username = 'eve'")
	expectProblem(t, answered(t, answer), cannotUse, "no-longest-expiry")

	admin.setUserLimits(path, "", "", 10)
	expectDone(t, eve.do(choose(at(10))))
	eve.expectRow("x", "Expires: "+inList(s.now().Add(10*day)), "at most 3")
}

// A File that has only run out of Downloads needs no new expiry.
func TestReviveAfterTheLongestExpiry(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	for name, days := range map[string]string{"endless": "", "later": "90"} {
		file := eve.startWith(name, "expiry_days", days, "max_downloads", "1")
		file = eve.continueUpload(file.ID, 0, "content")
		id := file.File.ID
		link := strings.TrimPrefix(file.File.DirectLink, s.URL)
		if p := newDevice(t, s.URL).get(link); p.StatusCode != http.StatusOK {
			t.Fatalf("got %s", p.Status)
		}
		admin.setUserLimits(path, "", "", 5)
		s.wait(6 * day)
		change := func(expiry, maximum string) page {
			return eve.api(http.MethodPut, "files/"+id+"/limits", limitsBody{expiry, "", maximum, nil})
		}
		eve.expectRow(name, "Expired")
		if p := newDevice(t, s.URL).get(link); p.StatusCode != http.StatusNotFound {
			t.Fatalf("got %s", p.Status)
		}
		expectProblem(t, change("never", "2"), cannotUse, "expiry-over")
		expectDone(t, change("keep", "2"))
		if now := eve.managedFile(id); now.ExpiredAt != "" || now.ExpiresAt != file.File.ExpiresAt {
			t.Errorf("%s: %+v", name, now)
		}
		if p := newDevice(t, s.URL).get(link); p.StatusCode != http.StatusOK {
			t.Errorf("%s: got %s", name, p.Status)
		}
		admin.setUserLimits(path, "", "", "")
	}
}

// What was chosen for an Upload applies to the File that it has already become.
func TestChoiceForFinishedUploadOfLimitedUser(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	admin.setUserLimits(path, "", "", 30)
	id := eve.startWith("x", "expiry_days", "3").ID
	eve.continueUpload(id, 0, "content")
	latest := s.now().Add(30 * day)
	choose := func(days, maximum string) uploadState {
		t.Helper()
		return eve.startWith("x", "previous", id, "expiry_days", days, "max_downloads", maximum)
	}
	expect := func(state uploadState, expiresAt time.Time, maximum int64) {
		t.Helper()
		if state.File == nil || state.File.ExpiresAt != rfc3339(expiresAt) || state.File.MaxDownloads != maximum {
			t.Fatalf("want %q and %d: %+v, %+v", rfc3339(expiresAt), maximum, state, state.File)
		}
	}
	s.wait(5 * time.Second)
	expect(choose("30", "1"), latest, 1)
	expect(choose("2", "2"), s.now().Add(2*day), 2)
	expectRefused(t, choose("31", "3"), cannotUse, "expiry-too-long", 30)
	expectRefused(t, choose("", "3"), cannotUse, "expiry-too-long", 30)
	expect(eve.askUpload(id), s.now().Add(2*day), 2)

	// When the latest time has passed, it must not expire at once, nor get more time.
	extended := s.now().Add(90 * day)
	expectDone(t, admin.changeLimits(eve.fileID("x"), "90", ""))
	s.wait(latest.Sub(s.now()))
	expect(choose("30", "4"), extended, 4)
}

// The database of an earlier version. Nobody in it has limits, whatever the defaults are.
func TestDataFromBeforeUserLimits(t *testing.T) {
	dir := t.TempDir()
	var script strings.Builder
	for _, name := range []string{"0001_users", "0002_files", "0003_resume_uploads", "0004_upload_attempts", "0005_file_limits", "0006_download_passwords", "0007_manage_users"} {
		script.Write(must(os.ReadFile("../../internal/store/migrations/" + name + ".sql")))
	}
	hash := sha256.New()
	io.WriteString(hash, "con")
	fmt.Fprintf(&script, `PRAGMA user_version = 7;
		INSERT INTO users VALUES (1, 'old', 0, 'x', 0), (2, 'boss', 1, 'y', 0);
		INSERT INTO used_ids VALUES ('AAAAAAAA');
		INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at) VALUES ('AAAAAAAA', 'FILE', 1, 'x', 7, 0);
		INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at)
			VALUES ('UPLOAD', 1, 'half', 7, 0, 'CLAIM', 3, x'%x', unixepoch());`, must(hash.(encoding.BinaryMarshaler).MarshalBinary()))
	damageIn(t, dir, script.String())
	if err := os.Mkdir(dir+"/content", 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"FILE": "content", "UPLOAD": "con"} {
		if err := os.WriteFile(dir+"/content/"+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"old", "boss"} {
		if _, stderr, err := command(dir, adminPassword, "reset-password", name); err != nil {
			t.Fatal(stderr)
		}
	}
	env, stop := startServer(t, dir, "DFS_USER_MAX_STORAGE", "5B", "DFS_USER_MAX_FILE_SIZE", "4B", "DFS_USER_MAX_EXPIRY_DAYS", "3")
	defer stop()
	expectIntact(t, dir)
	old, boss := newDevice(t, "http://"+env["DFS_LISTEN"]), newDevice(t, "http://"+env["DFS_LISTEN"])
	expectDone(t, old.signIn("old", adminPassword))
	expectDone(t, boss.signIn("boss", adminPassword))
	if got := boss.userLimits("users/1"); got != (userLimits{}) {
		t.Errorf("the limits are %+v", got)
	}
	old.claims["UPLOAD"] = "CLAIM"
	old.expectContent(old.continueUpload("UPLOAD", 3, "content"), "content")
	old.expectRow("half", "File Limits: None")
	old.upload("more", "without a limit")
	expectDone(t, old.changeLimits("AAAAAAAA", "never", "1"))
	for _, role := range []string{"User", "Admin"} { // but new ones have
		if _, path := boss.addUser("new-"+role, role); boss.userLimits(path) != (userLimits{5, 4, 3}) {
			t.Errorf("a new %s has %+v", role, boss.userLimits(path))
		}
	}
}

func TestUserLimitsOfNewAccounts(t *testing.T) {
	dir := t.TempDir()
	createAdmin := func(more ...string) (string, error) {
		env := map[string]string{"DFS_DATA_DIR": dir}
		for i := 0; i < len(more); i += 2 {
			env[more[i]] = more[i+1]
		}
		var stderr bytes.Buffer
		err := run(context.Background(), []string{"create-admin", adminName}, func(name string) string { return env[name] },
			strings.NewReader(adminPassword), io.Discard, &stderr)
		return stderr.String(), err
	}
	for _, c := range [][3]string{
		{"DFS_USER_MAX_STORAGE", "20", "must be a whole number with a unit"},
		{"DFS_USER_MAX_STORAGE", "0GB", "must not be zero"},
		{"DFS_USER_MAX_STORAGE", "8193TB", "must not be larger than 8192TB"},
		{"DFS_USER_MAX_FILE_SIZE", "11GB", "must not be larger than DFS_MAX_FILE_SIZE"},
		{"DFS_USER_MAX_EXPIRY_DAYS", "0", "from 1 to 36500"},
		{"DFS_MAX_FILE_SIZE", "x", "with a unit"},
	} {
		if stderr, err := createAdmin(c[0], c[1]); err == nil || !strings.Contains(stderr, c[0]+": ") || !strings.Contains(stderr, c[2]) {
			t.Errorf("%s=%s: %v, %q", c[0], c[1], err, stderr)
		}
	}
	if entries := must(os.ReadDir(dir)); len(entries) != 0 {
		t.Errorf("a command that has failed has left %v", entries)
	}
	if stderr, err := createAdmin("DFS_MAX_FILE_SIZE", "1536MB", "DFS_USER_MAX_STORAGE", "2TB", "DFS_USER_MAX_FILE_SIZE", "1536MB", "DFS_USER_MAX_EXPIRY_DAYS", "30"); err != nil {
		t.Fatal(stderr)
	}
	want := userLimits{2 << 40, 1536 << 20, 30}
	env, stop := startServer(t, dir, "DFS_USER_MAX_STORAGE", "1GB")
	admin := signedInDevice(t, "http://"+env["DFS_LISTEN"])
	_, eve := admin.addUser("eve", "User")
	if got := admin.userLimits(eve); got != (userLimits{MaxStorage: 1 << 30}) {
		t.Errorf("eve has %+v", got)
	}
	if got := admin.userLimits("users/" + admin.userID()); got != want {
		t.Errorf("the first Admin has %+v", got)
	}
	stop()

	// Other defaults change nobody who is already there.
	env, stop = startServer(t, dir, "DFS_USER_MAX_STORAGE", "7GB", "DFS_USER_MAX_EXPIRY_DAYS", "7")
	defer stop()
	admin = signedInDevice(t, "http://"+env["DFS_LISTEN"])
	if a, b := admin.userLimits(eve), admin.userLimits("users/"+admin.userID()); a != (userLimits{MaxStorage: 1 << 30}) || b != want {
		t.Errorf("got %+v and %+v", a, b)
	}
}
