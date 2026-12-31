package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

const (
	adminName     = "david"
	adminPassword = "correct horse battery"
	maxFileSize   = 8 << 20
	chunkSize     = 1 << 20
)

// service is a running server with one Admin and a clock the test can move.
type service struct {
	*httptest.Server
	dataDir string
	ahead   atomic.Int64 // how far the clock has been moved, in nanoseconds
	stopped atomic.Pointer[time.Time]
	nextIDs chan string // proposed for new Files before random ones
	closed  sync.Map    // by the address of the client: connections whose last request has ended

	// These do what a real server does by itself regularly.
	RemoveAbandonedUploads func()
	ForgetRecipients       func()
	RemoveExpiredFiles     func()
	TakeDailySnapshot      func()

	CheckContent func() // a real server does it once, when it starts
	Stop         func() // so that another one can start in the same directory, or a restore
}

func (s *service) wait(d time.Duration) { s.ahead.Add(int64(d)) }

// stopClock is for tests of exact times: from now on, only wait moves the clock.
func (s *service) stopClock() {
	now := time.Now()
	s.stopped.Store(&now)
}

func (s *service) now() time.Time {
	now := time.Now()
	if stopped := s.stopped.Load(); stopped != nil {
		now = *stopped
	}
	return now.Add(time.Duration(s.ahead.Load()))
}

func startService(t *testing.T) *service {
	t.Helper()
	return startServiceIn(t, t.TempDir(), "", 0)
}

// startServiceIn uses the test server's own address if baseURL is empty. There can already be an
// Admin in dataDir, from a service that has been stopped.
func startServiceIn(t *testing.T, dataDir, baseURL string, minFree int64, changes ...func(*server.Config)) *service {
	t.Helper()
	s := &service{dataDir: dataDir, nextIDs: make(chan string, 10)}
	if _, stderr, err := command(s.dataDir, adminPassword+"\n", "create-admin", adminName); err != nil && !strings.Contains(stderr, "an Admin already exists") {
		t.Fatalf("create-admin: %s", stderr)
	}
	st, err := store.OpenForServer(t.Context(), s.dataDir, slog.New(slog.NewTextHandler(t.Output(), nil)))
	if err != nil {
		t.Fatal(err)
	}
	closeStore := sync.OnceFunc(func() { st.Close() })
	t.Cleanup(closeStore)

	s.Server = httptest.NewUnstartedServer(nil)
	if baseURL == "" {
		baseURL = "http://" + s.Listener.Addr().String()
	}
	base, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := server.Config{
		Store:       st,
		BaseURL:     base,
		MaxFileSize: maxFileSize,
		ChunkSize:   chunkSize,
		MinFree:     minFree,
		UploadTTL:   24 * time.Hour,
		NewFileID: func() string {
			select {
			case id := <-s.nextIDs:
				return id
			default:
				return store.NewFileID(8)
			}
		},
		Log: slog.New(slog.NewTextHandler(t.Output(), nil)),
		Now: s.now,

		ExpiredFileTTL: 7 * 24 * time.Hour,

		DownloadPasswordMinLength: 8,

		LinkMaxMisses: 100,
		LinkWait:      10 * time.Minute,
		MaxSignIns:    50,
		FormTimeout:   10 * time.Second,
		UploadPause:   10 * time.Minute,
	}
	for _, change := range changes {
		change(&cfg)
	}
	handler, err := server.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s.Config.Handler = handler
	s.Config.DisableGeneralOptionsHandler = true // like the real server
	s.Config.ConnState = func(conn net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew: // an earlier connection can have had the same address
			s.closed.Delete(conn.RemoteAddr().String())
		case http.StateClosed: // Go says so only after the handler has returned
			s.closed.Store(conn.RemoteAddr().String(), true)
		}
	}
	s.RemoveAbandonedUploads = func() { handler.RemoveAbandonedUploads(t.Context()) }
	s.ForgetRecipients = func() { handler.ForgetRecipients(t.Context()) }
	s.RemoveExpiredFiles = func() { handler.RemoveExpiredFiles(t.Context()) }
	s.TakeDailySnapshot = func() { handler.TakeDailySnapshot(t.Context()) }
	s.CheckContent = func() { handler.CheckContent(t.Context()) }
	s.Start()
	t.Cleanup(s.Close)
	s.Stop = func() {
		s.Close()
		closeStore()
	}
	return s
}

// command runs one of the program's commands against dataDir.
func command(dataDir, stdin string, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	getenv := func(name string) string {
		if name == "DFS_DATA_DIR" {
			return dataDir
		}
		return ""
	}
	err = run(context.Background(), args, getenv, strings.NewReader(stdin), &out, &errOut)
	return out.String(), errOut.String(), err
}

// device is a browser: it keeps cookies and says where its requests come from.
type device struct {
	t      *testing.T
	base   string
	http   http.Client
	claims map[string]string // on Uploads, by ID
	user   string            // see userID

	address string // sent by the proxy, if the server trusts it; see startBehindProxy
}

func newDevice(t *testing.T, base string) *device {
	jar, _ := cookiejar.New(nil)
	return &device{t: t, base: base, claims: map[string]string{}, http: http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type page struct {
	*http.Response
	body string
}

// send makes a request; headers are name, value pairs.
func (d *device) send(method, path string, form url.Values, headers ...string) page {
	d.t.Helper()
	return d.do(d.request(method, path, form, headers...))
}

func (d *device) do(r *http.Request) page {
	d.t.Helper()
	resp, err := d.http.Do(r)
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	return page{resp, string(must(io.ReadAll(resp.Body)))}
}

func (d *device) request(method, path string, form url.Values, headers ...string) *http.Request {
	d.t.Helper()
	req, err := http.NewRequest(method, d.base+path, strings.NewReader(form.Encode()))
	if err != nil {
		d.t.Fatal(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", d.base)
	}
	if d.address != "" {
		req.Header.Set("X-Forwarded-For", d.address)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	return req
}

func (d *device) get(path string, headers ...string) page {
	d.t.Helper()
	return d.send(http.MethodGet, path, nil, headers...)
}

func (d *device) signIn(username, password string) page {
	d.t.Helper()
	p := d.api(http.MethodPost, "session", signInBody{username, password})
	if p.StatusCode == http.StatusNoContent {
		d.user = "" // the browser opens the next page
	}
	return p
}

// signInRequest is for tests that send it in another goroutine, where they must not
// fail.
func (d *device) signInRequest(username, password string) *http.Request {
	return d.apiRequest(http.MethodPost, "session", signInBody{username, password})
}

func (d *device) signOut() page {
	d.t.Helper()
	return d.api(http.MethodDelete, "session", nil)
}

func (d *device) changePassword(current, new, repeat string) page {
	d.t.Helper()
	return d.api(http.MethodPut, "password", passwordBody{current, new, repeat})
}

// signedInDevice returns a device on which the Admin has just signed in.
func signedInDevice(t *testing.T, base string) *device {
	t.Helper()
	d := newDevice(t, base)
	expectDone(t, d.signIn(adminName, adminPassword))
	expectSignedIn(t, d)
	return d
}

func expectRedirect(t *testing.T, p page, to string) {
	t.Helper()
	if p.StatusCode != http.StatusSeeOther || p.Header.Get("Location") != to {
		t.Fatalf("got %s to %q, want a redirect to %q", p.Status, p.Header.Get("Location"), to)
	}
}

func expectPage(t *testing.T, p page, status int, text string) {
	t.Helper()
	if p.StatusCode != status || !strings.Contains(p.body, text) {
		t.Fatalf("got %s, want %d with %q in:\n%s", p.Status, status, text, p.body)
	}
}

func expectSignedIn(t *testing.T, d *device) {
	t.Helper()
	expectPage(t, d.ask("session"), http.StatusOK, `"username":"`+adminName+`"`)
}

func expectSignedOut(t *testing.T, d *device) {
	t.Helper()
	expectPage(t, d.ask("session"), http.StatusUnauthorized, `"code":"signed-out"`)
}

func TestSignInAndOut(t *testing.T) {
	s := startService(t)
	d := newDevice(t, s.URL)
	expectRedirect(t, d.get("/"), "/-/")
	expectSignedOut(t, d)
	expectPage(t, d.get("/-/sign-in"), http.StatusOK, `name="password"`)

	expectDone(t, d.signIn(adminName, adminPassword))
	expectSignedIn(t, d)

	cookies := d.http.Jar.Cookies(must(url.Parse(s.URL)))
	expectDone(t, d.signOut())
	if left := d.http.Jar.Cookies(must(url.Parse(s.URL))); len(left) != 0 {
		t.Errorf("the browser still has %v", left)
	}
	expectSignedOut(t, d)

	// The old cookie is worthless, not just forgotten by the browser.
	d.http.Jar.SetCookies(must(url.Parse(s.URL)), cookies)
	expectSignedOut(t, d)
	expectDone(t, d.signOut()) // that is no error, for example in a second window
}

// A page that was made for somebody else must not sign out who is signed in now.
func TestSignOutOnPageOfAnotherUser(t *testing.T) {
	s := startService(t)
	s.secondUser(t)
	d := signedInDevice(t, s.URL)
	d.userID()
	old := d.anotherWindow()
	expectDone(t, d.signIn("eve", adminPassword))
	expectPage(t, old.signOut(), http.StatusPreconditionFailed, "reload")
	expectPage(t, d.ask("session"), http.StatusOK, `"username":"eve"`)
	expectDone(t, d.signOut())
}

func TestSignInIgnoresCaseOfUsername(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	expectDone(t, d.signIn("David", adminPassword))
}

func TestSignInRefused(t *testing.T) {
	s := startService(t)
	for name, given := range map[string][2]string{
		"wrong password":  {adminName, "wrong password"},
		"empty password":  {adminName, ""},
		"other case":      {adminName, strings.ToUpper(adminPassword)},
		"unknown User":    {"nobody", adminPassword},
		"nothing entered": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			d := newDevice(t, s.URL)
			p := d.signIn(given[0], given[1])
			expectPage(t, p, http.StatusUnauthorized, "Wrong username or password.")
			if p.Header.Get("Set-Cookie") != "" {
				t.Error("a cookie was set")
			}
			expectSignedOut(t, d)
		})
	}
}

// Neither the username, which can be a password by mistake, nor the password comes back.
func TestSignInAnswerHasNothingThatWasEntered(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	p := d.signIn(`"><script>alert(1)</script>`, "wrong password")
	expectPage(t, p, http.StatusUnauthorized, "Wrong username")
	if strings.Contains(p.body, "script") || strings.Contains(p.body, "wrong password") {
		t.Errorf("the answer is %s", p.body)
	}
}

func TestOversizedBodies(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	huge := strings.Repeat("x", 1<<20)
	expectPage(t, d.changePassword(adminPassword, huge, huge), http.StatusUnprocessableEntity, "12 to 128 characters")
	expectPage(t, newDevice(t, d.base).signIn(adminName, huge), http.StatusUnauthorized, "Wrong username or password.")
}

func TestSigningInAgainEndsThePreviousSignIn(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	old := d.http.Jar.Cookies(must(url.Parse(s.URL)))
	expectDone(t, d.signIn(adminName, adminPassword))

	other := newDevice(t, s.URL)
	other.http.Jar.SetCookies(must(url.Parse(s.URL)), old)
	expectSignedOut(t, other)
}

func TestSignInExpiresAfter30DaysWithoutUse(t *testing.T) {
	const day = 24 * time.Hour
	s := startService(t)
	d := signedInDevice(t, s.URL)

	// Each use starts the 30 days again, for the server and the browser.
	for range 3 {
		s.wait(30 * day)
		p := d.ask("session")
		expectPage(t, p, http.StatusOK, adminName)
		if c := p.Cookies(); len(c) != 1 || time.Duration(c[0].MaxAge)*time.Second < 30*day {
			t.Fatalf("the browser was not told to keep the cookie for 30 days: %v", c)
		}
	}

	// A use shortly after a renewal does not renew again, but still counts.
	s.wait(59 * time.Minute)
	if p := d.ask("session"); len(p.Cookies()) != 0 {
		t.Error("the sign-in was renewed twice within an hour")
	}
	s.wait(30 * day)
	expectSignedIn(t, d)

	s.wait(30*day + time.Hour + time.Second)
	expectSignedOut(t, d)
	expectPage(t, d.changePassword(adminPassword, "another long password", "another long password"), http.StatusUnauthorized, "signed-out")
	expectDone(t, d.signIn(adminName, adminPassword))
}

func TestChangePassword(t *testing.T) {
	const newPassword = "příliš žluťoučký kůň"
	s := startService(t)
	here, elsewhere := signedInDevice(t, s.URL), signedInDevice(t, s.URL)

	expectPage(t, here.get("/-/password"), http.StatusOK, `autocomplete="new-password"`)
	expectDone(t, here.changePassword(adminPassword, newPassword, newPassword))
	expectPage(t, here.get("/-/?password-changed"), http.StatusOK, `data-notice="password-changed">Password changed.`)

	expectSignedIn(t, here)
	expectSignedOut(t, elsewhere)
	expectPage(t, elsewhere.signIn(adminName, adminPassword), http.StatusUnauthorized, "Wrong username or password.")
	expectDone(t, elsewhere.signIn(adminName, newPassword))
}

func TestChangePasswordRefused(t *testing.T) {
	s := startService(t)
	here, elsewhere := signedInDevice(t, s.URL), signedInDevice(t, s.URL)
	const long = "another long password"

	for name, c := range map[string]struct{ current, new, repeat, message string }{
		"wrong current password":    {"wrong password", long, long, "The current password is wrong."},
		"new passwords differ":      {adminPassword, long, long + "x", "The two new passwords differ."},
		"too short":                 {adminPassword, "11 letters!", "11 letters!", "12 to 128 characters"},
		"too short, but many bytes": {adminPassword, "ééééééééééé", "ééééééééééé", "12 to 128 characters"},
	} {
		t.Run(name, func(t *testing.T) {
			here.t = t
			expectPage(t, here.changePassword(c.current, c.new, c.repeat), http.StatusUnprocessableEntity, c.message)
		})
	}
	expectSignedIn(t, here)
	expectSignedIn(t, elsewhere)
	expectDone(t, newDevice(t, s.URL).signIn(adminName, adminPassword))
}

func TestCrossSiteRequestsAreRefused(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	const long = "another long password"
	requests := map[string]any{ // of ordinary Users; see also TestEveryEndpoint
		"POST session":   signInBody{adminName, adminPassword},
		"DELETE session": nil,
		"PUT password":   passwordBody{adminPassword, long, long},
		"POST uploads":   map[string]any{"name": "x", "size": 1, "modified": 1},
		"DELETE files/" + d.upload("mine.txt", "x").File.ID: nil,
	}
	for name, headers := range map[string][]string{
		"other site":            {"Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site"},
		"other subdomain":       {"Origin", "https://evil.example", "Sec-Fetch-Site", "same-site"},
		"browser without fetch": {"Origin", "https://evil.example"},
		"hidden origin":         {"Origin", "null"},
	} {
		t.Run(name, func(t *testing.T) {
			d.t = t
			for request, body := range requests {
				method, path, _ := strings.Cut(request, " ")
				p := d.api(method, path, body, headers...)
				expectPage(t, p, http.StatusForbidden, "another site")
				if p.Header.Get("Set-Cookie") != "" {
					t.Errorf("%s set a cookie", request)
				}
			}
		})
	}
	expectSignedIn(t, d)
	expectDone(t, newDevice(t, s.URL).signIn(adminName, adminPassword))
}

// Behind a proxy that terminates TLS and does not pass on the Host header, the
// server sees a request to another host than the browser does.
func TestBehindTLSProxy(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "https://files.example.com", 0)
	p := newDevice(t, s.URL).api(http.MethodPost, "session", signInBody{adminName, adminPassword}, "Origin", "https://files.example.com")
	expectDone(t, p)

	c := p.Cookies()[0]
	if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("the cookie is not protected: %s", p.Header.Get("Set-Cookie"))
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// damage changes the database behind the server's back.
func (s *service) damage(t *testing.T, statement string, args ...any) {
	t.Helper()
	damageIn(t, s.dataDir, statement, args...)
}

func damageIn(t *testing.T, dataDir, statement string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statement, args...); err != nil {
		t.Fatal(err)
	}
}

// count returns how many rows a table has.
func (s *service) count(t *testing.T, table string) (n int) {
	t.Helper()
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDamagedPasswordHashIsAnError(t *testing.T) {
	s := startService(t)
	const salt, key = "AAAAAAAAAAAAAAAAAAAAAA", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for name, hash := range map[string]string{
		"not a hash":      "nonsense",
		"other algorithm": "$argon2i$v=19$m=19456,t=2,p=1$" + salt + "$" + key,
		"no passes":       "$argon2id$v=19$m=19456,t=0,p=1$" + salt + "$" + key,
		"no threads":      "$argon2id$v=19$m=19456,t=2,p=0$" + salt + "$" + key,
		"other memory":    "$argon2id$v=19$m=65536,t=2,p=1$" + salt + "$" + key,
		"no key":          "$argon2id$v=19$m=19456,t=2,p=1$" + salt,
		"empty key":       "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$",
		"short key":       "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$AAAA",
		"short salt":      "$argon2id$v=19$m=19456,t=2,p=1$AAAA$" + key,
		"bad characters":  "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$" + strings.Repeat("!", len(key)),
		"trailing data":   "$argon2id$v=19$m=19456,t=2,p=1$" + salt + "$" + key + "$x",
	} {
		t.Run(name, func(t *testing.T) {
			s.damage(t, "UPDATE users SET password_hash = ?", hash)
			expectPage(t, newDevice(t, s.URL).signIn(adminName, adminPassword), http.StatusInternalServerError, "Something went wrong")
		})
	}
}

func TestFailedPasswordChangeChangesNothing(t *testing.T) {
	const newPassword = "another long password"
	s := startService(t)
	here, elsewhere := signedInDevice(t, s.URL), signedInDevice(t, s.URL)

	s.damage(t, "CREATE TRIGGER fail BEFORE INSERT ON sign_ins BEGIN SELECT raise(ABORT, 'disk full'); END")
	expectPage(t, here.changePassword(adminPassword, newPassword, newPassword), http.StatusInternalServerError, "Something went wrong")
	s.damage(t, "DROP TRIGGER fail")

	expectSignedIn(t, here)
	expectSignedIn(t, elsewhere)
	d := newDevice(t, s.URL)
	expectPage(t, d.signIn(adminName, newPassword), http.StatusUnauthorized, "Wrong")
	expectDone(t, d.signIn(adminName, adminPassword))
}

// holdPasswordChange sends a password change whose body arrives only when finish
// is called. By then the server has already accepted the sign-in of d.
func holdPasswordChange(t *testing.T, s *service, d *device) (finish func(content passwordBody) *http.Response) {
	t.Helper()
	// The server asks for the body once it has accepted the sign-in.
	accepted := make(chan struct{})
	trace := &httptrace.ClientTrace{Got100Continue: func() { close(accepted) }}
	body, rest := io.Pipe()
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), trace), http.MethodPut, s.URL+"/api/v1/password?user="+d.userID(), body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", s.URL)
	req.Header.Set("Expect", "100-continue")
	for _, c := range d.http.Jar.Cookies(must(url.Parse(s.URL))) {
		req.AddCookie(c)
	}
	late := make(chan *http.Response, 1)
	go func() {
		defer close(late)
		transport := &http.Transport{ExpectContinueTimeout: time.Minute}
		defer transport.CloseIdleConnections()
		resp, err := transport.RoundTrip(req)
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
		late <- resp
	}()
	select {
	case <-accepted:
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not read the request")
	}
	return func(content passwordBody) *http.Response {
		t.Helper()
		rest.Write(must(json.Marshal(content)))
		rest.Close()
		resp := <-late
		if resp == nil {
			t.FailNow()
		}
		return resp
	}
}

func expectNoCookie(t *testing.T, resp *http.Response) {
	t.Helper()
	if c := resp.Header.Get("Set-Cookie"); c != "" {
		t.Errorf("the late response set a cookie: %s", c)
	}
}

// A request that was already running when the password changed must not hand
// the browser its old cookie back.
func TestLateResponseDoesNotRestoreOldCookie(t *testing.T) {
	const newPassword = "another long password"
	s := startService(t)
	d := signedInDevice(t, s.URL)
	s.wait(2 * time.Hour) // the sign-in is due for renewal

	finish := holdPasswordChange(t, s, d)
	expectDone(t, d.changePassword(adminPassword, newPassword, newPassword))
	resp := finish(passwordBody{Current: "wrong"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("the late request got %s", resp.Status)
	}
	expectNoCookie(t, resp)
	expectSignedIn(t, d)
}

// A password change needs its sign-in until the end, or it would sign the
// browser in again.
func TestPasswordChangeDoesNotOutliveItsSignIn(t *testing.T) {
	const newPassword = "another long password"
	for name, end := range map[string]func(*testing.T, *service, *device){
		"signed out": func(t *testing.T, _ *service, d *device) {
			expectDone(t, d.signOut())
		},
		"expired": func(_ *testing.T, s *service, _ *device) { s.wait(31 * 24 * time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			s := startService(t)
			d := signedInDevice(t, s.URL)
			finish := holdPasswordChange(t, s, d)
			end(t, s, d)
			resp := finish(passwordBody{adminPassword, newPassword, newPassword})
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("got %s", resp.Status)
			}
			expectNoCookie(t, resp)

			expectSignedOut(t, d)
			expectPage(t, d.signIn(adminName, newPassword), http.StatusUnauthorized, "Wrong")
			expectDone(t, d.signIn(adminName, adminPassword))
		})
	}
}

func TestLongestPassword(t *testing.T) {
	for name, character := range map[string]string{"one byte": "x", "four bytes": "😀"} {
		t.Run(name, func(t *testing.T) {
			longest := strings.Repeat(character, 128)
			other := strings.Repeat(character, 127) + "y"
			s := startService(t)
			d := signedInDevice(t, s.URL)

			// The endpoint.
			expectPage(t, d.changePassword(adminPassword, longest+character, longest+character),
				http.StatusUnprocessableEntity, "12 to 128 characters")
			expectPage(t, d.api(http.MethodPut, "password", passwordBody{adminPassword, longest + character, longest + character}, "Accept-Language", "hu"),
				http.StatusUnprocessableEntity, "12–128 karakterből")
			expectDone(t, d.changePassword(adminPassword, longest, longest))
			// All three fields at their longest.
			expectDone(t, d.changePassword(longest, other, other))
			expectDone(t, newDevice(t, s.URL).signIn(adminName, other))

			// The commands.
			if _, stderr, err := command(s.dataDir, longest+character, "reset-password", adminName); err == nil || !strings.Contains(stderr, "12 to 128 characters") {
				t.Errorf("reset-password: got %v, %q", err, stderr)
			}
			if _, stderr, err := command(s.dataDir, longest, "reset-password", adminName); err != nil {
				t.Error(stderr)
			}
			expectDone(t, newDevice(t, s.URL).signIn(adminName, longest))
			dir := t.TempDir()
			if _, stderr, err := command(dir, longest+character, "create-admin", adminName); err == nil || !strings.Contains(stderr, "12 to 128 characters") {
				t.Errorf("create-admin: got %v, %q", err, stderr)
			}
			if _, stderr, err := command(dir, longest, "create-admin", adminName); err != nil {
				t.Error(stderr)
			}

			// Too long is simply wrong, whether or not the User exists.
			known := newDevice(t, s.URL).signIn(adminName, longest+character)
			unknown := newDevice(t, s.URL).signIn("nobody", longest+character)
			expectPage(t, known, http.StatusUnauthorized, "Wrong username or password.")
			if unknown.StatusCode != known.StatusCode || strings.Replace(unknown.body, "nobody", adminName, 1) != known.body {
				t.Error("the answer reveals whether the User exists")
			}
		})
	}
}

// Without hashing, an oversized password is refused even if the stored hash
// could not be used.
func TestTooLongPasswordIsNotHashed(t *testing.T) {
	s := startService(t)
	s.damage(t, "UPDATE users SET password_hash = 'nonsense'")
	d := newDevice(t, s.URL)
	expectPage(t, d.signIn(adminName, strings.Repeat("x", 128)), http.StatusInternalServerError, "Something went wrong")
	expectPage(t, d.signIn(adminName, strings.Repeat("x", 129)), http.StatusUnauthorized, "Wrong username or password.")
}

func TestUnreadableBodyIsRefused(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	for _, body := range []string{"", "{", `"text"`, "[]", "{} {}", "{} x", `{"username": 1}`, `{"username": "david", "pasword": "x"}`,
		"{\"username\": \"\xff\"}", "username=david&password=x"} {
		expectPage(t, d.api(http.MethodPost, "session", body), http.StatusBadRequest, `"code":"bad-request"`)
	}
}
