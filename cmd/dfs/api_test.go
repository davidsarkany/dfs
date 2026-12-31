package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	urlpath "path"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// What the endpoints get.
type (
	signInBody struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	passwordBody struct {
		Current string `json:"current"`
		New     string `json:"new"`
		Repeat  string `json:"repeat"`
	}
	keyBody struct {
		Name string `json:"name"`
	}
	newPasswordBody struct {
		Password string `json:"password"`
	}
	newUserBody struct {
		Username string `json:"username"`
		Password string `json:"password"`
		IsAdmin  bool   `json:"is_admin"`
	}
	userLimitsBody struct {
		MaxStorage    any `json:"max_storage"`
		MaxFileSize   any `json:"max_file_size"`
		MaxExpiryDays any `json:"max_expiry_days"`
	}
	limitsBody struct {
		Expiry       string `json:"expiry"`
		ExpiryDays   any    `json:"expiry_days"`
		MaxDownloads any    `json:"max_downloads"`
		Latest       any    `json:"latest,omitempty"` // for "longest"
	}
)

// problem is the error in an answer.
type problem struct {
	Code, Message    string
	Minutes          int
	RetryAfter       int `json:"retry_after"`
	Minimum, Maximum int64
	Latest           string
}

// request is one that a test sends to an endpoint, see device.api.
type request struct {
	method, path string
	body         any
}

// api sends a request to an endpoint, like the page of the device does. The path is what
// comes after /api/v1/. The body is a text, or something that becomes JSON, or nil.
func (d *device) api(method, path string, body any, headers ...string) page {
	d.t.Helper()
	return d.do(d.apiRequest(method, path, body, headers...))
}

// ask gets something from an endpoint.
func (d *device) ask(path string, headers ...string) page {
	d.t.Helper()
	return d.api(http.MethodGet, path, nil, headers...)
}

func (d *device) apiRequest(method, path string, body any, headers ...string) *http.Request {
	d.t.Helper()
	isForAnybody := path == "session" && method != http.MethodDelete
	if !isForAnybody && !strings.Contains(path, "user=") {
		separator := "?"
		if strings.Contains(path, "?") {
			separator = "&"
		}
		path += separator + "user=" + d.userID()
	}
	r := d.request(method, "/api/v1/"+path, nil)
	if text, ok := body.(string); ok {
		r = must(http.NewRequest(method, r.URL.String(), strings.NewReader(text)))
	} else if body != nil {
		r = must(http.NewRequest(method, r.URL.String(), strings.NewReader(string(must(json.Marshal(body))))))
	}
	if d.address != "" {
		r.Header.Set("X-Forwarded-For", d.address)
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		r.Header.Set("Origin", d.base)
	}
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	return r
}

// decode reads the JSON of an answer.
func decode(t *testing.T, p page, into any) {
	t.Helper()
	if got := p.Header.Get("Content-Type"); got != "application/json" {
		t.Fatalf("got %s with %q\n%s", p.Status, got, p.body)
	}
	if err := json.Unmarshal([]byte(p.body), into); err != nil {
		t.Fatalf("%s: %v in %q", p.Status, err, p.body)
	}
}

// expectDone expects the answer to a change, which says nothing else.
func expectDone(t *testing.T, p page) {
	t.Helper()
	if p.StatusCode != http.StatusNoContent || p.body != "" {
		t.Fatalf("got %s, want 204\n%s", p.Status, p.body)
	}
}

func expectCreated(t *testing.T, p page) {
	t.Helper()
	var created struct{ ID int64 }
	decode(t, p, &created)
	if p.StatusCode != http.StatusCreated || created.ID <= 0 {
		t.Fatalf("got %s, want 201 with an ID\n%s", p.Status, p.body)
	}
}

// expectProblem expects an error in the form that all endpoints have in common.
func expectProblem(t *testing.T, p page, status int, code string) problem {
	t.Helper()
	var answer struct{ Error problem }
	decode(t, p, &answer)
	if p.StatusCode != status || answer.Error.Code != code || answer.Error.Message == "" || strings.Contains(answer.Error.Message, "%!") {
		t.Errorf("got %s, want %d with %q\n%s", p.Status, status, code, p.body)
	}
	if p.Header.Get("Cache-Control") != "no-store" || !strings.Contains(p.Header.Get("Vary"), "Accept-Language") || !strings.Contains(p.Header.Get("Vary"), "Cookie") {
		t.Errorf("the headers are %v", p.Header)
	}
	return answer.Error
}

// expectSameAnswer expects that two answers cannot be told apart.
func expectSameAnswer(t *testing.T, name string, got, want page) {
	t.Helper()
	got.Header.Del("Date")
	want.Header.Del("Date")
	if want.StatusCode != http.StatusNotFound || got.StatusCode != want.StatusCode || got.body != want.body || fmt.Sprint(got.Header) != fmt.Sprint(want.Header) {
		t.Errorf("%s, %s %s: %s\n%v\n%s", name, got.Request.Method, got.Request.URL, got.Status, got.Header, got.body)
	}
}

type listedFile struct {
	ID, Name       string
	OwnerID        int64 `json:"owner_id"`
	Size           int64
	Link           string
	DirectLink     string `json:"direct_link"`
	UploadedAt     string `json:"uploaded_at"`
	Downloads      int64
	LastDownloadAt string `json:"last_download_at"`
	ExpiresAt      string `json:"expires_at"`
	MaxDownloads   int64  `json:"max_downloads"`
	HasPassword    bool   `json:"has_password"`
	ExpiredAt      string `json:"expired_at"`
	RemoveAt       string `json:"remove_at"`
	ContentMissing bool   `json:"content_missing"`
}

type fileList struct {
	Files      []listedFile
	Sort       string
	Used, Free int64
}

// files is the list of the User's own Files.
func (d *device) files() (list fileList) {
	d.t.Helper()
	p := d.ask("files")
	if decode(d.t, p, &list); p.StatusCode != http.StatusOK || list.Files == nil {
		d.t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return list
}

func (d *device) expectNoFiles() {
	d.t.Helper()
	if list := d.files(); len(list.Files) != 0 || list.Used != 0 {
		d.t.Fatalf("there are Files: %+v", list)
	}
}

// row is what the list says about the File name, in the words of the page.
func (d *device) row(name string) string {
	d.t.Helper()
	list := d.files().Files
	at := slices.IndexFunc(list, func(f listedFile) bool { return f.Name == name })
	if at < 0 {
		d.t.Fatalf("%s is not in the list: %+v", name, list)
	}
	f := list[at]
	when := func(value string) string { return inList(must(time.Parse(time.RFC3339, value))) }
	var row strings.Builder
	say := func(isTrue bool, format string, args ...any) {
		if isTrue {
			fmt.Fprintf(&row, " "+format, args...)
		}
	}
	row.WriteString(name)
	if f.ExpiredAt != "" {
		say(true, "Expired: %s. Removed for good after: %s", when(f.ExpiredAt), when(f.RemoveAt))
	}
	say(f.HasPassword, "Protected by a Download Password.")
	say(true, "%s %s File Limits:", sizeInList(f.Size), when(f.UploadedAt))
	if f.ExpiresAt != "" {
		say(true, "Expires: %s", when(f.ExpiresAt))
	}
	say(f.MaxDownloads > 0, "Downloads: at most %d", f.MaxDownloads)
	say(f.ExpiresAt == "" && f.MaxDownloads == 0, "None")
	say(true, "Downloads: %d", f.Downloads)
	if f.LastDownloadAt != "" {
		say(true, "Last: %s", when(f.LastDownloadAt))
	}
	return row.String()
}

func (d *device) fileID(name string) string {
	d.t.Helper()
	for _, f := range d.files().Files {
		if f.Name == name {
			return f.ID
		}
	}
	d.t.Fatalf("%s is not in the list", name)
	return ""
}

// listedUpload is one in the list of unfinished Uploads.
type listedUpload struct {
	uploadState
	Name string
	Size int64
}

func (d *device) uploads() []listedUpload {
	d.t.Helper()
	var list struct{ Uploads []listedUpload }
	p := d.ask("uploads")
	if decode(d.t, p, &list); p.StatusCode != http.StatusOK || list.Uploads == nil {
		d.t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return list.Uploads
}

// unfinished describes the unfinished Uploads, in the words of the page. It is empty if
// there is none.
func (d *device) unfinished() string {
	d.t.Helper()
	var list strings.Builder
	for _, u := range d.uploads() {
		fmt.Fprintf(&list, "%s %s: %s of %s", u.ID, u.Name, sizeInList(u.Received), sizeInList(u.Size))
		if u.Limits.ExpiryDays > 0 {
			fmt.Fprintf(&list, " · Days until expiry: %d", u.Limits.ExpiryDays)
		}
		if u.Limits.MaxDownloads > 0 {
			fmt.Fprintf(&list, " · Maximum number of Downloads: %d", u.Limits.MaxDownloads)
		}
		if u.HasPassword {
			list.WriteString(" · Protected by a Download Password.")
		}
		list.WriteString("\n")
	}
	return list.String()
}

type listedUser struct {
	ID           int64
	Username     string
	IsAdmin      bool `json:"is_admin"`
	IsDisabled   bool `json:"is_disabled"`
	Files        int64
	FilesSize    int64 `json:"files_size"`
	Uploads      int64
	ReservedSize int64 `json:"reserved_size"`
	Limits       userLimits
}

// String describes the User in the words of the page.
func (u listedUser) String() string {
	role, state := "User", "Active"
	if u.IsAdmin {
		role = "Admin"
	}
	if u.IsDisabled {
		state = "Disabled"
	}
	return fmt.Sprintf("%s %s %s Files: %d (%s) Unfinished uploads: %d (%s)",
		u.Username, role, state, u.Files, sizeInList(u.FilesSize), u.Uploads, sizeInList(u.ReservedSize))
}

// sizeInList writes a size like the page.
func sizeInList(size int64) string {
	value, unit := float64(size), "B"
	for _, larger := range []string{"KB", "MB"} {
		if value >= 1024 {
			value, unit = value/1024, larger
		}
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", value), ".0") + " " + unit
}

func rfc3339(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// endpoint is one of all that there are, with a request that would do something.
type endpoint struct {
	request
	isAboutUsers bool
	isMissing    string // the path of the same for something that does not exist
}

func (r request) String() string { return r.method + " " + r.path }

// allEndpoints must have every route of the server.
func allEndpoints(file, upload, key, user string) []endpoint {
	const long = "another long password"
	return []endpoint{
		{request{"GET", "session", nil}, false, ""},
		{request{"DELETE", "session", nil}, false, ""},
		{request{"PUT", "password", passwordBody{adminPassword, long, long}}, false, ""},
		{request{"GET", "allowance", nil}, false, ""},
		{request{"GET", "uploads", nil}, false, ""},
		{request{"POST", "uploads", startBody("new")}, false, ""},
		{request{"GET", "uploads/" + upload, nil}, false, "uploads/x"},
		{request{"PUT", "uploads/" + upload + "?offset=0&sha256=" + hashOf("x"), "x"}, false, "uploads/x?offset=0&sha256=" + hashOf("x")},
		{request{"DELETE", "uploads/" + upload, nil}, false, "uploads/x"},
		{request{"PUT", "upload/new", "x"}, false, ""},
		{request{"GET", "keys", nil}, false, ""},
		{request{"POST", "keys", keyBody{"new"}}, false, ""},
		{request{"DELETE", "keys/" + key, nil}, false, "keys/999"},
		{request{"GET", "files", nil}, false, ""},
		{request{"GET", "files/" + file, nil}, false, "files/neverWas"},
		{request{"DELETE", "files/" + file, nil}, false, "files/neverWas"},
		{request{"PUT", "files/" + file + "/limits", limitsBody{"never", "", 3, nil}}, false, "files/neverWas/limits"},
		{request{"PUT", "files/" + file + "/password", newPasswordBody{filePassword}}, false, "files/neverWas/password"},
		{request{"DELETE", "files/" + file + "/password", nil}, false, "files/neverWas/password"},
		{request{"GET", "users", nil}, true, ""},
		{request{"POST", "users", newUserBody{"new", userPassword, false}}, true, ""},
		{request{"GET", user, nil}, true, "users/999"},
		{request{"PATCH", user, `{"is_disabled": true}`}, true, "users/999"},
		{request{"DELETE", user + "?files=0", nil}, true, "users/999?files=0"},
		{request{"GET", user + "/files", nil}, true, "users/999/files"},
		{request{"PUT", user + "/password", newPasswordBody{long}}, true, "users/999/password"},
		{request{"PUT", user + "/limits", userLimitsBody{"1GB", "1MB", 3}}, true, "users/999/limits"},
	}
}

// The table above would be worth nothing if a route was missing.
func TestTableHasEveryEndpoint(t *testing.T) {
	var got []string
	for _, e := range allEndpoints("{id}", "{id}", "{id}", "users/{id}") {
		path, _, _ := strings.Cut(strings.Replace(e.path, "upload/new", "upload/{name}", 1), "?")
		got = append(got, e.method+" "+path)
	}
	want := []string{"POST session"} // for everybody, see the tests of it
	for _, match := range regexp.MustCompile(`(?m)^\t\t"([A-Z]+ [a-z{}/]+)": +s\.`).FindAllStringSubmatch(string(must(os.ReadFile("../../internal/server/server.go"))), -1) {
		want = append(want, match[1])
	}
	got = append(got, "POST session")
	slices.Sort(got)
	slices.Sort(want)
	if got, want := slices.Compact(got), slices.Compact(want); !slices.Equal(got, want) || len(want) != 28 {
		t.Errorf("the table has\n%q\nbut the server\n%q", got, want)
	}
}

func TestEveryEndpoint(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve", "User")
	nobody := newDevice(t, s.URL)
	nobody.user = admin.userID() // like a page that is still open
	file := admin.upload("x", "content").File.ID
	upload := admin.startUpload("half", 100).ID
	key := admin.createKey("script").id
	state := func() string {
		return admin.ask("session").body + admin.ask("uploads").body + admin.ask("users").body + admin.ask("keys").body +
			regexp.MustCompile(`"free":\d+`).ReplaceAllString(admin.ask("files").body, "")
	}
	before := state()
	for _, e := range allEndpoints(file, upload, key, user) {
		separator := "?"
		if strings.Contains(e.path, "?") {
			separator = "&"
		}
		send := func(d *device, user string, headers ...string) page {
			return d.api(e.method, e.path+separator+user, e.body, headers...)
		}
		mine := "user=" + admin.userID()
		if e.path != "session" || e.method != http.MethodDelete { // signing out is always possible
			for _, lang := range []string{"en", "hu"} {
				got := expectProblem(t, send(nobody, mine, "Accept-Language", lang), http.StatusUnauthorized, "signed-out")
				if want := map[string]string{"en": "You are signed out. Please sign in again.", "hu": "Ön kijelentkezett. Kérjük, jelentkezzen be újra."}[lang]; got.Message != want {
					t.Errorf("%v says %q in %s", e, got.Message, lang)
				}
			}
		}
		if e.method != http.MethodGet {
			p := send(admin, mine, "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site")
			expectProblem(t, p, http.StatusForbidden, "cross-site")
		}
		if e.path != "session" || e.method != http.MethodGet { // that says who it is
			for _, user := range []string{"user=", "user=" + eve.userID(), "user=x", "other&user=" + eve.userID() + "&" + mine} {
				expectProblem(t, send(admin, user), http.StatusPreconditionFailed, "other-user")
			}
		}
		if e.isAboutUsers {
			expectSameAnswer(t, "ordinary User", send(eve, "user="+eve.userID()), eve.api(e.method, "nothing", nil))
		}
		if e.isMissing != "" {
			code := "not-available"
			if strings.HasPrefix(e.path, "uploads/") {
				code = "no-upload"
			}
			expectProblem(t, admin.api(e.method, e.isMissing, e.body), http.StatusNotFound, code)
			if !e.isAboutUsers { // of somebody else is like not there
				if got, want := eve.api(e.method, e.path, e.body), eve.api(e.method, e.isMissing, e.body); got.StatusCode != http.StatusNotFound || got.body != want.body {
					t.Errorf("%v: another User gets %s\n%s", e, got.Status, got.body)
				}
			}
		}
	}
	if after := state(); after != before {
		t.Errorf("something has changed:\n%s\n%s", before, after)
	}
}

func TestWhatIsNoEndpoint(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	for _, r := range []request{
		{"GET", "/api/v1", nil}, {"GET", "/api/v1/", nil}, {"GET", "/api/v1/nothing", nil}, {"POST", "/api/v1/nothing", nil},
		{"GET", "/api/v1/session/x", nil}, {"POST", "/api/v1/files", nil}, {"PUT", "/api/v1/session", nil}, {"PATCH", "/api/v1/files/x", nil},
		{"GET", "/api/v1/files/", nil}, {"GET", "/api/v1/password", nil}, {"DELETE", "/api/v1/uploads", nil},
		{"GET", "/api/v1//files", nil}, {"PUT", "/api/v1/files/../files", nil},
	} {
		for name, d := range map[string]*device{"signed in": d, "signed out": newDevice(t, d.base)} {
			if got := expectProblem(t, d.send(r.method, r.path, nil), http.StatusNotFound, "not-available"); got.Message != "This page does not exist or is no longer available." {
				t.Errorf("%s, %v: %q", name, r, got.Message)
			}
		}
	}
	// The addresses of earlier forms and Uploads do nothing any more.
	for _, r := range []request{{"POST", "/-/sign-in", nil}, {"POST", "/-/sign-out", nil}, {"POST", "/-/users", nil}, {"POST", "/-/uploads", nil},
		{"GET", "/-/uploads/x", nil}, {"POST", "/-/files/x/delete", nil}, {"GET", "/-/files/x/limits", nil}, {"GET", "/-/files/x/password", nil}, {"GET", "/api/v2/session", nil}} {
		expectPage(t, d.send(r.method, r.path, nil), http.StatusNotFound, "<h1>Not available</h1>")
	}
}

// The numbers in errors that a program needs.
func TestNumbersInProblems(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.DownloadPasswordMinLength = 4 })
	s.stopClock()
	d := signedInDevice(t, s.URL)
	file := d.upload("x", "content").File.ID
	expect := func(p page, status int, code string, want problem) {
		t.Helper()
		got := expectProblem(t, p, status, code)
		if want.Code, want.Message = got.Code, got.Message; got != want {
			t.Errorf("%s: got %+v, want %+v", code, got, want)
		}
	}
	expect(d.changePassword(adminPassword, "short", "short"), http.StatusUnprocessableEntity, "password-length", problem{Minimum: 12, Maximum: 128})
	expect(d.changePassword("wrong", "short", "short"), http.StatusUnprocessableEntity, "wrong-password", problem{})
	expect(d.changePassword(adminPassword, "short", "other"), http.StatusUnprocessableEntity, "passwords-differ", problem{})
	expect(d.changeDownloadPassword(file, "x"), http.StatusUnprocessableEntity, "download-password-length", problem{Minimum: 4, Maximum: 128})
	expect(d.api(http.MethodPost, "uploads", startBody("x", "password", "x")), http.StatusUnprocessableEntity, "download-password-length", problem{Minimum: 4, Maximum: 128})
	expect(d.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": maxFileSize + 1, "modified": 1}), http.StatusRequestEntityTooLarge, "too-large", problem{Maximum: maxFileSize})
	expect(d.api(http.MethodPost, "uploads", startBody("x", "expiry_days", "0")), http.StatusUnprocessableEntity, "bad-expiry-days", problem{Minimum: 1, Maximum: 36500})
	other := newDevice(t, s.URL)
	expectWrongSignIns(t, other, adminName, 4) // the wrong password above counts too
	s.wait(30 * time.Second)
	p := other.signIn(adminName, adminPassword)
	expect(p, http.StatusTooManyRequests, "wait-for-password", problem{Minutes: 15, RetryAfter: 14*60 + 30})
	if got := p.Header.Get("Retry-After"); got != "870" {
		t.Errorf("Retry-After is %q", got)
	}
}

// keysOf returns the names of everything in an object, with those in objects inside.
func keysOf(t *testing.T, object any) string {
	t.Helper()
	var keys []string
	for key, value := range object.(map[string]any) {
		if inner, ok := value.(map[string]any); ok {
			key += "{" + keysOf(t, inner) + "}"
		} else if list, ok := value.([]any); ok && len(list) > 0 {
			key += "[" + keysOf(t, list[0]) + "]"
		}
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return strings.Join(keys, " ")
}

// The answers say exactly this and nothing else, for example no hash of a password, no
// SHA-256 and no claim of another window.
func TestWhatAnswersContain(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	_, user := admin.addUser("eve", "User")
	file := admin.uploadWithPassword("x", filePassword).File
	admin.setLimits(file.ID, "1", "1")
	admin.setUserLimits(user, "1GB", "1MB", 3)
	recipient := newDevice(t, s.URL)
	expectPage(t, recipient.get(path(t, file.DirectLink), basic(filePassword)...), http.StatusOK, "content")
	s.wait(48 * time.Hour)
	upload := admin.startWith("half", "password", filePassword, "expiry_days", "3", "max_downloads", "4").ID
	admin.putChunk(upload, 0, "con")

	const aFile = "direct_link downloads expired_at expires_at has_password id last_download_at link max_downloads name owner_id remove_at size uploaded_at"
	const aUser = "files files_size id is_admin is_disabled limits{max_expiry_days max_file_size max_storage} reserved_size uploads username"
	const anUpload = "has_password id limits{expiry_days max_downloads} received remove_at"
	for path, want := range map[string]string{
		"session": "settings{chunk_size default_limits{} download_password_min_length max_download_limit max_expiry_days max_file_size password_max_length password_min_length} " +
			"user{id is_admin username}",
		"files":             "files[" + aFile + "] free sort used",
		"files/" + file.ID:  aFile,
		"uploads":           "uploads[" + strings.Replace(anUpload, "received remove_at", "name received remove_at size", 1) + "]",
		"uploads/" + upload: anUpload,
		"users":             "users[" + strings.Replace(aUser, "{max_expiry_days max_file_size max_storage}", "{}", 1) + "]", // the first one is the Admin
		"allowance":         "chunk_size default_limits{} max_file_size reserved_size used",
		user:                aUser,
	} {
		p := admin.ask(path)
		var got map[string]any
		decode(t, p, &got)
		if keys := keysOf(t, got); p.StatusCode != http.StatusOK || keys != want {
			t.Errorf("%s: %s with\n%s, want\n%s", path, p.Status, keys, want)
		}
		if p.Header.Get("Cache-Control") != "no-store" || p.Header.Get("Vary") != "Accept-Language, Cookie, Authorization" ||
			p.Header.Get("Referrer-Policy") != "same-origin" || !strings.Contains(p.Header.Get("X-Robots-Tag"), "noindex") || p.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: the headers are %v", path, p.Header)
		}
	}
	// What does not apply is not there.
	plain := admin.upload("plain", "x").File.ID
	var got map[string]any
	decode(t, admin.ask("files/"+plain), &got)
	if keys := keysOf(t, got); keys != "direct_link downloads id link name owner_id size uploaded_at" {
		t.Errorf("a File without anything has %s", keys)
	}
}

// allPages are those that need JavaScript, with those about a User.
func allPages(user string) []string {
	return []string{"/-/", "/-/sign-in", "/-/password", "/-/keys", "/-/users", "/-/" + user, "/-/" + user + "/files", "/-/" + user + "/password", "/-/" + user + "/limits", "/-/" + user + "/delete"}
}

// What a page shows comes from the endpoints. So everybody gets the same page, whether they
// are signed in or not, and whether what it is about exists or not.
func TestPagesHaveNoData(t *testing.T) {
	s := startService(t)
	nobody := newDevice(t, s.URL)
	before := map[string][]string{}
	for _, lang := range []string{"en", "hu"} {
		for _, path := range allPages("users/99999") {
			before[lang] = append(before[lang], nobody.get(path, "Accept-Language", lang).body)
		}
	}

	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve-with-a-name", "User")
	file := eve.uploadWithPassword("secret plans", filePassword).File
	eve.setLimits(file.ID, "1234", "4321")
	eve.startHalf(s.dataDir, "half a secret")
	s.forwardFrom("172.18.0.1:4000") // Admins now have a warning
	for i, path := range slices.Concat(allPages(user), allPages(user)) {
		lang, i := "en", i
		if n := len(before[lang]); i >= n {
			lang, i = "hu", i-n
		}
		want := before[lang][i]
		for name, d := range map[string]*device{"nobody": nobody, "Admin": admin, "User": eve} {
			p := d.get(path, "Accept-Language", lang)
			if p.StatusCode != http.StatusOK || p.body != want {
				t.Errorf("%s for %s: %s\n%s\nwant:\n%s", path, name, p.Status, p.body, want)
			}
			if p.Header.Get("Set-Cookie") != "" || p.Header.Get("Cache-Control") != "no-store" || !strings.Contains(p.Header.Get("Vary"), "Accept-Language") {
				t.Errorf("%s for %s has the headers %v", path, name, p.Header)
			}
		}
		text := map[string]string{"en": "This page needs JavaScript.", "hu": "Ehhez az oldalhoz JavaScript szükséges."}[lang]
		if !strings.Contains(want, `<noscript><p class="error">`+text) {
			t.Errorf("%s does not say that it needs JavaScript:\n%s", path, want)
		}
	}
}

// The Download Page and messages need no script, and have none.
func TestLinksWorkWithoutScript(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	file := d.upload("x", "content").File
	recipient := newDevice(t, s.URL)
	for _, p := range []page{recipient.get(path(t, file.Link)), recipient.get("/missing"), d.get(path(t, file.Link))} {
		if strings.Contains(p.body, "<script") || strings.Contains(p.body, "noscript") || strings.Contains(p.body, `<nav`) || !strings.Contains(p.body, "<h1>") || strings.Contains(p.body, "style=") {
			t.Errorf("got %s\n%s", p.Status, p.body)
		}
	}
}

// Browsers keep modules for good, by the version in their address, and those that one
// imports have the same.
func TestScripts(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	body := d.get("/-/").body
	main := regexp.MustCompile(`<script type="module" src="([^"]+)"></script>`).FindStringSubmatch(body)
	if main == nil || strings.Count(body, "<script") != 1 {
		t.Fatalf("the page has not exactly one script:\n%s", body)
	}
	seen := map[string]bool{}
	var visit func(address string)
	visit = func(address string) {
		if seen[address] {
			return
		}
		seen[address] = true
		p := d.get(address)
		if p.StatusCode != http.StatusOK || !strings.HasPrefix(p.Header.Get("Content-Type"), "text/javascript") || !strings.Contains(p.Header.Get("Cache-Control"), "immutable") {
			t.Fatalf("%s: %s, %v", address, p.Status, p.Header)
		}
		if strings.Contains(p.body, "innerHTML") || strings.Contains(p.body, "insertAdjacentHTML") || strings.Contains(p.body, "DOMParser") {
			t.Errorf("%s makes HTML from text", address)
		}
		for _, match := range regexp.MustCompile(`(?m)^import .* from "(\./[^"]+)";$`).FindAllStringSubmatch(p.body, -1) {
			visit(urlpath.Join(urlpath.Dir(address), match[1]))
		}
	}
	visit(main[1])
	for _, match := range regexp.MustCompile(`<link rel="modulepreload" href="([^"]+)">`).FindAllStringSubmatch(body, -1) {
		if !seen[match[1]] {
			t.Errorf("%s is loaded but not used", match[1])
		}
		delete(seen, match[1])
	}
	if len(seen) != 0 {
		t.Errorf("the page does not announce %v", seen)
	}
	old := d.get(regexp.MustCompile(`static/\w+/`).ReplaceAllString(main[1], "static/old/"))
	if old.StatusCode != http.StatusOK || old.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("a page from before an upgrade gets %s, %v", old.Status, old.Header)
	}
	if p := d.get(urlpath.Dir(main[1]) + "/nothing.js"); p.StatusCode != http.StatusNotFound || strings.Contains(p.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("what is not there: %s, %v", p.Status, p.Header)
	}
}
