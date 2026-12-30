package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

const (
	filePassword  = "open sesame"
	wrongPassword = "open barley"
)

// uploadWithPassword uploads a File that has the 7 bytes "content".
func (d *device) uploadWithPassword(name, password string) uploadState {
	d.t.Helper()
	state := d.startWith(name, "password", password)
	if state.status != http.StatusOK || !state.HasPassword {
		d.t.Fatalf("cannot start an Upload with a Download Password: %+v", state)
	}
	return d.continueUpload(state.ID, 0, "content")
}

// basic returns the header with which programs give a password.
func basic(password string) []string {
	return []string{"Authorization", "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+password))}
}

// enter sends the form on the Download Page.
func (d *device) enter(link, password string, headers ...string) page {
	d.t.Helper()
	return d.send(http.MethodPost, path(d.t, link), url.Values{"password": {password}}, headers...)
}

func (d *device) changeDownloadPassword(id, password string) page {
	d.t.Helper()
	return d.api(http.MethodPut, "files/"+id+"/password", newPasswordBody{password})
}

func (d *device) removeDownloadPassword(id string) page {
	d.t.Helper()
	return d.api(http.MethodDelete, "files/"+id+"/password", nil)
}

func (d *device) setDownloadPassword(id, password string) {
	d.t.Helper()
	expectDone(d.t, d.changeDownloadPassword(id, password))
}

const passwordField = `<input id="password" name="password" type="password"`

// expectAsked expects a Direct Link to ask for the Download Password.
func expectAsked(t *testing.T, p page, text string) {
	t.Helper()
	if got, want := p.Header.Get("WWW-Authenticate"), `Basic realm="DFS", charset="UTF-8"`; p.StatusCode != http.StatusUnauthorized || got != want {
		t.Fatalf("got %s with %q, want 401 with %q", p.Status, got, want)
	}
	if !strings.Contains(p.body, text) || p.Header.Get("ETag") != "" || p.Header.Get("Content-Disposition") != "" || p.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("got %v\n%s", p.Header, p.body)
	}
}

func TestDownloadPageAsksForPassword(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.uploadWithPassword("a <b>.txt", filePassword).File
	d := deviceAt(t, s, "192.0.2.1")

	p := d.get(path(t, file.Link))
	expectPage(t, p, http.StatusOK, passwordField)
	if text := plainText(p.body); !strings.Contains(text, "a <b>.txt 7 B Download Password") {
		t.Errorf("the page says %s", text)
	}
	for password, text := range map[string]string{wrongPassword: "Wrong Download Password.", "": "Please enter the Download Password."} {
		p = d.enter(file.Link, password)
		expectPage(t, p, http.StatusUnauthorized, text)
		expectPage(t, p, http.StatusUnauthorized, passwordField)
		expectNoCookie(t, p.Response)
		if p.Header.Get("WWW-Authenticate") != "" || password != "" && strings.Contains(p.body, password) {
			t.Errorf("%q: %v\n%s", password, p.Header, p.body)
		}
	}
	expectPage(t, d.enter(file.Link, wrongPassword, "Accept-Language", "hu"), http.StatusUnauthorized, "Hibás letöltési jelszó.")
	expectPage(t, d.send(http.MethodPost, path(t, file.Link), nil), http.StatusUnauthorized, "Please enter")
	expectPage(t, d.enter(file.Link, strings.Repeat("x", 9000)), http.StatusUnauthorized, "Wrong Download Password.")
	expectPage(t, d.enter(file.Link, filePassword, "Content-Type", "text/plain"), http.StatusBadRequest, "could not be read")
	// In a URL it does not count.
	expectPage(t, d.send(http.MethodPost, path(t, file.Link)+"?password="+url.QueryEscape(filePassword), nil), http.StatusUnauthorized, "Please enter")
	expectAsked(t, d.get(path(t, file.DirectLink)+"?password="+url.QueryEscape(filePassword)), "Please enter")
	admin.expectDownloads("a <b>.txt", "0")

	expectRedirect(t, d.enter(file.Link, filePassword), path(t, file.DirectLink))
	expectPage(t, d.get(path(t, file.DirectLink)), http.StatusOK, "content")
	if p := d.get(path(t, file.Link)); p.StatusCode != http.StatusOK || strings.Contains(p.body, passwordField) {
		t.Errorf("the browser is asked again: %s\n%s", p.Status, p.body)
	}
	expectPage(t, d.pressButton(file.Link), http.StatusOK, "content")
	admin.expectDownloads("a <b>.txt", "1")

	// Another browser is asked, even from the same address.
	other := deviceAt(t, s, "192.0.2.1")
	expectPage(t, other.get(path(t, file.Link)), http.StatusOK, passwordField)
	expectAsked(t, other.get(path(t, file.DirectLink)), "Please enter")
	admin.expectRow("a <b>.txt", "a <b>.txt Protected by a Download Password.")
}

// Without a Download Password, nothing has changed, whatever is sent.
func TestNoPasswordIsAskedWithoutOne(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	if p := deviceAt(t, s, "192.0.2.1").get(path(t, file.Link)); strings.Contains(p.body, "<input") || strings.Contains(p.body, "Password") {
		t.Errorf("the page asks for something:\n%s", p.body)
	}
	for name, p := range map[string]page{
		"no body":    deviceAt(t, s, "192.0.2.1").send(http.MethodPost, path(t, file.Link), nil),
		"other type": deviceAt(t, s, "192.0.2.1").enter(file.Link, "x", "Content-Type", "text/plain"),
		"password":   deviceAt(t, s, "192.0.2.1").enter(file.Link, "x"),
	} {
		if p.StatusCode != http.StatusSeeOther || len(p.Cookies()) != 2 {
			t.Errorf("%s: %s, %v", name, p.Status, p.Cookies())
		}
	}
	expectPage(t, deviceAt(t, s, "192.0.2.1").get(path(t, file.DirectLink), basic("x")...), http.StatusOK, "content")
	if strings.Contains(admin.row("x"), "Protected") {
		t.Error(admin.row("x"))
	}
}

func TestPasswordsWithAnyCharacters(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	for _, password := range []string{
		`:with:colons: "quotes" 'and' \`, "  spaces  around  ", "žluťoučký 日本語 😀", "100%25+&=;#?/<b>&amp;",
	} {
		admin.setDownloadPassword(file.ID, password)
		d := newDevice(t, s.URL)
		expectPage(t, d.get(path(t, file.DirectLink), basic(password)...), http.StatusOK, "content")
		expectAsked(t, d.get(path(t, file.DirectLink), basic(password+" ")...), "Wrong")
		expectRedirect(t, d.enter(file.Link, password), path(t, file.DirectLink))
		expectPage(t, d.get(path(t, file.DirectLink)), http.StatusOK, "content")
	}
}

func TestDirectLinkTakesBasicAuthentication(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.uploadWithPassword("x", filePassword).File
	link := path(t, file.DirectLink)
	etag := admin.get(link).Header.Get("ETag")
	d := deviceAt(t, s, "192.0.2.1")

	for range 3 { // which is no wrong attempt
		expectAsked(t, d.get(link), "Please enter the Download Password.")
		for _, credentials := range []string{"Basic Og==", "Basic", "Basic !", "Basic " + base64.StdEncoding.EncodeToString([]byte("no colon")),
			"Basic " + base64.StdEncoding.EncodeToString([]byte(filePassword+":")), "Bearer " + filePassword, "nonsense"} {
			expectAsked(t, d.get(link, "Authorization", credentials), "Please enter")
		}
	}
	expectAsked(t, d.get(link, basic(wrongPassword)...), "Wrong Download Password.")
	expectAsked(t, d.get(link, append(basic(wrongPassword), "Accept-Language", "hu")...), "Hibás letöltési jelszó.")

	// Nothing about the content comes before the password.
	gone := filepath.Join(s.dataDir, "content", strings.Trim(etag, `"`))
	empty := admin.upload("empty", "").File
	admin.setDownloadPassword(empty.ID, filePassword)
	for _, headers := range [][]string{{"Range", "bytes=0-1"}, {"Range", "bytes=100-"}, {"If-None-Match", etag}, {"If-Match", `"other"`}, nil} {
		expectAsked(t, d.get(link, headers...), "Please enter")
		expectAsked(t, d.get(path(t, empty.DirectLink), headers...), "Please enter")
		if p := d.send(http.MethodHead, link, nil, headers...); p.StatusCode != http.StatusUnauthorized || p.Header.Get("WWW-Authenticate") == "" || p.Header.Get("ETag") != "" {
			t.Errorf("HEAD with %v: %s, %v", headers, p.Status, p.Header)
		}
	}
	if err := os.Rename(gone, gone+"-gone"); err != nil {
		t.Fatal(err)
	}
	expectPage(t, d.get(link), http.StatusNotFound, "Not available") // like a link that never existed
	expectPage(t, d.get(link, basic(filePassword)...), http.StatusNotFound, "Not available")
	if err := os.Rename(gone+"-gone", gone); err != nil {
		t.Fatal(err)
	}
	admin.expectDownloads("x", "0")
	admin.expectDownloads("empty", "0")

	for _, username := range []string{"", "anybody", adminName} {
		credentials := "Basic " + base64.StdEncoding.EncodeToString([]byte(username+":"+filePassword))
		expectPage(t, d.get(link, "Authorization", credentials), http.StatusOK, "content")
	}
	expectPage(t, d.get(link, append(basic(filePassword), "Range", "bytes=3-")...), http.StatusPartialContent, "tent")
	expectPage(t, d.get(link, append(basic(filePassword), "Range", "bytes=100-")...), http.StatusRequestedRangeNotSatisfiable, "")
	expectPage(t, d.get(link, append(basic(filePassword), "If-None-Match", etag)...), http.StatusNotModified, "")
	if p := d.send(http.MethodHead, link, nil, basic(filePassword)...); p.StatusCode != http.StatusOK || p.ContentLength != 7 {
		t.Errorf("HEAD: %s", p.Status)
	}
	expectPage(t, d.get(path(t, empty.DirectLink), basic(filePassword)...), http.StatusOK, "")
	admin.expectDownloads("x", "1")
	admin.expectDownloads("empty", "1")

	// A wrong filename redirects as before.
	expectPage(t, d.get("/d/"+file.ID+"/y"), http.StatusFound, "")
}

// The Owner is not asked. Everybody else is, also an Admin.
func TestWhoIsAskedForThePassword(t *testing.T) {
	s := startService(t)
	admin, eve := signedInDevice(t, s.URL), s.secondUser(t)
	for _, c := range []struct{ owner, other *device }{{admin, eve}, {eve, admin}} {
		file := c.owner.uploadWithPassword("x", filePassword).File
		if p := c.owner.get(path(t, file.Link)); strings.Contains(p.body, passwordField) {
			t.Errorf("the Owner is asked:\n%s", p.body)
		}
		expectPage(t, c.owner.pressButton(file.Link), http.StatusOK, "content")
		expectPage(t, c.owner.get(path(t, file.DirectLink), basic(wrongPassword)...), http.StatusOK, "content")
		c.owner.expectDownloads("x", "0")
		expectPage(t, c.other.get(path(t, file.Link)), http.StatusOK, passwordField)
		expectAsked(t, c.other.get(path(t, file.DirectLink)), "Please enter")
		expectPage(t, c.other.get(path(t, file.DirectLink), basic(filePassword)...), http.StatusOK, "content")
		c.owner.expectDownloads("x", "1")
	}
}

func TestLengthOfDownloadPassword(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.DownloadPasswordMinLength = 4 })
	d := signedInDevice(t, s.URL)
	file := d.upload("x", "content").File
	const message = "The Download Password must have 4 to 128 characters."
	for _, password := range []string{"", "abc", "ééé", "😀😀😀", strings.Repeat("x", 129), strings.Repeat("😀", 129)} {
		p := d.changeDownloadPassword(file.ID, password)
		expectPage(t, p, http.StatusUnprocessableEntity, message)
		if password == "" {
			continue // means none for an Upload
		}
		if strings.Contains(p.body, password) {
			t.Errorf("%q is in the answer:\n%s", password, p.body)
		}
		if state := d.startWith("y", "password", password); state.status != http.StatusUnprocessableEntity || state.Error != message {
			t.Errorf("%q: %+v", password, state)
		}
	}
	d.expectRow("x", "None Downloads: 0")
	if strings.Contains(d.row("x"), "Protected") {
		t.Error("a password that cannot be used has been set")
	}
	expectPage(t, d.api(http.MethodPut, "files/"+file.ID+"/password", newPasswordBody{}, "Accept-Language", "hu"),
		http.StatusUnprocessableEntity, "A letöltési jelszónak 4–128 karakterből kell állnia.")
	for i, password := range []string{"abcd", "😀😀😀😀", strings.Repeat("😀", 128)} {
		d.setDownloadPassword(file.ID, password)
		other := d.uploadWithPassword(strings.Repeat("😀", 250)+fmt.Sprint(i), password).File // the largest form
		for _, link := range []string{file.DirectLink, other.DirectLink} {
			expectPage(t, newDevice(t, s.URL).get(path(t, link), basic(password)...), http.StatusOK, "content")
		}
	}
}

// Another minimum only applies to new passwords.
func TestMinimumIsOnlyForNewPasswords(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir, "DFS_DOWNLOAD_PASSWORD_MIN_LENGTH", "4")
	d := signedInDevice(t, "http://"+env["DFS_LISTEN"])
	expectPage(t, d.ask("session"), http.StatusOK, `"download_password_min_length":4,`)
	file := d.uploadWithPassword("x", "abcd").File
	unfinished := d.startWith("y", "password", "efgh").ID
	discarded := d.startWith("z", "password", "ijkl").ID
	stop()

	env, stop = startServer(t, dir) // the default
	defer stop()
	recipient := newDevice(t, "http://"+env["DFS_LISTEN"])
	expectPage(t, recipient.get(path(t, file.DirectLink), basic("abcd")...), http.StatusOK, "content")
	d2 := signedInDevice(t, recipient.base)
	expectPage(t, d2.changeDownloadPassword(file.ID, "abcdefg"), http.StatusUnprocessableEntity, "8 to 128 characters")
	expectPage(t, recipient.get(path(t, file.DirectLink), basic("abcd")...), http.StatusOK, "content")
	d2.setDownloadPassword(file.ID, "abcdefgh")

	// A window that goes on still sends the one from before.
	state := d2.startWith("y", "password", "efgh", "keep_password", "1", "previous", unfinished)
	if state.ID != unfinished || !state.HasPassword {
		t.Fatalf("the Upload does not go on: %+v", state)
	}
	expectPage(t, recipient.get(path(t, d2.continueUpload(unfinished, 0, "content").File.DirectLink), basic("efgh")...), http.StatusOK, "content")
	d2.discard(discarded)
	if state := d2.startWith("z", "password", "ijkl", "keep_password", "1", "previous", discarded); state.status != http.StatusNotFound || !state.NeedsChoice {
		t.Errorf("an Upload has started without a password, or with one that is too short: %+v", state)
	}
}

func TestPasswordOfAnUploadThatGoesOn(t *testing.T) {
	s := startService(t)
	a := signedInDevice(t, s.URL)
	b := a.anotherWindow()
	expect := func(state uploadState, password string) {
		t.Helper()
		if state.status != http.StatusOK || state.HasPassword != (password != "") || state.File != nil && state.File.HasPassword != (password != "") {
			t.Fatalf("want the password %q: %+v, %+v", password, state, state.File)
		}
		var hash sql.NullString
		db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
		defer db.Close()
		if err := db.QueryRow("SELECT password_hash FROM uploads WHERE id = ?", state.ID).Scan(&hash); err != nil {
			t.Fatal(err)
		}
		// Which one it is only shows once it is a File, so a copy becomes one.
		id := fmt.Sprintf("test%d", time.Now().UnixNano())
		s.damage(t, "INSERT INTO used_ids VALUES (?)", id)
		s.damage(t, "INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at, password_hash) VALUES (?1, ?1, 1, 'x', 0, 0, ?2)", id, hash)
		p := newDevice(t, s.URL).get("/d/"+id+"/x", basic(password)...)
		s.damage(t, "DELETE FROM files WHERE id = ?", id)
		if p.StatusCode != http.StatusNotFound { // there is no content, but that is checked later
			t.Fatalf("the password is not %q: %s", password, p.Status)
		}
	}
	first := []string{"attempt", "1", "password", "first one"}
	started := a.startWith("x", first...)
	expect(started, "first one")
	list := a.unfinished()
	if !strings.Contains(list, "Protected by a Download Password.") {
		t.Errorf("the list does not show it: %s", list)
	}
	expect(a.askUpload(started.ID), "first one")

	expect(b.startWith("x"), "first one") // chosen again with an empty field, or by an old page
	expect(b.startWith("x", "password", "", "expiry_days", "", "max_downloads", "5"), "first one")
	expect(b.startWith("x", "password", "second one"), "second one")
	expect(a.startWith("x", first...), "second one") // the repetition of a request whose answer was lost
	expect(a.startWith("x", "password", "first one", "keep_password", "1", "previous", started.ID), "second one")
	expect(a.startWith("x", "password", "third one", "keep_limits", "1"), "third one")
	state := a.putChunk(started.ID, 0, "con")
	expect(state, "third one")

	last := a.putChunk(started.ID, 3, "tent")
	direct := path(t, last.File.DirectLink)
	expectFile := func(state uploadState, password string) {
		t.Helper()
		if state.File == nil || state.File.ID != last.File.ID || !state.File.HasPassword {
			t.Fatalf("got %+v", state)
		}
		expectPage(t, newDevice(t, s.URL).get(direct, basic(password)...), http.StatusOK, "content")
	}
	expectFile(last, "third one")
	expectFile(a.askUpload(started.ID), "third one")
	// The answer to the last chunk was lost, and then the file is chosen again.
	expectFile(a.startWith("x", "previous", started.ID), "third one")
	expectFile(a.startWith("x", "previous", started.ID, "password", "first one", "keep_password", "1"), "third one")
	again := []string{"previous", started.ID, "attempt", "2", "password", "fourth one"}
	expectFile(a.startWith("x", again...), "fourth one")
	a.setDownloadPassword(last.File.ID, "fifth one")
	expectFile(a.startWith("x", again...), "fifth one")

	if state := a.upload("without", "content"); state.HasPassword || state.File.HasPassword {
		t.Errorf("there is no password: %+v", state)
	}
}

// Somebody has discarded the Upload in another window. Going on starts a new one, which
// must not lose the password without anybody noticing.
func TestDiscardedUploadDoesNotLoseItsPassword(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	id := d.startWith("x", "password", filePassword).ID
	d.discard(id)
	if state := d.startWith("x", "previous", id, "keep_password", "1"); state.status != http.StatusNotFound || !state.NeedsChoice || !strings.Contains(state.Error, "enter a password") {
		t.Fatalf("got %+v", state)
	}
	state := d.startWith("x", "previous", id, "password", filePassword, "keep_password", "1", "keep_limits", "1")
	if state.status != http.StatusOK || state.ID == id || !state.HasPassword {
		t.Fatalf("got %+v", state)
	}
	file := d.continueUpload(state.ID, 0, "content").File
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink), basic(filePassword)...), http.StatusOK, "content")
}

// The same, but the other window has also started it again, without a password.
func TestUploadStartedAgainWithoutItsPassword(t *testing.T) {
	s := startService(t)
	a := signedInDevice(t, s.URL)
	b := a.anotherWindow()
	discarded := a.startWith("x", "password", filePassword).ID
	b.discard(discarded)
	started := b.startWith("x", "attempt", "b", "max_downloads", "5")

	// Window a does not know the password. That changes nothing for b.
	state := a.startWith("x", "previous", discarded, "keep_password", "1", "max_downloads", "9")
	if state.status != http.StatusNotFound || !state.NeedsChoice || !strings.Contains(state.Error, "enter a password") {
		t.Fatalf("got %+v", state)
	}
	if state := b.putChunk(started.ID, 0, "con"); state.status != http.StatusOK || state.HasPassword || state.Limits.MaxDownloads != 5 {
		t.Fatalf("got %+v", state)
	}
	// Repeating a request whose answer was lost relies on nothing.
	if state := b.startWith("x", "attempt", "b", "keep_password", "1"); state.ID != started.ID || state.HasPassword {
		t.Fatalf("got %+v", state)
	}
	if state := b.startWith("x", "attempt", "b", "password", filePassword); state.ID != started.ID || state.HasPassword {
		t.Fatalf("got %+v", state)
	}

	// Now it does.
	state = a.startWith("x", "previous", discarded, "password", filePassword, "keep_password", "1", "keep_limits", "1")
	if state.ID != started.ID || state.Received != 3 || !state.HasPassword || state.Limits.MaxDownloads != 5 {
		t.Fatalf("got %+v", state)
	}
	file := a.continueUpload(state.ID, 3, "content").File
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink), basic(filePassword)...), http.StatusOK, "content")
}

// The Upload has become a File meanwhile, and that has no password any more.
func TestFinishedUploadWithoutItsPassword(t *testing.T) {
	s := startService(t)
	s.stopClock()
	d := signedInDevice(t, s.URL)
	id := d.startWith("x", "attempt", "1", "password", filePassword).ID
	file := d.continueUpload(id, 0, "content").File
	expectDone(t, d.removeDownloadPassword(file.ID))
	for _, form := range [][]string{
		{"keep_password", "1"},
		{"keep_password", "1", "password", "short"},
		{"attempt", "1", "password", filePassword}, // a repetition
		{"attempt", "1", "password", filePassword, "keep_password", "1"},
	} {
		if state := d.startWith("x", append(form, "previous", id)...); state.status != http.StatusOK || state.File == nil || state.File.HasPassword {
			t.Fatalf("%v: %+v", form, state)
		}
	}
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink)), http.StatusOK, "content")

	// Other File Limits must not bring it back without the password either.
	d.setLimits(file.ID, "never", "1")
	s.wait(25 * time.Hour) // the Download Window has ended
	expired := d.startWith("x", "previous", id).File
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink)), http.StatusNotFound, "Not available")
	limits := []string{"previous", id, "expiry_days", "3", "max_downloads", "9", "keep_password", "1"}
	for _, password := range []string{"", "short"} {
		state := d.startWith("x", append(limits, "password", password)...)
		if state.status != http.StatusOK || state.File == nil || *state.File != *expired {
			t.Fatalf("%q: got %+v, want %+v", password, state.File, expired)
		}
		d.expectRow("x", "Expired: ", "at most 1")
		expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink)), http.StatusNotFound, "Not available")
	}

	if state := d.startWith("x", append(limits, "password", filePassword)...); state.File == nil || state.File.ID != file.ID || !state.File.HasPassword || state.File.MaxDownloads != 9 {
		t.Fatalf("got %+v", state)
	}
	expectAsked(t, newDevice(t, s.URL).get(path(t, file.DirectLink)), "Please enter")
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink), basic(filePassword)...), http.StatusOK, "content")
}

func TestSettingDownloadPassword(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	file := d.upload("a <b>.txt", "content").File
	endpoint := "files/" + file.ID
	expectProtected := func(want bool) {
		t.Helper()
		p := d.ask(endpoint)
		expectPage(t, p, http.StatusOK, file.ID)
		if got := strings.Contains(p.body, `"has_password":true`); got != want || strings.Contains(p.body, filePassword) || strings.Contains(p.body, "argon2") {
			t.Errorf("it has a password: %v, want %v, and nothing more\n%s", got, want, p.body)
		}
	}
	recipient := newDevice(t, s.URL)
	expectProtected(false)
	d.setDownloadPassword(file.ID, filePassword)
	expectProtected(true)
	expectAsked(t, recipient.get(path(t, file.DirectLink)), "Please enter")

	d.setDownloadPassword(file.ID, "another one")
	expectAsked(t, recipient.get(path(t, file.DirectLink), basic(filePassword)...), "Wrong")
	expectPage(t, recipient.get(path(t, file.DirectLink), basic("another one")...), http.StatusOK, "content")

	eve := s.secondUser(t)
	for _, p := range []page{eve.ask(endpoint), eve.changeDownloadPassword(file.ID, filePassword), eve.removeDownloadPassword(file.ID),
		d.ask("files/neverWas"), d.changeDownloadPassword("neverWas", filePassword), d.removeDownloadPassword("neverWas")} {
		expectPage(t, p, http.StatusNotFound, "not-available")
	}
	for _, p := range []page{recipient.ask(endpoint), recipient.changeDownloadPassword(file.ID, filePassword), recipient.removeDownloadPassword(file.ID)} {
		expectPage(t, p, http.StatusUnauthorized, "signed-out")
	}
	expectPage(t, d.api(http.MethodDelete, endpoint+"/password", nil, "Origin", "https://evil.example"), http.StatusForbidden, "")
	expectAsked(t, recipient.get(path(t, file.DirectLink)), "Please enter")

	for range 2 { // the second time, there is nothing to remove, which is no error
		expectDone(t, d.removeDownloadPassword(file.ID))
	}
	expectProtected(false)
	expectPage(t, recipient.get(path(t, file.DirectLink)), http.StatusOK, "content")
}

func TestPasswordIsNotStored(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	file := d.uploadWithPassword("x", filePassword).File
	d.startWith("unfinished", "password", "another secret")
	recipient := newDevice(t, s.URL)
	p := recipient.enter(file.Link, filePassword)
	for _, secret := range []string{filePassword, "another secret", p.Cookies()[0].Value} {
		s.expectNotStored(t, secret)
	}
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM (SELECT password_hash FROM files UNION SELECT password_hash FROM uploads)
		WHERE password_hash LIKE '$argon2id$v=19$m=19456,t=2,p=1$%'`).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d of 2 passwords are stored with Argon2id, %v", n, err)
	}
}

func TestFullDiskKeepsPassword(t *testing.T) {
	dir := smallDisk(t)
	s := startServiceIn(t, dir, "", 0)
	d := signedInDevice(t, s.URL)
	file := d.uploadWithPassword("x", filePassword).File
	free := fill(t, dir, 0)
	p := d.changeDownloadPassword(file.ID, "another one")
	expectPage(t, p, http.StatusInsufficientStorage, "disk is full, so the Download Password could not be changed")
	if strings.Contains(p.body, "another one") {
		t.Errorf("the password is in the answer:\n%s", p.body)
	}
	expectRedirect(t, newDevice(t, s.URL).enter(file.Link, filePassword), path(t, file.DirectLink))
	free()
	d.setDownloadPassword(file.ID, "another one")
}

// The File is deleted while its password is being changed.
func TestPasswordOfAFileThatIsJustDeleted(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	file := d.upload("x", "content").File
	var answer <-chan page
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)&_txlock=immediate"))
	defer db.Close()
	tx := must(db.Begin())
	defer tx.Rollback()
	must(tx.Exec("DELETE FROM files WHERE id = ?", file.ID))
	answer = d.sendInBackground(d.apiRequest(http.MethodPut, "files/"+file.ID+"/password", newPasswordBody{filePassword}))
	time.Sleep(500 * time.Millisecond) // whether it waits by now or comes later, the answer is the same
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if p := <-answer; p.Response != nil {
		expectPage(t, p, http.StatusNotFound, "not-available")
	}
}

// proofOf returns the cookies that a browser gets for the right password.
func proofOf(t *testing.T, p page) (proof, recipient *http.Cookie) {
	t.Helper()
	paths := map[string]bool{}
	for _, c := range p.Cookies() {
		paths[c.Name+" "+c.Path] = true
		if strings.HasSuffix(c.Name, "dfs-password") {
			proof = c
		} else {
			recipient = c
		}
	}
	if proof == nil || recipient == nil || len(paths) != 4 {
		t.Fatalf("got the cookies %v", p.Cookies())
	}
	return proof, recipient
}

func TestProofIsProtected(t *testing.T) {
	for _, base := range []string{"", "https://files.example.com"} {
		s := startServiceIn(t, t.TempDir(), base, 0)
		admin := newDevice(t, s.URL)
		token := admin.signIn(adminName, adminPassword).Cookies()[0]
		admin.http.Jar = nil
		admin.http.Transport = withCookie{token.Name + "=" + token.Value}
		file, other := admin.uploadWithPassword("x", filePassword).File, admin.uploadWithPassword("y", filePassword).File

		d := newDevice(t, s.URL)
		d.http.Jar = nil
		p := d.enter(file.Link, filePassword)
		proof, _ := proofOf(t, p)
		paths := map[string]bool{}
		for _, c := range p.Cookies() {
			if c.Name != proof.Name {
				continue
			}
			paths[c.Path] = true
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != (base != "") || c.Domain != "" || c.MaxAge != 48*3600 ||
				strings.HasPrefix(c.Name, "__Secure-") != (base != "") {
				t.Errorf("the cookie is not protected: %s", c.Raw)
			}
		}
		if len(paths) != 2 || !paths["/"+file.ID] || !paths["/d/"+file.ID] || strings.Contains(p.Header.Get("Location"), "?") {
			t.Errorf("the cookies are for %v, %s", paths, p.Header.Get("Location"))
		}

		// It works by itself, but only as it is, and only for this File.
		at, mac, _ := strings.Cut(proof.Value, ".")
		expectPage(t, d.get(path(t, file.DirectLink), "Cookie", proof.Name+"="+proof.Value), http.StatusOK, "content")
		expectAsked(t, d.get(path(t, other.DirectLink), "Cookie", proof.Name+"="+proof.Value), "Please enter")
		later := strconv.FormatInt(must(strconv.ParseInt(at, 10, 64))+1, 10)
		for _, forged := range []string{"", "x", at, at + ".", "." + mac, later + "." + mac, at + "." + strings.Repeat("0", 64), at + "." + mac + "0", "0" + at + "." + mac, "+" + at + "." + mac} {
			expectAsked(t, d.get(path(t, file.DirectLink), "Cookie", proof.Name+"="+forged), "Please enter")
		}
	}
}

func TestProofOutlivesRestart(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir)
	file := signedInDevice(t, "http://"+env["DFS_LISTEN"]).uploadWithPassword("x", filePassword).File
	proof, _ := proofOf(t, newDevice(t, "http://"+env["DFS_LISTEN"]).enter(file.Link, filePassword))
	stop()
	env, stop = startServer(t, dir)
	defer stop()
	expectPage(t, newDevice(t, "http://"+env["DFS_LISTEN"]).get(path(t, file.DirectLink), "Cookie", proof.Name+"="+proof.Value), http.StatusOK, "content")
}

// The proof is good for new Downloads for 24 hours, and after that only for continuing
// what it has started. The clock is the server's.
func TestAgeOfProof(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.uploadWithPassword("x", filePassword).File
	page, direct := path(t, file.Link), path(t, file.DirectLink)
	expectProof := func(d *device, want bool) {
		t.Helper()
		if !want {
			expectAsked(t, d.get(direct, "Range", "bytes=3-"), "Please enter")
			expectPage(t, d.get(page), http.StatusOK, passwordField)
			expectPage(t, d.send(http.MethodPost, page, nil), http.StatusUnauthorized, "Please enter")
			return
		}
		expectPage(t, d.get(direct, "Range", "bytes=3-"), http.StatusPartialContent, "tent")
		if p := d.get(page); strings.Contains(p.body, passwordField) {
			t.Fatalf("the browser is asked:\n%s", p.body)
		}
		expectPage(t, d.pressButton(file.Link), http.StatusOK, "content")
	}
	early, late, idle := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.2"), deviceAt(t, s, "192.0.2.1")
	for _, d := range []*device{early, late, idle} {
		expectRedirect(t, d.enter(file.Link, filePassword), direct)
	}
	expectProof(early, true)
	admin.expectDownloads("x", "1")
	s.wait(24*time.Hour - 2*time.Second)
	expectProof(early, true)
	expectProof(late, true) // the Download starts at the last moment
	admin.expectDownloads("x", "2")

	// At the same address, somebody has an open window, but not this browser.
	expectPage(t, deviceAt(t, s, "192.0.2.1").get(direct, basic(filePassword)...), http.StatusOK, "content")
	admin.expectDownloads("x", "3")
	s.wait(2 * time.Second)
	expectProof(idle, false)
	expectProof(early, false)
	expectProof(late, true)
	expectNoCookieNamed(t, late.send(http.MethodPost, page, nil), "dfs-password")
	s.wait(24*time.Hour - 3*time.Second)
	expectProof(late, true)
	admin.expectDownloads("x", "3") // continuing has not counted
	s.wait(time.Second)
	expectProof(late, false)
	admin.expectDownloads("x", "3")

	// Without the identifier of the Recipient, an old proof is good for nothing.
	expectRedirect(t, late.enter(file.Link, filePassword), direct)
	expectProof(late, true)
	admin.expectDownloads("x", "4")
	proof, _ := proofOf(t, deviceAt(t, s, "192.0.2.2").enter(file.Link, filePassword))
	s.wait(-time.Hour) // it is from the future now
	expectAsked(t, deviceAt(t, s, "192.0.2.2").get(direct, "Cookie", proof.Name+"="+proof.Value), "Please enter")
}

func expectNoCookieNamed(t *testing.T, p page, name string) {
	t.Helper()
	for _, c := range p.Cookies() {
		if c.Name == name {
			t.Errorf("got the cookie %s", c.Raw)
		}
	}
}

// The window of an Expired File is open only for those who have it, and they need the
// password too.
func TestPasswordOfAnExpiredFile(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.uploadWithPassword("x", filePassword).File
	direct := path(t, file.DirectLink)
	byButton, byAddress := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.2")
	expectRedirect(t, byButton.enter(file.Link, filePassword), direct)
	expectPage(t, byButton.get(direct), http.StatusOK, "content")
	expectPage(t, byAddress.get(direct, basic(filePassword)...), http.StatusOK, "content")
	admin.setLimits(file.ID, "never", "2")
	admin.expectRow("x", "Expired:")

	expectPage(t, byButton.get(direct), http.StatusOK, "content")
	expectAsked(t, byAddress.get(direct), "Please enter")
	expectAsked(t, byAddress.get(direct, append(basic(wrongPassword), "Range", "bytes=3-")...), "Wrong")
	expectPage(t, byAddress.get(direct, append(basic(filePassword), "Range", "bytes=3-")...), http.StatusPartialContent, "tent")
	stranger := deviceAt(t, s, "192.0.2.3")
	stranger.expectGone(file.ID, "x")
	expectPage(t, stranger.get(direct, basic(filePassword)...), http.StatusNotFound, "Not available")
	expectPage(t, stranger.enter(file.Link, filePassword), http.StatusNotFound, "Not available")
}

// A new password, even the same again, makes every proof invalid. What is running goes on.
func TestChangedPasswordAppliesToNewRequests(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	content := testContent(maxFileSize)
	state := admin.upload("x", content)
	file := state.File
	direct := path(t, file.DirectLink)
	d := newDevice(t, s.URL)
	running := []*http.Response{slowDownload(t, s.URL+direct)} // from before there was a password
	for _, password := range []string{filePassword, filePassword, "another one"} {
		admin.setDownloadPassword(file.ID, password)
		expectAsked(t, d.get(direct, "Range", "bytes=0-1"), "Please enter")
		expectPage(t, d.get(path(t, file.Link)), http.StatusOK, passwordField)
		expectRedirect(t, d.enter(file.Link, password), direct)
		expectPage(t, d.get(direct, "Range", "bytes=0-1"), http.StatusPartialContent, content[:2])
	}
	expectDone(t, admin.removeDownloadPassword(file.ID))
	expectPage(t, newDevice(t, s.URL).get(direct, "Range", "bytes=0-1"), http.StatusPartialContent, content[:2])
	for _, resp := range running {
		if rest, err := io.ReadAll(resp.Body); err != nil || string(rest) != content[1000:] {
			t.Errorf("a running download got %d bytes, %v", len(rest), err)
		}
	}
	admin.setDownloadPassword(file.ID, "another one") // which it had before
	expectAsked(t, d.get(direct), "Please enter")
}

const waitForDownload = "Too many wrong passwords. Please try again in 15 min."

func TestFiveWrongDownloadPasswordsMakeAnAddressWait(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file, other := admin.uploadWithPassword("x", filePassword).File, admin.uploadWithPassword("y", filePassword).File
	direct := path(t, file.DirectLink)
	d, trusted := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.1")
	expectRedirect(t, trusted.enter(file.Link, filePassword), direct)

	// The page and the Direct Link count together. The right password starts the count again.
	for range 2 {
		for range 2 {
			expectPage(t, d.enter(file.Link, wrongPassword), http.StatusUnauthorized, "Wrong")
			expectAsked(t, d.get(direct, basic(wrongPassword)...), "Wrong")
		}
		expectPage(t, d.get(direct, basic(filePassword)...), http.StatusOK, "content")
	}
	expectPage(t, d.enter(file.Link, wrongPassword), http.StatusUnauthorized, "Wrong")
	expectAsked(t, d.get(direct, basic(wrongPassword)...), "Wrong")
	for range 2 { // larger than any form
		expectPage(t, d.enter(file.Link, strings.Repeat("x", 9000)), http.StatusUnauthorized, "Wrong")
	}
	expectAsked(t, d.send(http.MethodGet, direct, nil, basic(strings.Repeat("x", 200))...), "Wrong") // too long counts as well

	expectWait(t, d.enter(file.Link, strings.Repeat("x", 9000)), 15*time.Minute, waitForDownload)
	for _, password := range []string{filePassword, wrongPassword} {
		expectWait(t, d.enter(file.Link, password), 15*time.Minute, waitForDownload)
		expectWait(t, d.enter(file.Link, password), 15*time.Minute, passwordField)
		p := d.get(direct, basic(password)...)
		expectWait(t, p, 15*time.Minute, waitForDownload)
		if p.Header.Get("WWW-Authenticate") != "" {
			t.Error("a browser would ask at once")
		}
	}
	expectPage(t, d.enter(file.Link, filePassword, "Accept-Language", "hu"), http.StatusTooManyRequests, "Túl sok hibás jelszó.")
	expectPage(t, d.get(path(t, file.Link)), http.StatusOK, passwordField)
	expectAsked(t, d.get(direct), "Please enter")

	// Another File, another address, a browser that has given it before, and signing in.
	expectRedirect(t, d.enter(other.Link, filePassword), path(t, other.DirectLink))
	expectPage(t, deviceAt(t, s, "192.0.2.2").get(direct, basic(filePassword)...), http.StatusOK, "content")
	expectPage(t, trusted.get(direct), http.StatusOK, "content")
	expectPage(t, trusted.pressButton(file.Link), http.StatusOK, "content")
	expectDone(t, d.signIn(adminName, adminPassword))
	expectPage(t, d.get(direct), http.StatusOK, "content") // as the Owner

	d = deviceAt(t, s, "192.0.2.1")
	s.wait(14 * time.Minute)
	expectWait(t, d.enter(file.Link, filePassword), time.Minute, "Please try again in 1 min.")
	s.wait(time.Minute)
	expectRedirect(t, d.enter(file.Link, filePassword), direct)

	// The reverse: failing to sign in does not stop a download.
	d = deviceAt(t, s, "192.0.2.3")
	expectWrongSignIns(t, d, adminName, 5)
	expectWait(t, d.signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	expectRedirect(t, d.enter(file.Link, filePassword), direct)
}

// Attempts at the same time get no more than five answers, whatever they try.
func TestSimultaneousWrongDownloadPasswords(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogRecipientIP = true })
	file := signedInDevice(t, s.URL).uploadWithPassword("x", filePassword).File
	var answers []<-chan page
	for i := range 30 {
		d := deviceAt(t, s, "192.0.2.1")
		if i%2 == 0 {
			answers = append(answers, d.sendInBackground(d.request(http.MethodPost, path(t, file.Link), url.Values{"password": {wrongPassword}})))
		} else {
			answers = append(answers, d.sendInBackground(d.request(http.MethodGet, path(t, file.DirectLink), nil, basic(wrongPassword)...)))
		}
	}
	count := map[int]int{}
	for _, answer := range answers {
		if p := <-answer; p.Response != nil {
			count[p.StatusCode]++
		}
	}
	if count[http.StatusUnauthorized] != 5 || count[http.StatusTooManyRequests] != 25 {
		t.Errorf("got these answers: %v", count)
	}
	if got := log.String(); strings.Count(got, "result=wrong-password") != 5 || strings.Count(got, "result=refused") != 25 || strings.Count(got, "link opened") != 30 {
		t.Errorf("the log is:\n%s", got)
	}
}

// The right password is being checked when others make the address wait. Then the answer
// does not say that it was right.
func TestRightPasswordAfterTheWaitHasBegun(t *testing.T) {
	s := startBehindProxy(t)
	file := signedInDevice(t, s.URL).uploadWithPassword("x", filePassword).File
	refused := false
	for range 10 {
		s.wait(time.Hour)
		var wrong []<-chan page
		for range 12 {
			d := deviceAt(t, s, "192.0.2.1")
			wrong = append(wrong, d.sendInBackground(d.request(http.MethodPost, path(t, file.Link), url.Values{"password": {wrongPassword}})))
		}
		d := deviceAt(t, s, "192.0.2.1")
		right := <-d.sendInBackground(d.request(http.MethodPost, path(t, file.Link), url.Values{"password": {filePassword}}))
		if right.Response != nil && right.StatusCode == http.StatusTooManyRequests {
			expectNoCookie(t, right.Response)
			refused = true
		}
		for _, answer := range wrong {
			<-answer
		}
		if refused {
			return
		}
	}
	t.Error("the right password was never refused")
}

// Recipients can use up the places for their checks, but not those for signing in.
func TestDownloadPasswordChecksAreLimited(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.MaxSignIns = 1 })
	admin := signedInDevice(t, s.URL)
	file := admin.uploadWithPassword("x", filePassword).File
	direct := path(t, file.DirectLink)
	proven := deviceAt(t, s, "192.0.2.1")
	expectRedirect(t, proven.enter(file.Link, filePassword), direct)

	const n = 300
	var answers []<-chan page
	for i := range n {
		d := deviceAt(t, s, fmt.Sprintf("198.51.%d.%d", i/250, i%250))
		if i%2 == 0 {
			answers = append(answers, d.sendInBackground(d.request(http.MethodGet, direct, nil, append(basic(filePassword), "Range", "bytes=0-1")...)))
		} else {
			answers = append(answers, d.sendInBackground(d.request(http.MethodPost, path(t, file.Link), url.Values{"password": {filePassword}})))
		}
	}
	expectDone(t, deviceAt(t, s, "192.0.2.2").signIn(adminName, adminPassword))
	expectPage(t, proven.get(direct), http.StatusOK, "content")
	count := map[int]int{}
	for _, answer := range answers {
		p := <-answer
		if p.Response == nil {
			continue
		}
		count[p.StatusCode]++
		if p.StatusCode == http.StatusServiceUnavailable && (p.Header.Get("Retry-After") != "5" || !strings.Contains(p.body, "Too many passwords are being checked")) {
			t.Fatalf("got %v\n%s", p.Header, p.body)
		}
	}
	good := count[http.StatusPartialContent] + count[http.StatusSeeOther]
	if good < 50 || count[http.StatusServiceUnavailable] == 0 || good+count[http.StatusServiceUnavailable] != n {
		t.Errorf("got these answers: %v", count)
	}
	expectPage(t, deviceAt(t, s, "192.0.2.3").get(direct, basic(filePassword)...), http.StatusOK, "content") // the places are free again
	if got := log.String(); got != "" {
		t.Errorf("the log is:\n%s", got)
	}
}

func TestDownloadPasswordsAreLogged(t *testing.T) {
	for _, isLogged := range []bool{false, true} {
		t.Run(fmt.Sprintf("addresses %v", isLogged), func(t *testing.T) {
			var log logBuffer
			s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogRecipientIP = isLogged })
			admin := signedInDevice(t, s.URL)
			file := admin.uploadWithPassword("x", "first secret").File
			admin.startWith("y", "password", "s3cret!")
			admin.changeDownloadPassword(file.ID, "s3cret?")
			admin.setDownloadPassword(file.ID, filePassword)
			d := deviceAt(t, s, recipientAddress)
			page, direct := path(t, file.Link), path(t, file.DirectLink)
			var want []string
			expectLine := func(link, result string) {
				t.Helper()
				if isLogged {
					want = append(want, `msg="link opened" address=192.0.2.77 link=`+strings.TrimSuffix(link, "/x")+" result="+result)
				}
				var got []string
				for line := range strings.Lines(log.String()) {
					if _, rest, ok := strings.Cut(line, " level=INFO "); ok {
						got = append(got, strings.TrimSuffix(rest, "\n"))
					}
				}
				if strings.Join(got, "\n") != strings.Join(want, "\n") {
					t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
				}
			}
			d.get(page)
			expectLine(page, "found")
			d.get(direct)
			expectLine(direct, "found")
			for _, password := range []string{wrongPassword, strings.Repeat("x", 9000)} {
				d.enter(file.Link, password)
				expectLine(page, "wrong-password")
				d.get(direct, "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("my username:"+wrongPassword)))
				expectLine(direct, "wrong-password")
			}
			d.enter(file.Link, strings.Repeat("x", 9000))
			expectLine(page, "wrong-password")
			d.enter(file.Link, strings.Repeat("x", 9000))
			expectLine(page, "refused")
			d.enter(file.Link, filePassword)
			expectLine(page, "refused")
			d.get(direct, basic(filePassword)...)
			expectLine(direct, "refused")
			s.wait(15 * time.Minute)
			d.enter(file.Link, filePassword)
			expectLine(page, "found")
			d.get(direct)
			expectLine(direct, "found")
			d.get("/d/" + file.ID + "/wrong")
			expectLine(direct, "found")

			// Errors have no secrets either.
			s.damage(t, "CREATE TRIGGER fail BEFORE UPDATE ON files BEGIN SELECT raise(ABORT, 'broken'); END")
			expectPage(t, admin.changeDownloadPassword(file.ID, "last secret"), http.StatusInternalServerError, "")
			s.damage(t, "DROP TRIGGER fail")
			s.damage(t, "UPDATE files SET password_hash = '$argon2id$damaged'")
			e := deviceAt(t, s, recipientAddress)
			expectPage(t, e.get(direct, basic(filePassword)...), http.StatusInternalServerError, "")
			expectPage(t, e.enter(file.Link, filePassword), http.StatusInternalServerError, "")
			s.damage(t, "ALTER TABLE files RENAME TO gone")
			expectPage(t, e.enter(file.Link, filePassword), http.StatusInternalServerError, "")
			got := log.String()
			if strings.Count(got, "request failed") != 4 {
				t.Errorf("the log is:\n%s", got)
			}
			for _, secret := range []string{filePassword, wrongPassword, url.QueryEscape(filePassword), basic(filePassword)[1], basic(wrongPassword)[1],
				"secret", "s3cret", "my username", "Basic", "argon2id", "Authorization"} {
				if strings.Contains(got, secret) {
					t.Errorf("%q is in the log:\n%s", secret, got)
				}
			}
			if !isLogged {
				expectNoAddress(t, got)
			}
		})
	}
}

// Files and Uploads from before migration 6 have no Download Password.
func TestDataFromBeforePasswords(t *testing.T) {
	dir := t.TempDir()
	var script strings.Builder
	for _, name := range []string{"0001_users", "0002_files", "0003_resume_uploads", "0004_upload_attempts", "0005_file_limits"} {
		script.Write(must(os.ReadFile("../../internal/store/migrations/" + name + ".sql")))
	}
	hash := sha256.New()
	io.WriteString(hash, "con")
	fmt.Fprintf(&script, `PRAGMA user_version = 5;
		INSERT INTO users VALUES (1, 'old', 0, 'x');
		INSERT INTO used_ids VALUES ('AAAAAAAA');
		INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at, max_downloads, downloads) VALUES ('AAAAAAAA', 'FILE', 1, 'x', 7, 0, 9, 3);
		INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at, max_downloads)
			VALUES ('UPLOAD', 1, 'half', 7, 0, 'CLAIM', 3, x'%x', unixepoch(), 5);`, must(hash.(encoding.BinaryMarshaler).MarshalBinary()))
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
	env, stop := startServer(t, dir)
	defer stop()
	d, recipient := newDevice(t, "http://"+env["DFS_LISTEN"]), newDevice(t, "http://"+env["DFS_LISTEN"])
	expectDone(t, d.signIn("old", adminPassword))
	expectPage(t, recipient.get("/d/AAAAAAAA/x"), http.StatusOK, "content")
	d.expectRow("x", "at most 9", "Downloads: 4")
	d.setDownloadPassword("AAAAAAAA", filePassword)
	expectAsked(t, recipient.get("/d/AAAAAAAA/x"), "Please enter")
	d.claims["UPLOAD"] = "CLAIM"
	half := d.continueUpload("UPLOAD", 3, "content")
	expectPage(t, recipient.get(path(t, half.File.DirectLink)), http.StatusOK, "content")
	d.expectRow("half", "at most 5")
}

func TestTextsForPasswords(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	for path, texts := range map[string][][2]string{
		"/-/users/2/files": {
			{"can download the File, unless it has expired.", "van hivatkozása hozzá, kivéve, ha lejárt."},
			{"There is no Download Password.", "Nincs letöltési jelszó."},
			{"Remove Download Password", "Letöltési jelszó eltávolítása"},
			{"It does not encrypt the File.", "Nem titkosítja a fájlt."},
			{"Generate password", "Jelszó előállítása"},
			{`data-error="The Download Password must have %d to 128 characters."`, `data-error="A letöltési jelszónak %d–128 karakterből kell állnia."`},
		},
		"/-/": {
			{`data-has-password="Protected by a Download Password."`, `data-has-password="Letöltési jelszó védi."`},
			{`data-error="The Download Password must have %d to 128 characters."`, `data-error="A letöltési jelszónak %d–128 karakterből kell állnia."`},
			{"It does not encrypt the File.", "Nem titkosítja a fájlt."},
			{"The Download Password has been saved.", "A letöltési jelszót mentettük."},
			{"The Download Password has been removed.", "A letöltési jelszót eltávolítottuk."},
		},
	} {
		for _, text := range texts {
			expectPage(t, d.get(path), http.StatusOK, text[0])
			expectPage(t, d.get(path, "Accept-Language", "hu"), http.StatusOK, text[1])
		}
	}
}
