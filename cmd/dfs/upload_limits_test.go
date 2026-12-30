package main

import (
	"crypto/sha256"
	"encoding"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

// startWith starts or continues an Upload of 7 bytes. More fields are name, value pairs.
func (d *device) startWith(name string, more ...string) uploadState {
	d.t.Helper()
	state := readState(d.t, d.api(http.MethodPost, "uploads", startBody(name, more...)))
	if state.status == http.StatusOK {
		d.claims[state.ID] = state.Claim
	}
	return state
}

// startBody describes a file of 7 bytes like startWith. File Limits get their own object,
// and only if there are any: without it, the defaults apply.
func startBody(name string, more ...string) map[string]any {
	body := map[string]any{"name": name, "size": 7, "modified": 0}
	limits := map[string]string{}
	for i := 0; i < len(more); i += 2 {
		switch field, value := more[i], more[i+1]; field {
		case "expiry_days", "max_downloads":
			limits[field] = value
			body["limits"] = limits
		case "keep_limits", "keep_password":
			body[field] = value == "1"
		default:
			body[field] = value
		}
	}
	return body
}

func TestLimitsChosenAtUpload(t *testing.T) {
	s := startService(t)
	s.stopClock()
	d := signedInDevice(t, s.URL)
	for name, c := range map[string]struct{ days, maxDownloads, want string }{
		"both":    {"3", "5", "Expires: %s Downloads: at most 5"},
		"expiry":  {"3", "", "Expires: %s"},
		"maximum": {"", "5", "Downloads: at most 5"},
		"neither": {"", "", "None"},
	} {
		t.Run(name, func(t *testing.T) {
			id := d.startWith(name, "expiry_days", c.days, "max_downloads", c.maxDownloads).ID
			s.wait(10 * time.Hour) // it counts from the end of the Upload
			d.continueUpload(id, 0, "content")
			d.expectRow(name, "File Limits: "+strings.ReplaceAll(c.want, "%s", inList(s.now().Add(72*time.Hour)))+" Downloads: 0")
		})
	}
}

func TestLimitsOfAnUploadThatGoesOn(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	kept, again, stated := d.startWith("kept", "max_downloads", "3"), d.startWith("again", "expiry_days", "2", "max_downloads", "3"), d.startWith("stated", "max_downloads", "3")
	if list := d.unfinished(); !strings.Contains(list, "Days until expiry: 2 · Maximum number of Downloads: 3") {
		t.Errorf("the File Limits are not in %s", list)
	}
	kill()

	base, _ = startProcess(t, dir)
	d2 := signedInDevice(t, base)
	d2.claims = d.claims
	d2.continueUpload(kept.ID, 0, "content")
	d2.expectRow("kept", "Downloads: at most 3")

	// Chosen again: the new values count, also empty ones.
	d2.startWith("again", "expiry_days", "", "max_downloads", "4")
	d2.continueUpload(again.ID, 0, "content")
	d2.expectRow("again", "File Limits: Downloads: at most 4")

	// A window that only goes on, without a new choice, or does not say anything.
	d2.startWith("stated", "expiry_days", "9", "max_downloads", "9", "keep_limits", "1")
	d2.startWith("stated")
	d2.continueUpload(stated.ID, 0, "content")
	d2.expectRow("stated", "File Limits: Downloads: at most 3")
}

// The answer to the last chunk was lost, and then somebody chooses the file again with
// other File Limits. They get the File that is already there, but not without them.
func TestLimitsOfAnUploadThatHasFinished(t *testing.T) {
	s := startService(t)
	s.stopClock()
	d := signedInDevice(t, s.URL)
	first := d.startWith("x", "max_downloads", "3")
	d.continueUpload(first.ID, 0, "content")

	d.startWith("x", "previous", first.ID, "max_downloads", "9", "keep_limits", "1")
	d.expectRow("x", "at most 3")
	again := []string{"previous", first.ID, "attempt", "1", "expiry_days", "1", "max_downloads", ""}
	if state := d.startWith("x", again...); state.File == nil {
		t.Fatalf("got %+v", state)
	}
	d.expectRow("x", "File Limits: Expires: "+inList(s.now().Add(24*time.Hour))+" Downloads: 0")

	// Repeating the request does not undo what has been changed since.
	d.setLimits(d.startWith("x", "previous", first.ID).File.ID, "never", "7")
	d.startWith("x", again...)
	d.expectRow("x", "File Limits: Downloads: at most 7")
}

// Another window can have chosen others. So a window learns from every answer which File
// Limits apply.
func TestAnswersSayWhichLimitsApply(t *testing.T) {
	s := startService(t)
	s.stopClock()
	a := signedInDevice(t, s.URL)
	b := a.anotherWindow()
	expect := func(state uploadState, expiryDays, maxDownloads int64) {
		t.Helper()
		if state.status != http.StatusOK || state.File != nil || state.Limits.ExpiryDays != expiryDays || state.Limits.MaxDownloads != maxDownloads {
			t.Fatalf("want %d days and %d Downloads: %+v", expiryDays, maxDownloads, state)
		}
	}
	first := []string{"attempt", "1", "expiry_days", "2", "max_downloads", "1"}
	id := a.startWith("x", first...).ID
	expect(a.askUpload(id), 2, 1)
	expect(b.startWith("x", "expiry_days", "", "max_downloads", ""), 0, 0)
	expect(b.startWith("x", "expiry_days", "3", "max_downloads", "5"), 3, 5)
	expect(a.startWith("x", first...), 3, 5) // the repetition of a request whose answer was lost
	expect(a.startWith("x", "expiry_days", "2", "max_downloads", "1", "keep_limits", "1"), 3, 5)
	expect(a.askUpload(id), 3, 5)
	expect(a.putChunk(id, 0, "con"), 3, 5)

	expectFile := func(state uploadState, expiresAt time.Time, maxDownloads int64) {
		t.Helper()
		want := ""
		if !expiresAt.IsZero() {
			want = expiresAt.UTC().Format(time.RFC3339)
		}
		if state.File == nil || state.File.ExpiresAt != want || state.File.MaxDownloads != maxDownloads {
			t.Fatalf("want %q and %d Downloads: %+v, %+v", want, maxDownloads, state, state.File)
		}
	}
	expectFile(a.putChunk(id, 3, "tent"), s.now().Add(72*time.Hour), 5)
	s.wait(time.Hour)
	expectFile(a.askUpload(id), s.now().Add(71*time.Hour), 5)
	expectFile(a.discard(id), s.now().Add(71*time.Hour), 5)
	expectFile(a.startWith("x", "previous", id, "max_downloads", "9", "keep_limits", "1"), s.now().Add(71*time.Hour), 5)
	expectFile(a.startWith("x", "previous", id, "expiry_days", "1", "max_downloads", ""), s.now().Add(24*time.Hour), 0)
	a.setLimits(a.fileID("x"), "never", "4")
	expectFile(a.askUpload(id), time.Time{}, 4)
}

func TestLimitsRefusedAtUpload(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	for field, values := range map[string][]string{
		"expiry_days":   {"0", "-1", "1.5", "36501", "x"},
		"max_downloads": {"0", "-1", "1.5", "1000000001", "x"},
	} {
		for _, value := range values {
			if state := d.startWith("x", field, value); state.status != http.StatusUnprocessableEntity || !strings.Contains(state.Error, "must be a whole number") {
				t.Errorf("%s %q: %+v", field, value, state)
			}
		}
	}
	if list := d.unfinished(); list != "" {
		t.Errorf("an Upload has started: %s", list)
	}
}

func TestDefaultLimits(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) {
		cfg.DefaultLimits = store.ChosenLimits{ExpiryDays: 14, MaxDownloads: 20}
	})
	s.stopClock()
	d := signedInDevice(t, s.URL)
	expectPage(t, d.ask("session"), http.StatusOK, `"default_limits":{"expiry_days":14,"max_downloads":20},"max_expiry_days":36500,"max_download_limit":1000000000,`)
	d.continueUpload(d.startWith("silent").ID, 0, "content")
	d.expectRow("silent", "Expires: "+inList(s.now().Add(14*24*time.Hour)), "at most 20")
	d.continueUpload(d.startWith("emptied", "expiry_days", "", "max_downloads", "").ID, 0, "content")
	d.expectRow("emptied", "None")

	expectPage(t, signedInDevice(t, startService(t).URL).ask("session"), http.StatusOK, `"default_limits":{},`)
}

// Files and Uploads from before migration 5 have no File Limits, whatever the defaults
// are.
func TestDataFromBeforeLimits(t *testing.T) {
	dir := t.TempDir()
	var script strings.Builder
	for _, name := range []string{"0001_users", "0002_files", "0003_resume_uploads", "0004_upload_attempts"} {
		script.Write(must(os.ReadFile("../../internal/store/migrations/" + name + ".sql")))
	}
	script.WriteString(`PRAGMA user_version = 4;
		INSERT INTO users VALUES (1, 'old', 0, 'x');
		INSERT INTO used_ids VALUES ('AAAAAAAA');
		INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at) VALUES ('AAAAAAAA', 'FILE', 1, 'x', 7, 0);
		INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at)
			VALUES ('UPLOAD', 1, 'half', 7, 0, 'CLAIM', 3, x'`)
	hash := sha256.New()
	io.WriteString(hash, "con")
	fmt.Fprintf(&script, "%x', unixepoch());", must(hash.(encoding.BinaryMarshaler).MarshalBinary()))
	damageIn(t, dir, script.String())
	if err := os.Mkdir(dir+"/content", 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"FILE": "content", "UPLOAD": "con"} {
		if err := os.WriteFile(dir+"/content/"+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, stderr, err := command(dir, adminPassword, "reset-password", "old"); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir, "DFS_DEFAULT_EXPIRY_DAYS", "1", "DFS_DEFAULT_MAX_DOWNLOADS", "1")
	defer stop()
	d := newDevice(t, "http://"+env["DFS_LISTEN"])
	expectDone(t, d.signIn("old", adminPassword))
	d.expectRow("x", "File Limits: None Downloads: 0")
	expectPage(t, newDevice(t, d.base).get("/d/AAAAAAAA/x"), http.StatusOK, "content")
	d.expectDownloads("x", "1")

	d.claims["UPLOAD"] = "CLAIM"
	half := d.continueUpload("UPLOAD", 3, "content")
	d.expectContent(half, "content")
	expectHash(t, dir, half, "content")
	d.expectRow("half", "File Limits: None Downloads: 0")
	d.continueUpload(d.startWith("new").ID, 0, "content")
	d.expectRow("new", "Expires:", "at most 1")
}
