package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// userPassword is the initial password of the Users that tests create.
const userPassword = "an initial password"

// createUser asks for a new User. The role is "User" or "Admin".
func (d *device) createUser(username, password, role string) page {
	d.t.Helper()
	return d.api(http.MethodPost, "users", newUserBody{username, password, role == "Admin"})
}

// addUser creates a User or an Admin and signs them in. The path is that of
// their endpoint.
func (d *device) addUser(username, role string) (user *device, path string) {
	d.t.Helper()
	expectCreated(d.t, d.createUser(username, userPassword, role))
	user = newDevice(d.t, d.base)
	expectDone(d.t, user.signIn(username, userPassword))
	return user, "users/" + user.userID()
}

// userRow is what the list of Users says about somebody.
func (d *device) userRow(username string) string {
	d.t.Helper()
	var list struct{ Users []listedUser }
	decode(d.t, d.ask("users"), &list)
	for _, u := range list.Users {
		if u.Username == username {
			return u.String()
		}
	}
	return ""
}

func (d *device) expectUserRow(username, want string) {
	d.t.Helper()
	if got := d.userRow(username); got != username+" "+want {
		d.t.Fatalf("the list says %q about %s, want %q", got, username, want)
	}
}

// userChanges is what the buttons on the page of a User send.
var userChanges = map[string]string{
	"disable":    `{"is_disabled": true}`,
	"enable":     `{"is_disabled": false}`,
	"make-admin": `{"is_admin": true}`,
	"make-user":  `{"is_admin": false}`,
}

// act presses one of them.
func (d *device) act(path, action string) page {
	d.t.Helper()
	return d.api(http.MethodPatch, path, userChanges[action])
}

func (d *device) disable(path string) {
	d.t.Helper()
	expectDone(d.t, d.act(path, "disable"))
}

func (d *device) enable(path string) {
	d.t.Helper()
	expectDone(d.t, d.act(path, "enable"))
}

// namedPage is an answer in a list of several.
type namedPage struct {
	name string
	page
}

func (d *device) deleteUser(path, files string) page {
	d.t.Helper()
	return d.api(http.MethodDelete, path+"?files="+files, nil)
}

func (d *device) deleteFile(id string, headers ...string) page {
	d.t.Helper()
	return d.api(http.MethodDelete, "files/"+id, nil, headers...)
}

// expectIntact expects that no row refers to one that does not exist.
func expectIntact(t *testing.T, dataDir string) {
	t.Helper()
	db := must(sql.Open("sqlite", filepath.Join(dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	rows := must(db.Query("PRAGMA foreign_key_check"))
	defer rows.Close()
	if rows.Next() || rows.Err() != nil {
		t.Errorf("a foreign key is broken, %v", rows.Err())
	}
}

const isDisabled = "This account is disabled."

func TestCreateUsers(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	expectPage(t, admin.ask("session"), http.StatusOK, `"is_admin":true`) // so there is a link to the Users

	eve, _ := admin.addUser("Eve", "User") // nobody forces her to change the password
	expectPage(t, eve.ask("session"), http.StatusOK, `"username":"Eve","is_admin":false`)
	bob, _ := admin.addUser("bob", "Admin")
	expectPage(t, bob.ask("users"), http.StatusOK, "Eve")
	admin.expectUserRow("bob", "Admin Active Files: 0 (0 B) Unfinished uploads: 0 (0 B)")
	admin.expectUserRow(adminName, "Admin Active Files: 0 (0 B) Unfinished uploads: 0 (0 B)")
	admin.expectUserRow("Eve", "User Active Files: 0 (0 B) Unfinished uploads: 0 (0 B)")

	for name, c := range map[string]struct{ username, password, en, hu string }{
		"taken":          {"Eve", userPassword, "There already is a User", "már létezik"},
		"in other case":  {"eVE", userPassword, "There already is a User", "már létezik"},
		"no username":    {"", userPassword, "This username cannot be used.", "nem használható"},
		"two words":      {"two words", userPassword, "This username cannot be used.", "nem használható"},
		"accents":        {"zoë", userPassword, "This username cannot be used.", "nem használható"},
		"long username":  {strings.Repeat("x", 65), userPassword, "This username cannot be used.", "nem használható"},
		"short password": {"new", "11 letters!", "12 to 128 characters", "12–128 karakterből"},
		"no password":    {"new", "", "12 to 128 characters", "12–128 karakterből"},
		"long password":  {"new", strings.Repeat("x", 129), "12 to 128 characters", "12–128 karakterből"},
		"endless":        {"new", strings.Repeat("x", 1<<20), "12 to 128 characters", "12–128 karakterből"},
		"markup":         {`"><script>`, userPassword, "This username cannot be used.", "nem használható"},
	} {
		for lang, want := range map[string]string{"en": c.en, "hu": c.hu} {
			p := admin.api(http.MethodPost, "users", newUserBody{c.username, c.password, true}, "Accept-Language", lang)
			if p.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(p.body, want) {
				t.Errorf("%s: %s, want %q in:\n%s", name, p.Status, want, p.body)
			}
			if c.password != "" && strings.Contains(p.body, c.password) {
				t.Errorf("%s: the password is in the answer", name)
			}
		}
	}
	if n := s.count(t, "users"); n != 3 {
		t.Errorf("there are %d Users", n)
	}
	longest := strings.Repeat("😀", 128)
	name := strings.Repeat("x", 60) + ".-_@"
	expectCreated(t, admin.createUser(name, longest, "User"))
	expectDone(t, newDevice(t, s.URL).signIn(name, longest))
	s.expectNotStored(t, userPassword)
}

func TestListOfUsersCountsWhatTheyHave(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	admin.upload("mine", "x")
	eve.upload("a", "hello")
	eve.upload("b", strings.Repeat("x", 2043))
	eve.startHalf(s.dataDir, "secret plans")
	eve.startUpload("other", 1014)
	want := "Files: 2 (2 KB) Unfinished uploads: 2 (1 KB)"
	admin.expectUserRow("eve", "User Active "+want)
	admin.expectUserRow(adminName, "Admin Active Files: 1 (1 B) Unfinished uploads: 0 (0 B)")
	var one listedUser
	decode(t, admin.ask(page), &one)
	if got := one.String(); got != "eve User Active "+want {
		t.Errorf("alone: %s", got)
	}
	// Unfinished Uploads are counted, but not shown.
	for _, path := range []string{"files", "uploads", "users", page, page + "/files"} {
		if p := admin.ask(path); p.StatusCode != http.StatusOK || strings.Contains(p.body, "secret plans") {
			t.Errorf("%s shows an unfinished Upload", path)
		}
	}
}

// userRequests are all requests about Users, with something to change. The first path is the
// list. In the path of a DELETE is the number of Files.
func userRequests(user string) []request {
	return []request{
		{"GET", "users", nil},
		{"POST", "users", newUserBody{"new", userPassword, false}},
		{"GET", user, nil},
		{"PATCH", user, `{"is_disabled": true}`},
		{"PATCH", user, `{"is_admin": true}`},
		{"DELETE", user + "?files=0", nil},
		{"GET", user + "/files", nil},
		{"PUT", user + "/password", newPasswordBody{"another long password"}},
		{"PUT", user + "/limits", userLimitsBody{"1GB", "1MB", 3}},
	}
}

func TestWhoMaySeeUsers(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	_, target := admin.addUser("target", "User")
	ordinary, _ := admin.addUser("ordinary", "User")
	disabled, disabledPath := admin.addUser("disabled", "User")
	admin.disable(disabledPath)
	disabledAdmin, path := admin.addUser("disabled-admin", "Admin")
	admin.disable(path)
	demoted, path := admin.addUser("demoted", "Admin")
	expectPage(t, demoted.ask("users"), http.StatusOK, "target")
	expectDone(t, admin.act(path, "make-user"))
	deleted, path := admin.addUser("deleted", "Admin")
	expectDone(t, admin.deleteUser(path, "0"))

	before := admin.ask("users").body
	for _, r := range userRequests(target) {
		for name, d := range map[string]*device{"signed out": newDevice(t, s.URL), "disabled": disabled, "disabled Admin": disabledAdmin, "deleted Admin": deleted} {
			if p := d.api(r.method, r.path, r.body); p.StatusCode != http.StatusUnauthorized || !strings.Contains(p.body, "signed-out") {
				t.Errorf("%s, %v: %s\n%s", name, r, p.Status, p.body)
			}
		}
		// For ordinary Users, it is as if there were no such endpoint, whatever they send.
		for name, d := range map[string]*device{"ordinary User": ordinary, "demoted Admin": demoted} {
			for _, user := range []string{d.userID(), "", admin.userID()} {
				path := r.path + "&user=" + user
				if !strings.Contains(r.path, "?") {
					path = r.path + "?user=" + user
				}
				expectSameAnswer(t, name, d.api(r.method, path, r.body), d.api(r.method, "no-such-endpoint", r.body))
			}
			expectSameAnswer(t, name, d.api(r.method, r.path, "nonsense"), d.api(r.method, "no-such-endpoint", r.body))
		}
		if r.method != http.MethodGet {
			for _, header := range [][]string{{"Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"}, {"Origin", "null"}} {
				expectPage(t, admin.api(r.method, r.path, r.body, header...), http.StatusForbidden, "another site")
			}
		} else {
			expectPage(t, admin.ask(r.path), http.StatusOK, "")
		}
	}
	for _, path := range []string{"users/new", "users/", "users/99999", "users/-1", "users/x", "users/99999999999999999999", target + "/no-such"} {
		for _, r := range userRequests(path)[2:] {
			expectSameAnswer(t, path, admin.api(r.method, r.path, r.body), admin.api(r.method, "no-such-endpoint", nil))
		}
	}
	if after := admin.ask("users").body; after != before {
		t.Errorf("something has changed:\n%s\n%s", before, after)
	}
	expectDone(t, newDevice(t, s.URL).signIn("target", userPassword))
	expectPage(t, demoted.ask("session"), http.StatusOK, `"username":"demoted","is_admin":false`) // still signed in

	for _, body := range []string{"", "{}", "null", `{"action": "disable"}`, `{"is_admin": "true"}`, `{"is_admin": null}`,
		`{"is_admin": true, "is_disabled": true}`, `{"x": "` + strings.Repeat("x", 1<<20) + `"}`} {
		expectProblem(t, admin.api(http.MethodPatch, target, body), http.StatusBadRequest, "bad-request")
	}
	if after := admin.ask("users").body; after != before {
		t.Errorf("something has changed:\n%s\n%s", before, after)
	}
}

func TestAdminManagesFilesOfOthers(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	bob, _ := admin.addUser("bob", "User")
	mine, big, small := admin.upload("mine", "x"), eve.upload("big", "content"), eve.upload("small", "abc")
	list := page + "/files"

	p := admin.ask(list)
	expectPage(t, p, http.StatusOK, `"sort":"-date","used":10,`)
	for _, want := range []string{`"owner_id":` + eve.userID(), big.File.Link, small.File.DirectLink} {
		if !strings.Contains(p.body, want) {
			t.Errorf("%q is not in:\n%s", want, p.body)
		}
	}
	if strings.Contains(p.body, `"mine"`) {
		t.Errorf("the answer shows more than her Files:\n%s", p.body)
	}
	for sort, isBigFirst := range map[string]bool{"size": false, "-size": true, "date": true, "-date": false, "nonsense": false} {
		body := admin.ask(list + "?sort=" + sort).body
		if got := strings.Index(body, big.File.Link) < strings.Index(body, small.File.Link); got != isBigFirst {
			t.Errorf("sorted by %s, the big one is first: %v", sort, got)
		}
	}
	if own := admin.files().Files; len(own) != 1 || own[0].Name != "mine" {
		t.Errorf("their own list has not only their own Files: %+v", own)
	}

	// The page of the File leads back to that list, which it knows from the Owner.
	file := "files/" + big.File.ID
	expectPage(t, admin.ask(file), http.StatusOK, `"owner_id":`+eve.userID()+`,"name":"big"`)
	expectDone(t, admin.changeLimits(big.File.ID, "3", "5"))
	eve.expectRow("big", "at most 5", "Expires:")
	expectDone(t, admin.changeDownloadPassword(big.File.ID, filePassword))
	expectAsked(t, bob.get(path(t, big.File.DirectLink)), "")
	expectDone(t, admin.removeDownloadPassword(big.File.ID))
	expectPage(t, admin.changeDownloadPassword(big.File.ID, "short"), http.StatusUnprocessableEntity, "8 to 128")
	expectPage(t, admin.changeLimits(big.File.ID, "x", ""), http.StatusUnprocessableEntity, "whole number")

	// Another User can do nothing of that.
	for _, p := range []namedPage{
		{"File", bob.ask(file)}, {"no password", bob.removeDownloadPassword(big.File.ID)},
		{"new limits", bob.changeLimits(big.File.ID, "never", "")}, {"new password", bob.changeDownloadPassword(big.File.ID, filePassword)},
		{"deletion", bob.deleteFile(big.File.ID)}, {"deletion of an Admin's", bob.deleteFile(mine.File.ID)},
	} {
		if p.StatusCode != http.StatusNotFound {
			t.Errorf("%s: another User got %s", p.name, p.Status)
		}
	}
	eve.expectRow("big", "at most 5")

	expectDone(t, admin.deleteFile(big.File.ID))
	if s.onDisk(big.ID) {
		t.Error("the content is still on disk")
	}
	bob.expectGone(big.File.ID, "big")
	expectPage(t, admin.deleteFile(big.File.ID), http.StatusNotFound, "not-available")
	expectDone(t, admin.deleteFile(small.File.ID))
	expectPage(t, admin.ask(list), http.StatusOK, `"files":[],`)
	expectDone(t, admin.changeLimits(mine.File.ID, "never", ""))
	expectDone(t, admin.deleteFile(mine.File.ID))
}

// To download a File of somebody else, an Admin is a Recipient like others.
func TestAdminIsRecipientOfOthers(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	file := eve.uploadWithPassword("x", filePassword).File
	link, direct := path(t, file.Link), path(t, file.DirectLink)
	expectPage(t, admin.get(link), http.StatusOK, passwordField)
	expectAsked(t, admin.get(direct), "Please enter")
	eve.setLimits(file.ID, "never", "1")
	expectPage(t, admin.get(direct, basic(filePassword)...), http.StatusOK, "content")
	eve.expectDownloads("x", "1")
	eve.expectRow("x", "Expired:")
	s.wait(25 * time.Hour) // the Download Window has ended
	expectPage(t, admin.get(link), http.StatusNotFound, "Not available")
	expectPage(t, admin.get(direct, basic(filePassword)...), http.StatusNotFound, "Not available")
	expectPage(t, eve.get(direct), http.StatusOK, "content")
	eve.expectDownloads("x", "1")

	// But they can revive it.
	expectPage(t, admin.ask(page+"/files"), http.StatusOK, "expired_at")
	expectDone(t, admin.changeLimits(file.ID, "never", ""))
	expectPage(t, admin.get(direct, basic(filePassword)...), http.StatusOK, "content")
}

func TestAdminDoesNotTouchUploadsOfOthers(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, _ := admin.addUser("eve", "User")
	id := eve.startHalf(s.dataDir, "x")
	admin.claims[id] = eve.claims[id]
	for name, state := range map[string]uploadState{"ask": admin.askUpload(id), "chunk": admin.putChunk(id, 5, "world"), "discard": admin.discard(id)} {
		if state.status != http.StatusNotFound || state.File != nil {
			t.Errorf("%s: %+v", name, state)
		}
	}
	// Not even with a page that was made for her.
	admin.user = eve.user
	if state := admin.discard(id); state.status != http.StatusPreconditionFailed {
		t.Errorf("discard as somebody else: %+v", state)
	}
	eve.expectHalf(s.dataDir, id)
	eve.expectContent(eve.continueUpload(id, 5, "helloworld"), "helloworld")
}

func TestNoAdminChangesThemselves(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	admin.addUser("bob", "Admin") // so it is not about the last Admin
	page := "users/" + admin.userID()
	expectPage(t, admin.ask(page), http.StatusOK, adminName)
	for _, action := range []string{"disable", "enable", "make-user", "make-admin"} {
		expectPage(t, admin.act(page, action), http.StatusForbidden, "You cannot disable or delete yourself")
	}
	expectPage(t, admin.deleteUser(page, "0"), http.StatusForbidden, "yourself")
	expectPage(t, admin.api(http.MethodPut, page+"/password", newPasswordBody{userPassword}, "Accept-Language", "hu"), http.StatusForbidden, "Saját magát nem")
	expectProblem(t, admin.api(http.MethodPut, page+"/limits", userLimitsBody{"1GB", "", ""}), http.StatusForbidden, "not-oneself")
	expectPage(t, admin.ask(page), http.StatusOK, `"limits":{}`)
	admin.expectUserRow(adminName, "Admin Active Files: 0 (0 B) Unfinished uploads: 0 (0 B)")
	expectDone(t, newDevice(t, s.URL).signIn(adminName, adminPassword))
}

func TestRoles(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	expectPage(t, admin.ask(page), http.StatusOK, `"is_admin":false`)
	for range 2 { // twice is the same as once
		expectDone(t, admin.act(page, "make-admin"))
	}
	expectPage(t, admin.ask(page), http.StatusOK, `"is_admin":true`)
	expectPage(t, eve.ask("users"), http.StatusOK, adminName) // without signing in again

	// Now she can do it to the first one, but still not to herself.
	first := "users/" + admin.userID()
	for range 2 {
		expectDone(t, eve.act(first, "make-user"))
	}
	expectPage(t, admin.ask("users"), http.StatusNotFound, "not-available")
	expectPage(t, admin.act(page, "make-user"), http.StatusNotFound, "not-available")
	expectPage(t, eve.act(page, "make-user"), http.StatusForbidden, "yourself")
	expectSignedIn(t, admin)
	expectPage(t, admin.ask("session"), http.StatusOK, `"is_admin":false`)
}

func TestAdminSetsPassword(t *testing.T) {
	const newPassword = "příliš žluťoučký kůň"
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, path := admin.addUser("eve", "User")
	elsewhere := newDevice(t, s.URL)
	expectDone(t, elsewhere.signIn("eve", userPassword))
	set := func(password string, headers ...string) page {
		t.Helper()
		return admin.api(http.MethodPut, path+"/password", newPasswordBody{password}, headers...)
	}
	for _, bad := range []string{"11 letters!", "", strings.Repeat("x", 129), strings.Repeat("x", 1<<20)} {
		p := set(bad)
		expectPage(t, p, http.StatusUnprocessableEntity, "12 to 128 characters")
		if bad != "" && strings.Contains(p.body, bad) {
			t.Error("the password is in the answer")
		}
		expectPage(t, set(bad, "Accept-Language", "hu"), http.StatusUnprocessableEntity, "12–128 karakterből")
	}
	expectPage(t, eve.ask("session"), http.StatusOK, "eve")

	expectDone(t, set(newPassword))
	expectSignedOut(t, eve)
	expectSignedOut(t, elsewhere)
	expectSignedIn(t, admin)
	expectPage(t, eve.signIn("eve", userPassword), http.StatusUnauthorized, "Wrong")
	expectDone(t, eve.signIn("eve", newPassword))
	expectDone(t, eve.changePassword(newPassword, userPassword, userPassword))

	// A new password enables nobody, neither on the page nor with the command.
	admin.disable(path)
	expectDone(t, set(newPassword))
	expectPage(t, eve.signIn("eve", newPassword), http.StatusForbidden, isDisabled)
	stdout, stderr, err := command(s.dataDir, userPassword, "reset-password", "eve")
	if err != nil || !strings.Contains(stdout, "still disabled") {
		t.Fatalf("%q, %q, %v", stdout, stderr, err)
	}
	expectPage(t, eve.signIn("eve", userPassword), http.StatusForbidden, isDisabled)
	admin.enable(path)
	expectDone(t, eve.signIn("eve", userPassword))
}

func TestDisabledUser(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	elsewhere := newDevice(t, s.URL)
	expectDone(t, elsewhere.signIn("eve", userPassword))
	content := strings.Repeat("x", maxFileSize)
	big := eve.upload("big", content)
	file := eve.uploadWithPassword("x", filePassword).File
	half := eve.startHalf(s.dataDir, "half")
	recipient := newDevice(t, s.URL)
	expectRedirect(t, recipient.enter(file.Link, filePassword), path(t, file.DirectLink))
	expectPage(t, recipient.get(path(t, file.DirectLink)), http.StatusOK, "content")
	eve.setLimits(file.ID, "never", "1")
	running := slowDownload(t, s.URL+path(t, big.File.DirectLink))

	for range 2 {
		admin.disable(page)
	}
	admin.expectUserRow("eve", "User Disabled Files: 2 (8 MB) Unfinished uploads: 1 (10 B)")
	expectSignedOut(t, eve)
	expectSignedOut(t, elsewhere)
	if state := eve.askUpload(half); state.status != http.StatusUnauthorized {
		t.Errorf("the Upload: %+v", state)
	}
	for lang, want := range map[string]string{"en": isDisabled, "hu": "Ez a fiók le van tiltva."} {
		p := eve.api(http.MethodPost, "session", signInBody{"EVE", userPassword}, "Accept-Language", lang)
		expectPage(t, p, http.StatusForbidden, want)
		if p.Header.Get("Set-Cookie") != "" || strings.Contains(p.body, "EVE") {
			t.Errorf("got %v\n%s", p.Header, p.body)
		}
	}
	// Without the right password, nothing says that she is disabled, or exists.
	wrong, unknown := eve.signIn("eve", "wrong password"), eve.signIn("nobody", "wrong password")
	expectPage(t, wrong, http.StatusUnauthorized, "Wrong username or password.")
	if strings.Replace(unknown.body, "nobody", "eve", 1) != wrong.body {
		t.Errorf("the answer reveals something:\n%s\n%s", wrong.body, unknown.body)
	}

	// Links, windows and running downloads go on.
	if n, err := io.Copy(io.Discard, running.Body); err != nil || n != maxFileSize-1000 {
		t.Errorf("the download ended after %d bytes: %v", n, err)
	}
	newDevice(t, s.URL).expectContent(big, content)
	expectPage(t, recipient.get(path(t, file.DirectLink)), http.StatusOK, "content")

	// What has arrived stays, and can go on.
	s.wait(23 * time.Hour)
	s.RemoveAbandonedUploads()
	admin.enable(page)
	expectSignedOut(t, eve) // the old sign-ins do not come back
	expectDone(t, eve.signIn("eve", userPassword))
	eve.expectHalf(s.dataDir, half)
	eve.expectContent(eve.continueUpload(half, 5, "helloworld"), "helloworld")

	// But not longer than others.
	late := eve.startHalf(s.dataDir, "late")
	admin.disable(page)
	s.wait(25 * time.Hour)
	s.RemoveAbandonedUploads()
	if s.onDisk(late) || s.count(t, "uploads") != 0 {
		t.Error("the abandoned Upload is still there")
	}
}

// Whether somebody is disabled makes no difference for wrong passwords.
func TestWrongPasswordsOfDisabledUser(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
	admin := signedInDevice(t, s.URL)
	_, page := admin.addUser("eve", "User")
	admin.disable(page)
	d := deviceAt(t, s, "192.0.2.1")
	expectWrongSignIns(t, d, "Eve", 4)
	expectPage(t, d.signIn("Eve", userPassword), http.StatusForbidden, isDisabled) // starts the count again, as for others
	expectWrongSignIns(t, d, "Eve", 5)
	expectWait(t, d.signIn("Eve", userPassword), 15*time.Minute, waitForSignIn)

	var got []string
	for _, line := range signInLines(&log) {
		if rest, ok := strings.CutPrefix(line, `msg="sign-in attempt" address=192.0.2.1 result=`); ok {
			got = append(got, rest)
		}
	}
	want := slices.Concat(slices.Repeat([]string{"wrong-password"}, 4), []string{"disabled user=eve"},
		slices.Repeat([]string{"wrong-password"}, 5), []string{"refused"})
	if !slices.Equal(got, want) {
		t.Errorf("the log is %q", got)
	}
}

func TestPasswordsOfUsersAreNotLogged(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP, cfg.LogRecipientIP = true, true })
	admin := signedInDevice(t, s.URL)
	_, page := admin.addUser("eve", "User")
	s.damage(t, "CREATE TRIGGER fail BEFORE UPDATE ON users BEGIN SELECT raise(ABORT, 'broken'); END")
	expectPage(t, admin.api(http.MethodPut, page+"/password", newPasswordBody{"another long password"}), http.StatusInternalServerError, "")
	expectPage(t, admin.act(page, "disable"), http.StatusInternalServerError, "")
	s.damage(t, "DROP TRIGGER fail")
	expectDone(t, newDevice(t, s.URL).signIn("eve", userPassword))
	if got := log.String(); !strings.Contains(got, "broken") || strings.Contains(got, "another") || strings.Contains(got, userPassword) {
		t.Errorf("the log is:\n%s", got)
	}
}

func TestDeleteUser(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	oldID := eve.userID()
	kept := admin.upload("kept", "kept")
	content := strings.Repeat("x", maxFileSize)
	big := eve.upload("big", content)
	small := eve.uploadWithPassword("small", filePassword)
	half := eve.startUpload("half", 2*chunkSize).ID
	eve.tryToStart("ATTEMPT", "", "other", 100)
	running := []*http.Response{slowDownload(t, s.URL+path(t, big.File.DirectLink)), slowDownload(t, s.URL+path(t, big.File.DirectLink))}
	chunk := eve.sendHalfChunk(half, chunkSize)
	waitFor(t, "the chunk to arrive", func() bool { return s.onDisk(half) })

	expectPage(t, admin.ask(page), http.StatusOK, `"files":2,"files_size":8388615,"uploads":2,"reserved_size":2097252`)
	// With another number, or none, nothing happens.
	for _, files := range []string{"1", "3", "", "x", "-1"} {
		expectPage(t, admin.deleteUser(page, files), http.StatusConflict, "The number of Files has changed meanwhile")
	}
	expectPage(t, admin.api(http.MethodDelete, page, nil), http.StatusConflict, "delete-user-files-changed")
	eve.expectContent(small, "content")

	expectDone(t, admin.deleteUser(page, "2"))
	for _, download := range running {
		start := time.Now()
		if n, err := io.Copy(io.Discard, download.Body); err == nil || n > maxFileSize*3/4 || time.Since(start) > 5*time.Second {
			t.Errorf("the download went on for %d bytes and %v: %v", n, time.Since(start), err)
		}
	}
	chunk.SetReadDeadline(time.Now().Add(10 * time.Second))
	if answer, err := io.ReadAll(chunk); os.IsTimeout(err) || strings.Contains(string(answer), "200 OK") {
		t.Errorf("the chunk got %q, %v", answer, err)
	}
	expectSignedOut(t, eve)
	expectPage(t, eve.signIn("eve", userPassword), http.StatusUnauthorized, "Wrong")
	for _, state := range []uploadState{big, small} {
		newDevice(t, s.URL).expectGone(state.File.ID, "x")
	}
	s.expectOnly(t, kept.ID)
	for table, want := range map[string]int{"users": 1, "files": 1, "uploads": 0, "upload_attempts": 0, "sign_ins": 1, "removals": 0, "used_ids": 3} {
		if got := s.count(t, table); got != want {
			t.Errorf("%s has %d rows, want %d", table, got, want)
		}
	}
	expectIntact(t, s.dataDir)
	for _, r := range userRequests(page)[2:] {
		expectPage(t, admin.api(r.method, r.path, r.body), http.StatusNotFound, "not-available")
	}

	// The username is free, but whoever has it now is somebody else.
	again, newPage := admin.addUser("eve", "User")
	if newPage == page {
		t.Error("the ID is used again")
	}
	again.expectNoFiles()
	again.user = oldID // like a window that has stayed open
	if state := again.startUpload("late", 10); state.status != http.StatusPreconditionFailed {
		t.Errorf("an old window: %+v", state)
	}
	admin.expectContent(kept, "kept")
}

// expectOnly expects no other content on disk than that of these Uploads.
func (s *service) expectOnly(t *testing.T, uploadIDs ...string) {
	t.Helper()
	var got []string
	waitFor(t, "the removal", func() bool { // a request that has been cut can take a moment
		got = nil
		for _, entry := range must(os.ReadDir(filepath.Join(s.dataDir, "content"))) {
			got = append(got, entry.Name())
		}
		return len(got) <= len(uploadIDs)
	})
	slices.Sort(uploadIDs)
	if !slices.Equal(got, uploadIDs) {
		t.Errorf("on disk is the content of %v, want %v", got, uploadIDs)
	}
}

// Not even the largest ID is used again, also after a restart or by create-admin.
func TestIDsOfUsersAreNeverUsedAgain(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	seen := map[string]bool{admin.userID(): true}
	add := func(admin *device, name string) string {
		t.Helper()
		_, page := admin.addUser(name, "User")
		if id := filepath.Base(page); seen[id] {
			t.Fatalf("%s has the ID %s again", name, id)
		} else {
			seen[id] = true
		}
		return page
	}
	first, second := add(admin, "a"), add(admin, "b")
	expectDone(t, admin.deleteUser(second, "0"))
	expectDone(t, admin.deleteUser(first, "0")) // a smaller one, later
	third := add(admin, "c")
	expectDone(t, admin.deleteUser(third, "0"))
	s.Stop()

	env, stop := startServer(t, s.dataDir)
	admin = signedInDevice(t, "http://"+env["DFS_LISTEN"])
	expectDone(t, admin.deleteUser(add(admin, "d"), "0"))
	stop()

	// There cannot be a database without an Admin any more, but if there were one:
	damageIn(t, s.dataDir, "DELETE FROM sign_ins; DELETE FROM users;")
	if _, stderr, err := command(s.dataDir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop = startServer(t, s.dataDir)
	defer stop()
	if id := signedInDevice(t, "http://"+env["DFS_LISTEN"]).userID(); seen[id] {
		t.Errorf("create-admin has used the ID %s again", id)
	}
}

func TestUsersOnFullDisk(t *testing.T) {
	dir := smallDisk(t)
	s := startServiceIn(t, dir, "", 0)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	state := eve.upload("x", "content")
	free := fill(t, dir, 0)
	for _, p := range []namedPage{
		{"deletion", admin.deleteUser(page, "1")}, {"disabling", admin.act(page, "disable")}, {"new User", admin.createUser("new", userPassword, "User")},
		{"password", admin.api(http.MethodPut, page+"/password", newPasswordBody{"another long password"})},
	} {
		if p.StatusCode != http.StatusInsufficientStorage || !strings.Contains(p.body, "disk is full") {
			t.Errorf("%s: %s\n%s", p.name, p.Status, p.body)
		}
	}
	free()
	eve.expectContent(state, "content")
	admin.expectUserRow("eve", "User Active Files: 1 (7 B) Unfinished uploads: 0 (0 B)")
	expectDone(t, admin.deleteUser(page, "1"))
	s.expectOnly(t)
}

// The database of an earlier version, with everything that refers to Users.
func TestDataFromBeforeManagedUsers(t *testing.T) {
	dir := t.TempDir()
	var script strings.Builder
	for _, name := range []string{"0001_users", "0002_files", "0003_resume_uploads", "0004_upload_attempts", "0005_file_limits", "0006_download_passwords"} {
		script.Write(must(os.ReadFile("../../internal/store/migrations/" + name + ".sql")))
	}
	hash := sha256.New()
	io.WriteString(hash, "con")
	token := sha256.Sum256([]byte("TOKEN"))
	fmt.Fprintf(&script, `PRAGMA user_version = 6;
		INSERT INTO users VALUES (3, 'old', 0, 'x'), (7, 'boss', 1, 'y');
		INSERT INTO sign_ins VALUES (x'%x', 3, unixepoch());
		INSERT INTO used_ids VALUES ('AAAAAAAA');
		INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at) VALUES ('AAAAAAAA', 'FILE', 3, 'x', 7, 0);
		INSERT INTO upload_attempts VALUES (3, 'ATTEMPT', 'UPLOAD', unixepoch());
		INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at)
			VALUES ('UPLOAD', 3, 'half', 7, 0, 'CLAIM', 3, x'%x', unixepoch());`,
		token, must(hash.(encoding.BinaryMarshaler).MarshalBinary()))
	damageIn(t, dir, script.String())
	if err := os.Mkdir(dir+"/content", 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"FILE": "content", "UPLOAD": "con"} {
		if err := os.WriteFile(dir+"/content/"+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env, stop := startServer(t, dir)
	defer stop()
	base := "http://" + env["DFS_LISTEN"]
	expectIntact(t, dir)

	old := newDevice(t, base) // still signed in
	old.http.Jar.SetCookies(must(url.Parse(base)), []*http.Cookie{{Name: "dfs", Value: "TOKEN"}})
	if old.userID() != "3" {
		t.Fatalf("the ID is %q", old.user)
	}
	expectPage(t, old.get("/d/AAAAAAAA/x"), http.StatusOK, "content")
	old.claims["UPLOAD"] = "CLAIM"
	old.expectContent(old.continueUpload("UPLOAD", 3, "content"), "content")

	if _, stderr, err := command(dir, adminPassword, "reset-password", "boss"); err != nil {
		t.Fatal(stderr)
	}
	boss := newDevice(t, base)
	expectDone(t, boss.signIn("boss", adminPassword))
	boss.expectUserRow("old", "User Active Files: 2 (14 B) Unfinished uploads: 0 (0 B)")
	if _, page := boss.addUser("new", "User"); page != "users/8" {
		t.Errorf("the new User is %s", page)
	}
	expectDone(t, boss.deleteUser("users/3", "2"))
	expectIntact(t, dir)
}

func TestUserPagesInBothLanguages(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	for path, texts := range map[string][][2]string{
		"/-/users": {{"New User", "Új felhasználó"}, {"has been created", "létrejött"}, {"has been deleted", "A felhasználó törölve."}},
		"/-/users/2": {
			{"Disable User", "Felhasználó letiltása"},
			{"The User is disabled.", "A felhasználó letiltva."},
			{"The User is enabled.", "A felhasználó engedélyezve."},
			{"is an Admin now", "mostantól adminisztrátor"},
			{"no longer an Admin", "már nem adminisztrátor"},
			{"The new password is set.", "Az új jelszó beállítva."},
			{"You cannot disable", "Saját magát nem tilthatja le"},
			{"The User Limits are set.", "A felhasználói korlátok beállítva."},
			{"the User Limits are kept but do not apply", "a felhasználói korlátok megmaradnak, de nem érvényesek"},
			{"The User Limits apply to them again at once.", "A felhasználói korlátok azonnal újra érvényesek rá."},
			{"but do not apply as long as they are an Admin", "de nem érvényesek, amíg adminisztrátor"},
		},
		"/-/users/2/limits": {
			{"Total storage", "Teljes tárhely"}, {"for example 20GB or 1536MB", "például 20GB vagy 1536MB"},
			{"This deletes nothing", "Ettől semmi sem törlődik"}, {"the User Limits are kept but do not apply", "de nem érvényesek"},
			{"the maximum of the server", "a kiszolgáló maximuma"}, {"You cannot disable", "Saját magát nem tilthatja le"},
		},
		"/-/": {
			{"You have used %s of your storage of %s.", "A tárhelyéből %s foglalt, összesen %s áll rendelkezésére."},
			{"Longest expiry, in days", "Leghosszabb lejárat"}, {"Your User Limits require an expiry", "Az Ön felhasználói korlátai miatt a lejárat megadása kötelező"},
		},
		"/-/users/2/files": {
			{"The longest that you can choose", "A leghosszabb, amit választhat"}, {"Only an Admin can extend it.", "csak egy adminisztrátor tudja"},
			{"Owner:", "Tulajdonos:"}, {"This User has no Files.", "Ennek a felhasználónak nincsenek fájljai."},
		},
		"/-/users/2/password": {{"12 to 128 characters", "12–128 karakter"}, {"You cannot disable", "Saját magát nem tilthatja le"}},
		"/-/users/2/delete": {
			{"Delete User and Files", "Felhasználó és fájlok törlése"},
			{"links of the Files will stop working", "A fájlok hivatkozásai nem fognak működni"},
			{"You cannot disable", "Saját magát nem tilthatja le"},
		},
	} {
		for i, lang := range []string{"en", "hu"} {
			p := d.get(path, "Accept-Language", lang)
			for _, text := range texts {
				if p.StatusCode != http.StatusOK || !strings.Contains(plainText(p.body), text[i]) || !strings.Contains(p.body, `name="viewport"`) {
					t.Errorf("%s in %s has no %q: %s\n%s", path, lang, text[i], p.Status, plainText(p.body))
				}
			}
		}
	}
}
