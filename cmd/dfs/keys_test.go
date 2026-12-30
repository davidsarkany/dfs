package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"
)

// script sends requests with an API Key. It has no cookies and says nothing about where its
// requests come from.
type script struct {
	t       *testing.T
	base    string
	key, id string
}

// createKey gives the User of the device a new API Key.
func (d *device) createKey(name string) *script {
	d.t.Helper()
	p := d.api(http.MethodPost, "keys", keyBody{name})
	var created struct {
		ID  int64
		Key string
	}
	if decode(d.t, p, &created); p.StatusCode != http.StatusCreated {
		d.t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return &script{d.t, d.base, created.Key, fmt.Sprint(created.ID)}
}

func (d *device) revokeKey(id string) page {
	d.t.Helper()
	return d.api(http.MethodDelete, "keys/"+id, nil)
}

type listedKey struct {
	ID         int64
	Name       string
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at"`
}

func (d *device) keys() []listedKey {
	d.t.Helper()
	var list struct{ Keys []listedKey }
	decode(d.t, d.ask("keys"), &list)
	return list.Keys
}

func (s *script) request(method, path string, body any, headers ...string) *http.Request {
	s.t.Helper()
	d := newDevice(s.t, s.base)
	d.user = "none"
	r := d.apiRequest(method, path, body)
	query := r.URL.Query()
	if query.Get("user") == "none" {
		query.Del("user")
	}
	r.URL.RawQuery = query.Encode()
	r.Header.Del("Origin")
	r.Header.Set("Authorization", "Bearer "+s.key)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	return r
}

// api sends a request to an endpoint, like device.api. No answer to a key has a cookie.
func (s *script) api(method, path string, body any, headers ...string) page {
	s.t.Helper()
	p := newDevice(s.t, s.base).do(s.request(method, path, body, headers...))
	expectNoCookie(s.t, p.Response)
	return p
}

func (s *script) ask(path string) page {
	s.t.Helper()
	return s.api(http.MethodGet, path, nil)
}

func TestAPIKeys(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, _ := admin.addUser("eve", "User")
	if p := eve.ask("keys"); strings.TrimSpace(p.body) != `{"keys":[]}` {
		t.Errorf("without keys: %s", p.body)
	}
	first, second := eve.createKey("  backup \t"), eve.createKey("ékezetes <b>név</b>")
	if !regexp.MustCompile(`^dfs_[A-Z2-7]{26}$`).MatchString(first.key) || first.key == second.key {
		t.Errorf("the keys are %q and %q", first.key, second.key)
	}
	created := rfc3339(s.now())
	want := []listedKey{{Name: "backup", CreatedAt: created}, {Name: "ékezetes <b>név</b>", CreatedAt: created}}
	expect := func() {
		t.Helper()
		got := eve.keys()
		if len(got) != len(want) {
			t.Fatalf("got %+v", got)
		}
		for i := range got {
			if got[i].ID = 0; got[i] != want[i] {
				t.Errorf("got %+v, want %+v", got[i], want[i])
			}
		}
	}
	expect()
	if p := eve.ask("keys"); strings.Contains(p.body, "dfs_") || strings.Contains(p.body, "hash") {
		t.Errorf("the list says too much: %s", p.body)
	}

	// The last use is not recorded with every request.
	s.wait(time.Hour)
	want[0].LastUsedAt = rfc3339(s.now())
	for range 3 {
		expectPage(t, first.ask("files"), http.StatusOK, `"files":[]`)
		expect()
		s.wait(time.Minute)
	}
	s.wait(2 * time.Minute)
	want[0].LastUsedAt = rfc3339(s.now())
	expectPage(t, first.ask("allowance"), http.StatusOK, "used")
	expect()

	// Nobody sees or revokes those of others, not even an Admin.
	if got := admin.keys(); len(got) != 0 {
		t.Errorf("the Admin sees %+v", got)
	}
	for _, id := range []string{second.id, "999", "x", "99999999999999999999"} {
		expectProblem(t, admin.revokeKey(id), http.StatusNotFound, "not-available")
	}
	expectDone(t, eve.revokeKey(second.id))
	want = want[:1]
	expect()
	expectProblem(t, second.ask("files"), http.StatusUnauthorized, "wrong-key")
	expectProblem(t, eve.revokeKey(second.id), http.StatusNotFound, "not-available")
	if third := eve.createKey("third"); third.id == second.id {
		t.Error("an ID is used again")
	}

	expectDone(t, eve.changePassword(userPassword, "another long password", "another long password"))
	expectPage(t, first.ask("files"), http.StatusOK, `"files":[]`)
	s.expectNotStored(t, first.key)
	if strings.Contains(log.String(), "dfs_") {
		t.Errorf("a key is in the log:\n%s", log.String())
	}
}

func TestLimitsOfAPIKeys(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	for _, name := range []string{"", " \t ", strings.Repeat("é", 101), "a\nb", "a\x00b", strings.Repeat("x", 10_000)} {
		for lang, text := range map[string]string{"en": "1 to 100 characters", "hu": "1–100 karakterből"} {
			got := expectProblem(t, d.api(http.MethodPost, "keys", keyBody{name}, "Accept-Language", lang), cannotUse, "bad-key-name")
			if got.Minimum != 1 || got.Maximum != 100 || !strings.Contains(got.Message, text) {
				t.Errorf("%.20q: %+v", name, got)
			}
		}
	}
	for _, body := range []string{"", "{", `{"name": "x", "key": "y"}`, `{"name": 1}`, "{\"name\": \"\xff\"}"} {
		expectProblem(t, d.api(http.MethodPost, "keys", body), http.StatusBadRequest, "bad-request")
	}
	d.createKey(strings.Repeat("é", 100))
	for range 49 {
		d.createKey("same name")
	}
	got := expectProblem(t, d.api(http.MethodPost, "keys", keyBody{"x"}), cannotUse, "too-many-keys")
	if got.Maximum != 50 || !strings.Contains(got.Message, "50") {
		t.Errorf("got %+v", got)
	}
	eve, _ := d.addUser("eve", "User")
	eve.createKey("others still can")
	expectDone(t, d.revokeKey(fmt.Sprint(d.keys()[0].ID)))
	d.createKey("again")
}

// What a key can do, by the first part of the path.
var forKeys = regexp.MustCompile(`^(allowance|upload|uploads|files)\b`)

func TestKeyOnEveryEndpoint(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve", "User")
	bob, bobPage := admin.addUser("bob", "User")
	disabled := bob.createKey("of a Disabled User")
	admin.disable(bobPage)
	mine, hers := admin.createKey("of an Admin"), eve.createKey("of a User")
	file, upload := eve.upload("x", "content").File.ID, eve.startUpload("half", 100).ID
	keyID := hers.id
	state := func() string {
		return eve.ask("session").body + eve.ask("uploads").body + admin.ask("users").body + eve.ask("files/"+file).body +
			fmt.Sprint(s.count(t, "api_keys"), s.count(t, "sign_ins"))
	}
	before := state()
	endpoints := append(allEndpoints(file, upload, keyID, user), endpoint{request: request{"POST", "session", signInBody{adminName, adminPassword}}})
	for _, e := range endpoints {
		send := func(key *script, headers ...string) page { return key.api(e.method, e.path, e.body, headers...) }
		wrong := &script{t: t, base: s.URL, key: "dfs_" + strings.Repeat("A", 26)}
		p := send(wrong)
		if got := expectProblem(t, p, http.StatusUnauthorized, "wrong-key"); got.Message != "This API Key is wrong or has been revoked." || p.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%v: %+v, %v", e, got, p.Header)
		}
		if got := expectProblem(t, send(disabled), http.StatusForbidden, "user-disabled"); !strings.Contains(got.Message, isDisabled) {
			t.Errorf("%v: %+v", e, got)
		}
		if !forKeys.MatchString(e.path) {
			// The answer is the same for an Admin, and says nothing about what is there.
			for _, key := range []*script{mine, hers} {
				expectProblem(t, send(key), http.StatusForbidden, "not-with-key")
				if e.isMissing != "" {
					expectProblem(t, key.api(e.method, e.isMissing, e.body), http.StatusForbidden, "not-with-key")
				}
			}
			continue
		}
		separator := "?"
		if strings.Contains(e.path, "?") {
			separator = "&"
		}
		for _, other := range []string{"", "x", admin.userID()} {
			expectProblem(t, hers.api(e.method, e.path+separator+"user="+other, e.body), http.StatusPreconditionFailed, "other-user")
		}
		if e.isMissing != "" { // a key of an Admin is no help with the Files of others
			got, want := send(mine), mine.api(e.method, e.isMissing, e.body)
			expectSameAnswer(t, "key of an Admin", got, want)
		}
	}
	if after := state(); after != before {
		t.Errorf("something has changed:\n%s\n%s", before, after)
	}

	// Now with the right key, with "user" and without.
	expectPage(t, hers.ask("files?user="+eve.userID()), http.StatusOK, file)
	expectPage(t, hers.ask("files/"+file), http.StatusOK, `"name":"x"`)
	expectPage(t, hers.ask("allowance"), http.StatusOK, `"used":107`)
	expectDone(t, hers.api(http.MethodPut, "files/"+file+"/limits", limitsBody{"days", 3, 5, nil}))
	expectDone(t, hers.api(http.MethodPut, "files/"+file+"/password", newPasswordBody{filePassword}))
	if got := eve.managedFile(file); got.MaxDownloads != 5 || got.ExpiresAt == "" || !got.HasPassword {
		t.Errorf("got %+v", got)
	}
	expectDone(t, hers.api(http.MethodDelete, "files/"+file+"/password", nil))
	expectDone(t, hers.api(http.MethodDelete, "files/"+file, nil))
	eve.expectNoFiles()
	admin.enable(bobPage)
	expectPage(t, disabled.ask("files"), http.StatusOK, `"files":[]`)
}

// With a key, a cookie means nothing, whichever of the two is right.
func TestKeyAndCookie(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, _ := admin.addUser("eve", "User")
	eve.upload("of eve", "x")
	admin.upload("of the Admin", "x")
	key := eve.createKey("x")
	s.wait(2 * time.Hour) // so the next use of a sign-in renews it

	send := func(authorization ...string) page {
		t.Helper()
		r := key.request(http.MethodGet, "files", nil)
		r.Header.Del("Authorization")
		for _, value := range authorization {
			r.Header.Add("Authorization", value)
		}
		p := admin.do(r) // with the cookie of the Admin
		expectNoCookie(t, p.Response)
		return p
	}
	for _, scheme := range []string{"Bearer ", "bearer ", "BEARER  "} {
		if p := send(scheme + key.key); p.StatusCode != http.StatusOK || !strings.Contains(p.body, "of eve") || strings.Contains(p.body, "of the Admin") {
			t.Errorf("%q: %s\n%s", scheme, p.Status, p.body)
		}
	}
	for _, wrong := range [][]string{{"Bearer"}, {"Bearer "}, {"Bearer x"}, {"Bearer " + key.key + "x"}, {"Bearer " + strings.ToLower(key.key)},
		{"Bearer " + key.key, "Bearer " + key.key}, {"Basic eDp5", "Bearer " + key.key}} {
		expectProblem(t, send(wrong...), http.StatusUnauthorized, "wrong-key")
	}
	// Other schemes can come from something in front of the server.
	p := admin.ask("files", "Authorization", "Basic eDp5")
	if !strings.Contains(p.body, "of the Admin") || p.Header.Get("Set-Cookie") == "" {
		t.Errorf("with a cookie and Basic: %s, %v\n%s", p.Status, p.Header, p.body)
	}
	// Signing in and out is not for scripts, so nobody else can sign a browser in like this.
	r := key.request(http.MethodPost, "session", signInBody{"eve", userPassword}, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site")
	expectProblem(t, admin.do(r), http.StatusForbidden, "not-with-key")
	expectProblem(t, admin.do(key.request(http.MethodDelete, "session", nil)), http.StatusForbidden, "not-with-key")
	expectSignedIn(t, admin)

	// A key opens nothing but endpoints.
	file := eve.uploadWithPassword("protected", filePassword).File
	expectAsked(t, newDevice(t, s.URL).get(path(t, file.DirectLink), "Authorization", "Bearer "+key.key), "Please enter the Download Password.")
}

// A script may say what it likes about where it comes from. A page of another site cannot
// send a key: a browser asks before, and gets no permission.
func TestKeyAndOtherSites(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	foreign := []string{"Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"}
	file := d.upload("x", "content").File.ID
	expectProblem(t, d.api(http.MethodDelete, "files/"+file, nil, foreign...), http.StatusForbidden, "cross-site")
	expectProblem(t, d.api(http.MethodPut, "upload/y", "content", foreign...), http.StatusForbidden, "cross-site")
	expectDone(t, key.api(http.MethodDelete, "files/"+file, nil, foreign...))

	preflight := d.send(http.MethodOptions, "/api/v1/files", nil, append(foreign, "Access-Control-Request-Method", "DELETE", "Access-Control-Request-Headers", "authorization")...)
	for name := range preflight.Header {
		if strings.HasPrefix(name, "Access-Control") {
			t.Errorf("a browser gets %s", name)
		}
	}
	if preflight.StatusCode/100 == 2 {
		t.Errorf("a browser gets %s", preflight.Status)
	}
}

// The method in chunks, as the pages use it, with a key.
func TestChunksWithKey(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	content := testContent(2*chunkSize + 7)
	start := func() uploadState {
		t.Helper()
		return expectStarted(t, readState(t, key.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": len(content), "modified": 5, "limits": map[string]any{"max_downloads": 3}})))
	}
	put := func(key *script, state uploadState) uploadState {
		t.Helper()
		chunk := content[state.Received:min(int(state.Received)+chunkSize, len(content))]
		return readState(t, key.api(http.MethodPut, fmt.Sprintf("uploads/%s?offset=%d&sha256=%s&claim=%s", state.ID, state.Received, hashOf(chunk), state.Claim), chunk))
	}
	first := start()
	if state := put(key, first); state.status != http.StatusOK || state.Received != chunkSize {
		t.Fatalf("got %+v", state)
	}
	expectPage(t, key.ask("uploads"), http.StatusOK, first.ID)
	if list := d.uploads(); len(list) != 1 || list[0].ID != first.ID {
		t.Errorf("the page shows %+v", list)
	}
	again := start()
	if again.ID != first.ID || again.Received != chunkSize {
		t.Fatalf("it does not go on: %+v", again)
	}
	again.Received = put(key, again).Received
	other := d.createKey("other")
	expectDone(t, d.revokeKey(key.id))
	if state := put(key, again); state.status != http.StatusUnauthorized || state.Problem.Code != "wrong-key" {
		t.Errorf("with a revoked key: %+v", state)
	}
	state := put(other, again)
	if state.File == nil || state.File.MaxDownloads != 3 {
		t.Fatalf("not finished: %+v", state)
	}
	d.expectContent(state, content)
	expectHash(t, s.dataDir, state, content)

	key = other
	if state := readState(t, key.api(http.MethodDelete, "uploads/"+start().ID, nil)); !state.Discarded {
		t.Errorf("got %+v", state)
	}
}

// The rest of the chunk never comes. What came before the key was revoked stays.
func TestRevokingCutsChunk(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	key, other := d.createKey("x"), d.createKey("other")
	var conns []io.Reader
	for _, k := range []*script{key, other} {
		state := readState(t, k.api(http.MethodPost, "uploads", map[string]any{"name": k.id, "size": 1000, "modified": 5}))
		conns = append(conns, k.begin(fmt.Sprintf("uploads/%s?offset=0&sha256=%s&claim=%s", state.ID, hashOf(strings.Repeat("x", 1000)), state.Claim), 1000, strings.Repeat("x", 500)))
		waitFor(t, "the chunk to arrive", func() bool {
			info, err := os.Stat(s.dataDir + "/content/" + state.ID)
			return err == nil && info.Size() == 500
		})
	}
	expectDone(t, d.revokeKey(key.id))
	if answer, err := io.ReadAll(conns[0]); err != nil || strings.Contains(string(answer), "200 OK") {
		t.Errorf("got %q, %v", answer, err)
	}
	fmt.Fprint(conns[1].(io.Writer), strings.Repeat("x", 500))
	line := make([]byte, 15)
	if _, err := io.ReadFull(conns[1], line); err != nil || string(line) != "HTTP/1.1 200 OK" {
		t.Errorf("the other key got %q, %v", line, err)
	}
}

// A key is revoked when a request has passed the first check and is about to be recorded.
func TestLateRequestsWithRevokedKey(t *testing.T) {
	const revoke = "DELETE FROM api_keys"
	for name, prepare := range map[string]func(key *script, half uploadState) *http.Request{
		"start": func(key *script, _ uploadState) *http.Request {
			return key.request(http.MethodPost, "uploads", startBody("new"))
		},
		"next chunk": func(key *script, half uploadState) *http.Request {
			return key.request(http.MethodPut, fmt.Sprintf("uploads/%s?offset=0&sha256=%s&claim=%s", half.ID, hashOf("con"), half.Claim), "con")
		},
		"last chunk": func(key *script, half uploadState) *http.Request {
			return key.request(http.MethodPut, fmt.Sprintf("uploads/%s?offset=0&sha256=%s&claim=%s", half.ID, hashOf("content"), half.Claim), "content")
		},
		"discard": func(key *script, half uploadState) *http.Request {
			return key.request(http.MethodDelete, "uploads/"+half.ID, nil)
		},
		"single request, at its start": func(key *script, _ uploadState) *http.Request {
			return key.request(http.MethodPut, "upload/new", "content")
		},
	} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
			d := signedInDevice(t, s.URL)
			key := d.createKey("x")
			key.ask("files") // so this use is not recorded any more
			half := readState(t, key.api(http.MethodPost, "uploads", startBody("half")))
			r := prepare(key, half)
			var answer <-chan page
			s.afterChange(t, 1, func() { answer = newDevice(t, s.URL).sendInBackground(r) }, revoke)
			expectProblem(t, answered(t, answer), http.StatusUnauthorized, "wrong-key")
			if list := d.uploads(); len(list) != 1 || list[0].Received != 0 || s.count(t, "uploads") != 1 {
				t.Errorf("the Uploads are %+v", list)
			}
			d.expectNoFiles()
			if strings.Contains(log.String(), "level=ERROR") {
				t.Errorf("the log is:\n%s", log.String())
			}
		})
	}
}

// The same for changes to a File. The answer says what has happened to the key or its User. A
// File that is gone is something else.
func TestLateChangesToFilesWithKey(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve", "User")
	for name, prepare := range map[string]func(file string) request{
		"set the password": func(file string) request {
			return request{http.MethodPut, file + "/password", newPasswordBody{userPassword}}
		},
		"remove the password": func(file string) request { return request{http.MethodDelete, file + "/password", nil} },
		"limits": func(file string) request {
			return request{http.MethodPut, file + "/limits", limitsBody{"days", 3, 5, nil}}
		},
		"delete": func(file string) request { return request{http.MethodDelete, file, nil} },
	} {
		for change, c := range map[string]struct {
			statements []string
			status     int
			code       string
		}{
			"revoked":   {[]string{"DELETE FROM api_keys"}, http.StatusUnauthorized, "wrong-key"},
			"disabled":  {disableEve, http.StatusForbidden, "user-disabled"},
			"File gone": {[]string{"INSERT INTO removals SELECT upload_id FROM files", "DELETE FROM files"}, http.StatusNotFound, "not-available"},
		} {
			t.Run(name+", "+change, func(t *testing.T) {
				key := eve.createKey("x")
				key.ask("files") // so this use is not recorded any more
				id := eve.uploadWithPassword("x", filePassword).File.ID
				state := func() string { return eve.ask("files/" + id).body }
				before, r := state(), prepare("files/"+id)
				late := key.request(r.method, r.path, r.body)
				var answer <-chan page
				s.afterChange(t, 1, func() { answer = newDevice(t, s.URL).sendInBackground(late) }, c.statements...)
				expectProblem(t, answered(t, answer), c.status, c.code)
				if change == "disabled" {
					admin.enable(user)
					eve = newDevice(t, s.URL)
					eve.signIn("eve", userPassword)
				}
				if change != "File gone" {
					if after := state(); after != before {
						t.Errorf("the File has changed:\n%s\n%s", before, after)
					}
					// The old password is still the one.
					recipient := newDevice(t, s.URL)
					if p := recipient.get("/d/"+id+"/x", basic(filePassword)...); p.StatusCode != http.StatusOK {
						t.Errorf("with the old password: %s", p.Status)
					}
				}
			})
		}
	}
}

// A User who is deleted takes their keys along. Creating one fails in the same way.
func TestKeysOfDeletedUser(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, page1 := admin.addUser("eve", "User")
	key := eve.createKey("x")
	expectDone(t, admin.deleteUser(page1, "0"))
	expectProblem(t, key.ask("files"), http.StatusUnauthorized, "wrong-key")
	if n := s.count(t, "api_keys"); n != 0 {
		t.Errorf("%d keys are left", n)
	}
	expectIntact(t, s.dataDir)
	for name, change := range map[string][]string{"disabled": disableEve, "deleted": deleteEve} {
		eve, _ = admin.addUser("eve", "User")
		var answer <-chan page
		s.afterChange(t, 1, func() { answer = eve.sendInBackground(eve.apiRequest(http.MethodPost, "keys", keyBody{"x"})) }, change...)
		expectProblem(t, answered(t, answer), http.StatusUnauthorized, "signed-out")
		if n := s.count(t, "api_keys"); n != 0 {
			t.Errorf("%s: %d keys", name, n)
		}
		s.damage(t, "DELETE FROM users WHERE username = 'eve'")
	}
}

// If the last use cannot be recorded, the request goes on.
func TestKeyUseThatCannotBeRecorded(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	s.damage(t, "CREATE TRIGGER fail BEFORE UPDATE ON api_keys BEGIN SELECT raise(ABORT, 'disk full'); END")
	expectPage(t, key.ask("files"), http.StatusOK, `"files":[]`)
	if !strings.Contains(log.String(), "cannot record the use of an API Key") {
		t.Errorf("the log is:\n%s", log.String())
	}
}

// A database from before there were API Keys. The Uploads in it go on.
func TestUpgradeToAPIKeys(t *testing.T) {
	dir := t.TempDir()
	s := startServiceIn(t, dir, "", 0)
	d := signedInDevice(t, s.URL)
	content := testContent(chunkSize + 7)
	id := expectStarted(t, readState(t, d.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": len(content), "modified": unchanged, "password": filePassword,
		"limits": map[string]any{"expiry_days": 3, "max_downloads": 4}}))).ID
	d.startUpload("x", int64(len(content)))
	d.putChunk(id, 0, content[:chunkSize])
	before := d.ask("uploads").body
	s.damage(t, "DROP TABLE api_keys")
	s.damage(t, "PRAGMA user_version = 8")
	s.Stop()
	s = startServiceIn(t, dir, "", 0) // the command that it runs first upgrades the database
	claims := d.claims
	d = signedInDevice(t, s.URL)
	d.claims = claims
	if n := s.count(t, "api_keys"); n != 0 {
		t.Errorf("there are %d keys", n)
	}
	if after := d.ask("uploads").body; after != before {
		t.Errorf("the Upload has changed:\n%s\n%s", before, after)
	}
	state := d.continueUpload(id, chunkSize, content)
	if state.File == nil || !state.File.HasPassword || state.File.MaxDownloads != 4 || state.File.ExpiresAt == "" {
		t.Errorf("got %+v", state.File)
	}
	d.expectContent(state, content)
	d.createKey("x")
	expectIntact(t, dir)
}
