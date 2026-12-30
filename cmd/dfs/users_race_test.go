package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	_ "unsafe" // for go:linkname

	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

// What the server does in one transaction to somebody called eve, for afterChange.
var (
	disableEve = []string{
		"UPDATE users SET is_disabled = 1 WHERE username = 'eve'",
		"DELETE FROM sign_ins WHERE user_id = (SELECT id FROM users WHERE username = 'eve')",
	}
	deleteEve = []string{
		"INSERT INTO removals SELECT upload_id FROM files WHERE owner_id = (SELECT id FROM users WHERE username = 'eve')",
		"DELETE FROM files WHERE owner_id = (SELECT id FROM users WHERE username = 'eve')",
		"INSERT INTO removals SELECT id FROM uploads WHERE owner_id = (SELECT id FROM users WHERE username = 'eve')",
		"DELETE FROM uploads WHERE owner_id = (SELECT id FROM users WHERE username = 'eve')",
		"DELETE FROM upload_attempts WHERE owner_id = (SELECT id FROM users WHERE username = 'eve')",
		"DELETE FROM users WHERE username = 'eve'",
	}
)

// answered waits for an answer to sendInBackground.
func answered(t *testing.T, answer <-chan page) page {
	t.Helper()
	p := <-answer
	if p.Response == nil {
		t.FailNow()
	}
	return p
}

// Two Admins do something to each other at the same moment. The second one is no longer an
// Admin by then, so there is always one left.
func TestAdminsAgainstEachOther(t *testing.T) {
	do := map[string]func(d *device, target string) *http.Request{
		"disable": func(d *device, target string) *http.Request {
			return d.apiRequest(http.MethodPatch, target, userChanges["disable"])
		},
		"demote": func(d *device, target string) *http.Request {
			return d.apiRequest(http.MethodPatch, target, userChanges["make-user"])
		},
		"delete": func(d *device, target string) *http.Request {
			return d.apiRequest(http.MethodDelete, target+"?files=0", nil)
		},
	}
	for _, c := range [][2]string{{"disable", "disable"}, {"demote", "demote"}, {"delete", "delete"}, {"disable", "demote"}, {"demote", "delete"}, {"delete", "disable"}} {
		t.Run(c[0]+" and "+c[1], func(t *testing.T) {
			s := startService(t)
			admin := signedInDevice(t, s.URL)
			bob, bobPage := admin.addUser("bob", "Admin")
			adminPage := "users/" + admin.userID()
			var answers [2]<-chan page
			s.afterChange(t, 2, func() {
				answers[0] = admin.sendInBackground(do[c[0]](admin, bobPage))
				answers[1] = bob.sendInBackground(do[c[1]](bob, adminPage))
			})
			got := []int{answered(t, answers[0]).StatusCode, answered(t, answers[1]).StatusCode}
			slices.Sort(got)
			if !slices.Equal(got, []int{http.StatusNoContent, http.StatusNotFound}) {
				t.Errorf("the answers are %v", got)
			}
			if n := s.count(t, "users WHERE is_admin = 1 AND is_disabled = 0"); n != 1 {
				t.Errorf("%d Admins are left", n)
			}
		})
	}
}

// Whatever an Admin has begun does not happen if they are no longer one when it is its turn.
func TestLateRequestsOfFormerAdmin(t *testing.T) {
	for name, c := range map[string]struct {
		change  []string
		restore func(admin *device, target string)
	}{
		"demoted": {[]string{"UPDATE users SET is_admin = 0 WHERE username = 'eve'"}, func(admin *device, target string) {
			expectDone(admin.t, admin.act(target, "make-admin"))
		}},
		"disabled": {disableEve, (*device).enable},
		"deleted": {deleteEve, func(admin *device, _ string) {
			expectCreated(admin.t, admin.createUser("eve", userPassword, "Admin"))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := startService(t)
			admin := signedInDevice(t, s.URL)
			victim, target := admin.addUser("target", "User")
			file := victim.upload("x", "content").File
			eve, evePage := admin.addUser("eve", "Admin")
			before := admin.userRow("target")
			for _, r := range []struct {
				request
				isTypical bool
			}{
				{request{"POST", "users", newUserBody{"new", userPassword, true}}, true},
				{request{"PUT", target + "/password", newPasswordBody{"another long password"}}, false},
				{request{"PATCH", target, userChanges["disable"]}, true},
				{request{"PATCH", target, userChanges["make-admin"]}, false},
				{request{"PUT", target + "/limits", userLimitsBody{"1GB", "1MB", 3}}, false},
				{request{"DELETE", target + "?files=1", nil}, false},
				{request{"PUT", "files/" + file.ID + "/limits", limitsBody{"never", "", "1", nil}}, true},
				{request{"PUT", "files/" + file.ID + "/password", newPasswordBody{filePassword}}, false},
				{request{"DELETE", "files/" + file.ID + "/password", nil}, false},
				{request{"DELETE", "files/" + file.ID, nil}, false},
			} {
				if name != "demoted" && !r.isTypical {
					continue // the check is the same, so one of each kind is enough
				}
				var answer <-chan page
				s.afterChange(t, 1, func() { answer = eve.sendInBackground(eve.apiRequest(r.method, r.path, r.body)) }, c.change...)
				if p := answered(t, answer); p.StatusCode != http.StatusNotFound {
					t.Errorf("%v: %s", r.request, p.Status)
				}
				c.restore(admin, evePage)
				if name != "demoted" { // that has not signed her out
					expectDone(t, eve.signIn("eve", userPassword))
				}
			}
			if after := admin.userRow("target"); after != before || admin.userRow("new") != "" {
				t.Errorf("something has changed: %s, %s", after, admin.userRow("new"))
			}
			victim.expectRow("x", "File Limits: None")
			expectPage(t, newDevice(t, s.URL).get("/d/"+file.ID+"/x"), http.StatusOK, "content")
			expectDone(t, newDevice(t, s.URL).signIn("target", userPassword))
		})
	}
}

// The password is right, but the User is disabled or deleted before the sign-in is recorded.
func TestSignInWhileUserIsDisabledOrDeleted(t *testing.T) {
	for name, c := range map[string]struct {
		change []string
		status int
		text   string
		logged string
	}{
		"disabled": {disableEve, http.StatusForbidden, isDisabled, "disabled"},
		"deleted":  {deleteEve, http.StatusUnauthorized, "Wrong username or password.", "wrong-password"},
	} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
			admin := signedInDevice(t, s.URL)
			eve, _ := admin.addUser("eve", "User")
			late := newDevice(t, s.URL)
			var answer <-chan page
			s.afterChange(t, 1, func() { answer = late.sendInBackground(late.signInRequest("eve", userPassword)) }, c.change...)
			p := answered(t, answer)
			expectPage(t, p, c.status, c.text)
			expectNoCookie(t, p.Response)
			expectSignedOut(t, eve)
			expectSignedOut(t, late)
			expectResults(t, &log, "successful", "successful", c.logged)
		})
	}
}

// The other way round: the sign-in has just been recorded when the User is disabled.
func TestDisablingEndsASignInThatIsRunning(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	_, page := admin.addUser("eve", "User")
	h := newHold(t, "sign-in")
	s.damage(t, "CREATE TRIGGER hold BEFORE INSERT ON sign_ins BEGIN SELECT test_hold('sign-in'); END")
	late := newDevice(t, s.URL)
	signIn := late.sendInBackground(late.signInRequest("eve", userPassword))
	h.waitUntilReached(t)
	disabling := admin.sendInBackground(admin.apiRequest(http.MethodPatch, page, userChanges["disable"]))
	h.release()
	expectDone(t, answered(t, signIn))
	expectDone(t, answered(t, disabling))
	expectSignedOut(t, late)
}

// Users who are changing their own password lose against the Admin.
func TestOwnPasswordChangeWhileAdminActs(t *testing.T) {
	const newPassword = "another long password"
	for _, action := range []string{"password", "disable", "delete"} {
		t.Run(action, func(t *testing.T) {
			s := startService(t)
			admin := signedInDevice(t, s.URL)
			eve, page := admin.addUser("eve", "User")
			finish := holdPasswordChange(t, s, eve)
			password := userPassword
			switch action {
			case "password":
				password = "chosen by the Admin"
				expectDone(t, admin.api(http.MethodPut, page+"/password", newPasswordBody{password}))
			case "disable":
				admin.disable(page)
				defer func() {
					admin.enable(page)
					expectDone(t, eve.signIn("eve", password))
				}()
			case "delete":
				expectDone(t, admin.deleteUser(page, "0"))
			}
			resp := finish(passwordBody{userPassword, newPassword, newPassword})
			expectNoCookie(t, resp)
			if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("got %s", resp.Status)
			}
			expectSignedOut(t, eve)
			expectPage(t, eve.signIn("eve", newPassword), http.StatusUnauthorized, "Wrong")
			if action == "password" {
				expectDone(t, eve.signIn("eve", password))
			}
		})
	}
}

// The rest of the chunk never comes, so nothing may wait for it.
func TestDisablingAndDeletingCutChunks(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"disable", "delete"} {
		for name, offset := range map[string]int64{"first chunk": 0, "last chunk": chunkSize} {
			t.Run(action+", "+name, func(t *testing.T) {
				s := startService(t)
				admin := signedInDevice(t, s.URL)
				eve, page := admin.addUser("eve", "User")
				content := testContent(2 * chunkSize)
				id := eve.startUpload("x", 2*chunkSize).ID
				if offset > 0 {
					eve.putChunk(id, 0, content[:offset])
				}
				mine := admin.startUpload("mine", 2000).ID
				finishMine := admin.putSlowly(s.dataDir, mine, 0, testContent(2000))
				conn := eve.sendHalfChunkAt(id, offset, chunkSize)
				waitFor(t, "the chunk to arrive", func() bool {
					info, err := os.Stat(s.dataDir + "/content/" + id)
					return err == nil && info.Size() > offset
				})
				begin := time.Now()
				if action == "disable" {
					admin.disable(page)
				} else {
					expectDone(t, admin.deleteUser(page, "0"))
				}
				conn.SetReadDeadline(time.Now().Add(10 * time.Second))
				if answer, err := io.ReadAll(conn); os.IsTimeout(err) || strings.Contains(string(answer), "200 OK") {
					t.Errorf("the sender got %q, %v", answer, err)
				}
				if took := time.Since(begin); took > 5*time.Second {
					t.Errorf("it took %v", took)
				}
				if state := finishMine(); state.File == nil {
					t.Errorf("the chunk of another User was cut: %+v", state)
				}
				if action == "delete" {
					s.expectOnly(t, mine)
					return
				}
				if state := eve.askUpload(id); state.status != http.StatusUnauthorized {
					t.Errorf("the Upload of a Disabled User: %+v", state)
				}
				admin.enable(page)
				expectDone(t, eve.signIn("eve", userPassword))
				state := eve.askUpload(id)
				if state.status != http.StatusOK || state.Received != offset {
					t.Fatalf("what has arrived is not there: %+v", state)
				}
				eve.expectContent(eve.continueUpload(id, offset, content), content)
			})
		}
	}
}

// Everything that was on its way when a User was disabled or deleted: it has passed the
// check at the beginning of its request, and is about to be recorded.
func TestLateUploads(t *testing.T) {
	for change, statements := range map[string][]string{"disabled": disableEve, "deleted": deleteEve} {
		t.Run(change, func(t *testing.T) {
			for name, prepare := range map[string]func(*service, *device) *http.Request{
				"start": func(_ *service, d *device) *http.Request {
					return d.apiRequest(http.MethodPost, "uploads", map[string]any{"name": "new", "size": 10, "modified": 1, "attempt": "A"})
				},
				"start again": func(s *service, d *device) *http.Request {
					d.startHalf(s.dataDir, "new")
					return d.apiRequest(http.MethodPost, "uploads", map[string]any{"name": "new", "size": 10, "modified": unchanged})
				},
				"first chunk": func(_ *service, d *device) *http.Request {
					id := d.startUpload("new", 10).ID
					return must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(id, 0, "hello"), strings.NewReader("hello")))
				},
				"only chunk": func(_ *service, d *device) *http.Request {
					id := d.startUpload("new", 5).ID
					return must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(id, 0, "hello"), strings.NewReader("hello")))
				},
				"last chunk": func(s *service, d *device) *http.Request {
					id := d.startHalf(s.dataDir, "new")
					return must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(id, 5, "world"), strings.NewReader("world")))
				},
				"discard": func(s *service, d *device) *http.Request {
					return d.discardRequest(d.startHalf(s.dataDir, "new"))
				},
			} {
				t.Run(name, func(t *testing.T) {
					var log logBuffer
					s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
					admin := signedInDevice(t, s.URL)
					eve, target := admin.addUser("eve", "User")
					request := prepare(s, eve)
					uploads, received := s.count(t, "uploads"), s.count(t, "uploads WHERE received = 5")
					var answer <-chan page
					s.afterChange(t, 1, func() { answer = eve.sendInBackground(request) }, statements...)
					if state := readState(t, answered(t, answer)); state.status != http.StatusUnauthorized || !strings.Contains(state.Error, "signed out") {
						t.Errorf("got %+v", state)
					}
					if change == "deleted" {
						uploads, received = 0, 0
						s.RemoveExpiredFiles() // this also removes the content of what was deleted
						s.expectOnly(t)
					}
					if n, m := s.count(t, "uploads"), s.count(t, "uploads WHERE received = 5"); n != uploads || m != received || s.count(t, "files") != 0 {
						t.Errorf("there are %d Uploads, %d of them half, and %d Files", n, m, s.count(t, "files"))
					}
					expectIntact(t, s.dataDir)
					if got := log.String(); strings.Contains(got, "level=ERROR") {
						t.Errorf("the log is:\n%s", got)
					}
					if change == "disabled" {
						admin.enable(target)
						expectDone(t, eve.signIn("eve", userPassword))
						if state := eve.upload("new", "helloworld"); state.File == nil {
							t.Errorf("it cannot go on: %+v", state)
						}
					}
				})
			}
		})
	}
}

// While a User discards an Upload, it disappears for another reason than their deletion.
func TestLateDiscardOfNothing(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
	d := signedInDevice(t, s.URL)
	request := d.discardRequest(d.startHalf(s.dataDir, "x"))
	var answer <-chan page
	s.afterChange(t, 1, func() { answer = d.sendInBackground(request) },
		"INSERT INTO removals SELECT id FROM uploads", "DELETE FROM uploads")
	if state := readState(t, answered(t, answer)); state.status != http.StatusNotFound || !strings.Contains(state.Error, "discarded") {
		t.Errorf("got %+v", state)
	}
	if got := log.String(); strings.Contains(got, "level=ERROR") {
		t.Errorf("the log is:\n%s", got)
	}
}

// A chunk has found its Upload and is about to open the file for its content. At that moment
// its User is deleted, and there is no file yet that could be removed.
func TestLateChunkLeavesNoContent(t *testing.T) {
	for name, half := range map[string]bool{"first chunk": false, "second chunk": true} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
			admin := signedInDevice(t, s.URL)
			eve, page := admin.addUser("eve", "User")
			var id string
			var offset int64
			if half {
				id, offset = eve.startHalf(s.dataDir, "x"), 5
			} else {
				id = eve.startUpload("x", 10).ID
			}
			// The server looks for the Upload before the chunk gets its turn, and again after
			// that. The second time counts.
			first, second := newHold(t, "first"), newHold(t, "second")
			s.damage(t, "ALTER TABLE uploads RENAME TO all_uploads")
			s.damage(t, "CREATE VIEW uploads AS SELECT * FROM all_uploads WHERE test_hold('first')")
			chunk := eve.sendInBackground(must(http.NewRequest(http.MethodPut, eve.base+eve.chunkPath(id, offset, "hello"), strings.NewReader("hello"))))
			first.waitUntilReached(t)
			s.damage(t, "DROP VIEW uploads")
			s.damage(t, "CREATE VIEW uploads AS SELECT * FROM all_uploads WHERE test_hold('second')")
			first.release()
			second.waitUntilReached(t)
			s.damage(t, "DROP VIEW uploads")
			s.damage(t, "ALTER TABLE all_uploads RENAME TO uploads")

			// Not through the server, which would cut the chunk: it can be too late for that.
			st := must(store.Open(t.Context(), s.dataDir, slog.New(slog.DiscardHandler)))
			defer st.Close()
			boss := must(st.UserByUsername(t.Context(), adminName))
			target := must(st.UserByUsername(t.Context(), "eve"))
			must(st.DeleteUser(t.Context(), boss, target.ID, 0))
			if err := st.RemoveContent(t.Context()); err != nil {
				t.Fatal(err)
			}
			second.release()
			if state := readState(t, answered(t, chunk)); state.status != http.StatusUnauthorized {
				t.Errorf("the chunk: %+v", state)
			}
			if entries := must(os.ReadDir(s.dataDir + "/content")); len(entries) != 0 {
				t.Errorf("on disk is %v", entries)
			}
			expectPage(t, admin.ask(page), http.StatusNotFound, "")
			if got := log.String(); strings.Contains(got, "level=ERROR") {
				t.Errorf("the log is:\n%s", got)
			}
		})
	}
}

// The number of Files changes between the page that asks and the deletion.
func TestFileArrivesBeforeDeletion(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page := admin.addUser("eve", "User")
	id := eve.startHalf(s.dataDir, "x")
	expectPage(t, admin.ask(page), http.StatusOK, `"files":0,`)

	// The File has become one only when the deletion has already begun.
	h := newHold(t, "finish")
	s.damage(t, "CREATE TRIGGER hold BEFORE INSERT ON files BEGIN SELECT test_hold('finish'); END")
	last := eve.sendInBackground(must(http.NewRequest(http.MethodPut, eve.base+eve.chunkPath(id, 5, "world"), strings.NewReader("world"))))
	h.waitUntilReached(t)
	deletion := admin.sendInBackground(admin.apiRequest(http.MethodDelete, page+"?files=0", nil))
	waitFor(t, "the deletion", func() bool { return strings.Contains(allStacks(), "store.(*Store).DeleteUser(") })
	h.release()
	finished := readState(t, answered(t, last))
	if finished.File == nil {
		t.Fatalf("the last chunk: %+v", finished)
	}
	expectPage(t, answered(t, deletion), http.StatusConflict, "The number of Files has changed meanwhile")
	expectPage(t, admin.ask(page), http.StatusOK, `"files":1,`)
	eve.expectContent(finished, "helloworld")
	expectDone(t, admin.deleteUser(page, "1"))
	s.expectOnly(t)
}

// passwordSlots are the places for hashing in the package password. This test only borrows
// them: whoever has all of them decides when a password check can go on.
//
//go:linkname passwordSlots github.com/davidsarkany/dfs/internal/password.slots
var passwordSlots chan struct{}

// Recipients have just entered the right Download Password when the File goes with its Owner.
func TestDeletionDuringPasswordCheck(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, target := admin.addUser("eve", "User")
	file := eve.uploadWithPassword("x", filePassword).File
	page, direct := newDevice(t, s.URL), newDevice(t, s.URL)

	if cap(passwordSlots) == 0 {
		t.Fatal("the places for hashing have another name now")
	}
	for range cap(passwordSlots) {
		passwordSlots <- struct{}{}
	}
	release := sync.OnceFunc(func() {
		for range cap(passwordSlots) {
			<-passwordSlots
		}
	})
	t.Cleanup(release)

	// Nobody else checks a password now. So once there are two checks, these two requests
	// have read the File, and they wait until release.
	button := page.sendInBackground(page.request(http.MethodPost, path(t, file.Link), url.Values{"password": {filePassword}}))
	request := direct.request(http.MethodGet, path(t, file.DirectLink), nil, basic(filePassword)...)
	download := make(chan error, 1)
	go func() {
		// On a connection that was used before, the client would send it again after the cut.
		client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		resp, err := client.Do(request)
		if err == nil {
			resp.Body.Close()
		}
		download <- err
	}()
	waitFor(t, "both password checks", func() bool { return strings.Count(allStacks(), "password.Matches(") == 2 })
	expectDone(t, admin.deleteUser(target, "1"))
	release()

	// The button only leads to the Direct Link, where the File is gone.
	expectRedirect(t, answered(t, button), path(t, file.DirectLink))
	expectPage(t, page.get(path(t, file.DirectLink)), http.StatusNotFound, "Not available")
	// The Direct Link itself is cut, like every download that has begun.
	select {
	case err := <-download:
		if err == nil {
			t.Error("the download was not cut")
		}
	case <-time.After(holdTimeout):
		t.Fatal("no answer")
	}
	if n := s.count(t, "download_windows"); n != 0 {
		t.Errorf("%d Downloads have started", n)
	}
}

// Windows that still show the pages of somebody who is gone, or who is an Admin no longer.
// Nothing in them may end in an internal error.
func TestOldWindows(t *testing.T) {
	for change, statements := range map[string][]string{"disabled": disableEve, "deleted": deleteEve, "demoted": {"UPDATE users SET is_admin = 0 WHERE username = 'eve'"}} {
		t.Run(change, func(t *testing.T) {
			s := startService(t)
			admin := signedInDevice(t, s.URL)
			eve, evePage := admin.addUser("eve", "Admin")
			_, page := admin.addUser("target", "User")
			own, others := eve.upload("own", "content").File, admin.upload("others", "content").File
			id := eve.startHalf(s.dataDir, "x")
			eve.userID()
			s.damage(t, "PRAGMA foreign_keys = ON; "+strings.Join(statements, "; "))
			isUser := change == "demoted"
			for _, path := range []string{"session", "files", "uploads", "files/" + own.ID, "files/" + others.ID, "users", page, evePage, page + "/files"} {
				p := eve.ask(path)
				if isUser {
					isOwn := path == "session" || path == "files" || path == "uploads" || strings.Contains(path, own.ID)
					if isOwn && p.StatusCode != http.StatusOK || !isOwn && p.StatusCode != http.StatusNotFound {
						t.Errorf("%s: %s", path, p.Status)
					}
				} else if p.StatusCode != http.StatusUnauthorized {
					t.Errorf("%s: %s", path, p.Status)
				}
			}
			for name, state := range map[string]uploadState{"ask": eve.askUpload(id), "chunk": eve.putChunk(id, 5, "x"), "start": eve.startUpload("y", 10), "discard": eve.discard(id)} {
				if (state.status == http.StatusUnauthorized) == isUser {
					t.Errorf("%s: %+v", name, state)
				}
			}
			expectSignedIn(t, admin)
			for _, path := range []string{evePage, evePage + "/files"} {
				if p := admin.ask(path); (p.StatusCode == http.StatusNotFound) != (change == "deleted") || p.StatusCode >= 500 {
					t.Errorf("%s: %s", path, p.Status)
				}
			}
			expectDone(t, eve.signOut())
		})
	}
}
