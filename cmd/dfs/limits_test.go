package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// startBehindProxy starts a server that trusts the address a device claims to have. Its
// clock moves only with wait.
func startBehindProxy(t *testing.T, changes ...func(*server.Config)) *service {
	t.Helper()
	trust := func(cfg *server.Config) { cfg.TrustedProxies = []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")} }
	s := startServiceIn(t, t.TempDir(), "", 0, append(changes, trust)...)
	s.stopClock()
	return s
}

func deviceAt(t *testing.T, s *service, address string) *device {
	d := newDevice(t, s.URL)
	d.address = address
	return d
}

// expectWait expects an answer that says to try again after this time.
func expectWait(t *testing.T, p page, after time.Duration, text string) {
	t.Helper()
	expectPage(t, p, http.StatusTooManyRequests, text)
	if got, want := p.Header.Get("Retry-After"), strconv.Itoa(int(after/time.Second)); got != want {
		t.Fatalf("Retry-After is %q, want %q", got, want)
	}
}

func expectWrongSignIns(t *testing.T, d *device, username string, times int) {
	t.Helper()
	for range times {
		expectPage(t, d.signIn(username, "wrong password"), http.StatusUnauthorized, "Wrong username or password.")
	}
}

const waitForSignIn = "Too many wrong passwords. Please try again in 15 min."

func TestFiveWrongPasswordsMakeAnAddressWait(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	expectWrongSignIns(t, d, adminName, 5)

	// Even the right password is refused, however the username is written.
	expectWait(t, d.signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	expectWait(t, d.signIn(strings.ToUpper(adminName), adminPassword), 15*time.Minute, waitForSignIn)
	expectSignedOut(t, d)

	// Another address, and another User from this address, need not wait.
	expectDone(t, deviceAt(t, s, "192.0.2.2").signIn(adminName, adminPassword))
	expectWrongSignIns(t, d, "other", 1)

	// The refused attempts have not made it longer.
	s.wait(14 * time.Minute)
	expectWait(t, d.signIn(adminName, adminPassword), time.Minute, "Please try again in 1 min.")
	s.wait(time.Minute)
	expectDone(t, d.signIn(adminName, adminPassword))
}

func TestWaitingIsTheSameForUnknownUsers(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	for _, name := range []string{adminName, "nobody"} {
		expectWrongSignIns(t, d, name, 5)
	}
	known, unknown := d.signIn(adminName, adminPassword), d.signIn("nobody", adminPassword)
	expectWait(t, known, 15*time.Minute, waitForSignIn)
	expectWait(t, unknown, 15*time.Minute, waitForSignIn)
	if strings.Replace(unknown.body, "nobody", adminName, 1) != known.body {
		t.Error("the answer reveals whether the User exists")
	}
	expectPage(t, d.api(http.MethodPost, "session", signInBody{adminName, ""}, "Accept-Language", "hu"),
		http.StatusTooManyRequests, "Túl sok hibás jelszó. Kérjük, próbálja újra 15 perc múlva.")
}

func TestSignInClearsWrongPasswords(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	for range 3 {
		expectWrongSignIns(t, d, adminName, 4)
		expectDone(t, d.signIn(adminName, adminPassword))
	}
}

func TestWrongPasswordsAreForgottenAfter15Minutes(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	expectWrongSignIns(t, d, adminName, 1)
	s.wait(10 * time.Minute)
	expectWrongSignIns(t, d, adminName, 3)
	s.wait(5 * time.Minute) // the first one no longer counts
	expectWrongSignIns(t, d, adminName, 2)
	expectWait(t, d.signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
}

func expectWrongCurrentPasswords(t *testing.T, d *device, times int) {
	t.Helper()
	for range times {
		expectProblem(t, d.changePassword("wrong password", "a new password", "a new password"), http.StatusUnprocessableEntity, "wrong-password")
	}
}

// Somebody can find a browser that is signed in. That must not help them to find out the password.
func TestWrongCurrentPasswordsMakeAnAddressWait(t *testing.T) {
	const newPassword = "a new password"
	s := startBehindProxy(t)
	here, elsewhere := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.2")
	expectDone(t, here.signIn(adminName, adminPassword))
	expectDone(t, elsewhere.signIn(adminName, adminPassword))

	expectWrongCurrentPasswords(t, here, 5)
	p := here.changePassword(adminPassword, newPassword, newPassword)
	expectProblem(t, p, http.StatusTooManyRequests, "wait-for-password")
	expectWait(t, p, 15*time.Minute, waitForSignIn)
	expectSignedIn(t, here)
	// It is the same password, so there are no more attempts at signing in.
	expectWait(t, deviceAt(t, s, "192.0.2.1").signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)

	// The User can still drive them out from another address.
	expectDone(t, elsewhere.changePassword(adminPassword, newPassword, newPassword))
	expectSignedOut(t, here)

	s.wait(15 * time.Minute)
	expectDone(t, here.signIn(adminName, newPassword))
	expectDone(t, here.changePassword(newPassword, adminPassword, adminPassword))
}

func TestWrongPasswordsCountTogether(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	expectDone(t, d.signIn(adminName, adminPassword))
	expectWrongSignIns(t, deviceAt(t, s, "192.0.2.1"), strings.ToUpper(adminName), 3)
	expectWrongCurrentPasswords(t, d, 2)
	expectWait(t, d.changePassword(adminPassword, "a new password", "a new password"), 15*time.Minute, waitForSignIn)
}

// Only a change that has worked starts the count again.
func TestPasswordChangeClearsWrongPasswords(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	expectDone(t, d.signIn(adminName, adminPassword))
	for range 2 {
		expectWrongCurrentPasswords(t, d, 4)
		expectDone(t, d.changePassword(adminPassword, adminPassword, adminPassword))
	}
	expectWrongCurrentPasswords(t, d, 4)
	expectProblem(t, d.changePassword(adminPassword, "a new password", "another password"), http.StatusUnprocessableEntity, "passwords-differ")
	expectWrongCurrentPasswords(t, d, 1)
	expectWait(t, d.changePassword(adminPassword, adminPassword, adminPassword), 15*time.Minute, waitForSignIn)
}

// A right password counts only once the sign-in has worked.
func TestFailedSignInClearsNoWrongPasswords(t *testing.T) {
	for name, c := range map[string]struct {
		do     string // when the sign-in is recorded
		status int
		logged []string
	}{
		"database fails":            {"raise(ABORT, 'broken')", http.StatusInternalServerError, nil},
		"password changed just now": {"raise(IGNORE)", http.StatusUnauthorized, []string{"wrong-password"}},
	} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
			d := deviceAt(t, s, "192.0.2.1")
			expectWrongSignIns(t, d, adminName, 4)
			s.damage(t, "CREATE TRIGGER fail BEFORE INSERT ON sign_ins BEGIN SELECT "+c.do+"; END")
			expectPage(t, d.signIn(adminName, adminPassword), c.status, "")
			s.damage(t, "DROP TRIGGER fail")
			expectWrongSignIns(t, d, adminName, 1)
			expectWait(t, d.signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)

			want := slices.Concat(slices.Repeat([]string{"wrong-password"}, 4), c.logged, []string{"wrong-password", "refused"})
			expectResults(t, &log, want...)
		})
	}
}

// expectResults expects exactly these results of sign-ins in the log.
func expectResults(t *testing.T, log *logBuffer, want ...string) {
	t.Helper()
	var got []string
	for _, line := range signInLines(log) {
		_, result, _ := strings.Cut(line, " result=")
		result, _, _ = strings.Cut(result, " ")
		got = append(got, result)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the results in the log are %v, want %v", got, want)
	}
}

// Others can make the address wait while a sign-in is being recorded. It was allowed
// when its password was checked, but it does not end the wait.
func TestSignInDoesNotEndAWaitThatHasJustBegun(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
	h := newHold(t, "sign-in")
	s.damage(t, "CREATE TRIGGER hold BEFORE INSERT ON sign_ins BEGIN SELECT test_hold('sign-in'); END")
	d := deviceAt(t, s, "192.0.2.1")
	answer := d.sendInBackground(d.signInRequest(adminName, adminPassword))
	h.waitUntilReached(t)
	expectWrongSignIns(t, deviceAt(t, s, "192.0.2.1"), adminName, 5)
	h.release()
	p := <-answer
	if p.Response == nil {
		t.FailNow()
	}
	expectDone(t, p)
	expectWait(t, deviceAt(t, s, "192.0.2.1").signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	expectResults(t, &log, "wrong-password", "wrong-password", "wrong-password", "wrong-password", "wrong-password", "successful", "refused")
}

// While waiting, no password is hashed: a hash that cannot be used does not matter.
func TestNoPasswordIsHashedWhileWaiting(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	expectWrongSignIns(t, d, adminName, 5)
	s.damage(t, "UPDATE users SET password_hash = 'nonsense'")
	expectWait(t, d.signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	expectPage(t, deviceAt(t, s, "192.0.2.2").signIn(adminName, adminPassword), http.StatusInternalServerError, "Something went wrong")
}

func TestSimultaneousWrongPasswords(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
	answers := make(chan int, 30)
	var wg sync.WaitGroup
	for range cap(answers) {
		d := deviceAt(t, s, "192.0.2.1")
		wg.Go(func() {
			resp, err := d.http.Do(d.signInRequest(adminName, "wrong password"))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			answers <- resp.StatusCode
		})
	}
	wg.Wait()
	close(answers)
	count := map[int]int{}
	for status := range answers {
		count[status]++
	}
	if count[http.StatusUnauthorized] != 5 || count[http.StatusTooManyRequests] != 25 {
		t.Errorf("got these answers: %v", count)
	}
	// Most of the refused ones had begun before the address had to wait.
	if got := log.String(); len(signInLines(&log)) != 30 || strings.Count(got, "result=wrong-password") != 5 || strings.Count(got, "result=refused") != 25 {
		t.Errorf("the log is:\n%s", got)
	}
}

// Those for signing in and for changing the password take part in the same count.
func TestSimultaneousWrongPasswordsOfBothKinds(t *testing.T) {
	s := startBehindProxy(t)
	signedIn := deviceAt(t, s, "192.0.2.1")
	expectDone(t, signedIn.signIn(adminName, adminPassword))
	var answers []<-chan page
	for range 15 {
		change := signedIn.apiRequest(http.MethodPut, "password", passwordBody{"wrong password", "a new password", "a new password"})
		answers = append(answers, signedIn.sendInBackground(change))
		other := deviceAt(t, s, "192.0.2.1")
		answers = append(answers, other.sendInBackground(other.signInRequest(adminName, "wrong password")))
	}
	count := map[int]int{}
	for _, answer := range answers {
		p := <-answer
		if p.Response == nil {
			t.FailNow()
		}
		count[p.StatusCode]++
	}
	if wrong := count[http.StatusUnprocessableEntity] + count[http.StatusUnauthorized]; wrong != 5 || count[http.StatusTooManyRequests] != 25 {
		t.Errorf("got these answers: %v", count)
	}
}

func TestSimultaneousWrongPasswordChanges(t *testing.T) {
	s := startBehindProxy(t)
	d := deviceAt(t, s, "192.0.2.1")
	expectDone(t, d.signIn(adminName, adminPassword))
	var answers []<-chan page
	for range 30 {
		answers = append(answers, d.sendInBackground(d.apiRequest(http.MethodPut, "password", passwordBody{"wrong password", "a new password", "a new password"})))
	}
	count := map[int]int{}
	for _, answer := range answers {
		p := <-answer
		if p.Response == nil {
			t.FailNow()
		}
		count[p.StatusCode]++
	}
	if count[http.StatusUnprocessableEntity] != 5 || count[http.StatusTooManyRequests] != 25 {
		t.Errorf("got these answers: %v", count)
	}
}

func TestIPv6AddressesOfOneNetworkCountTogether(t *testing.T) {
	s := startBehindProxy(t)
	for i := range 5 {
		expectWrongSignIns(t, deviceAt(t, s, fmt.Sprintf("2001:db8:1:2:%x::1", i)), adminName, 1)
	}
	expectWait(t, deviceAt(t, s, "2001:db8:1:2::9").signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	expectDone(t, deviceAt(t, s, "2001:db8:1:3::9").signIn(adminName, adminPassword))
}

func TestForgedAddressDoesNotHelp(t *testing.T) {
	t.Run("without a trusted proxy", func(t *testing.T) {
		s := startService(t)
		s.stopClock()
		for i := range 5 {
			expectWrongSignIns(t, deviceAt(t, s, fmt.Sprintf("192.0.2.%d", i)), adminName, 1)
		}
		expectWait(t, deviceAt(t, s, "192.0.2.9").signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	})
	t.Run("through a trusted proxy", func(t *testing.T) {
		s := startBehindProxy(t)
		for i := range 5 {
			expectWrongSignIns(t, deviceAt(t, s, fmt.Sprintf("192.0.2.%d, 198.51.100.1", i)), adminName, 1)
		}
		expectWait(t, deviceAt(t, s, "192.0.2.9, 198.51.100.1").signIn(adminName, adminPassword), 15*time.Minute, waitForSignIn)
	})
}

const waitForLinks = "Too many requests for links that do not exist have come from your address. Please try again in 10 min."

// expectMisses asks for links that do not exist, in all their forms.
func expectMisses(t *testing.T, d *device, times int) {
	t.Helper()
	for i := range times {
		path := []string{"/missing%d", "/missing%d/x.txt", "/d/missing%d", "/d/missing%d/x.txt"}[i%4]
		expectPage(t, d.get(fmt.Sprintf(path, i)), http.StatusNotFound, "Not available")
	}
}

func TestManyMissingLinksMakeAnAddressWait(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	admin.address = "192.0.2.1"
	file := admin.upload("x.txt", "content").File
	page, direct := "/"+file.ID+"/x.txt", "/d/"+file.ID+"/x.txt"

	d := deviceAt(t, s, "192.0.2.1")
	expectMisses(t, d, 99)
	expectPage(t, d.get(page), http.StatusOK, "x.txt") // which does not start the count again
	expectMisses(t, d, 1)

	// The answer does not say which links exist.
	missing := d.get("/missing1/x.txt")
	expectWait(t, missing, 10*time.Minute, waitForLinks)
	for _, path := range []string{page, direct, "/" + file.ID, "/d/" + file.ID, "/" + file.ID + "/wrong", "/d/missing1"} {
		p := d.get(path)
		expectWait(t, p, 10*time.Minute, waitForLinks)
		if p.body != missing.body {
			t.Errorf("the answer to %s is different", path)
		}
	}
	expectPage(t, d.get(page, "Accept-Language", "hu"), http.StatusTooManyRequests,
		"Túl sok kérés érkezett az Ön címéről nem létező hivatkozásokra. Kérjük, próbálja újra 10 perc múlva.")

	// Other addresses, everything else and signed-in Users go on.
	expectPage(t, deviceAt(t, s, "192.0.2.2").get(direct), http.StatusOK, "content")
	expectPage(t, d.get("/-/health"), http.StatusOK, "ok")
	expectPage(t, d.get("/favicon.ico"), http.StatusNotFound, "Not available")
	expectPage(t, admin.get(direct), http.StatusOK, "content")
	expectPage(t, admin.get("/missing1"), http.StatusNotFound, "Not available")
	if state := admin.upload("y.txt", "more"); state.File == nil {
		t.Errorf("cannot upload: %+v", state)
	}
	expectDone(t, d.signIn(adminName, adminPassword))
	expectPage(t, d.get(page), http.StatusOK, "x.txt")

	// The refused requests have not made it longer.
	d = deviceAt(t, s, "192.0.2.1")
	s.wait(9*time.Minute + 55*time.Second)
	expectWait(t, d.get(page), 5*time.Second, "Please try again in 1 min.")
	s.wait(5 * time.Second)
	expectPage(t, d.get(page), http.StatusOK, "x.txt")
}

func TestWhatDoesNotCountAsMissingLink(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 1 })
	admin := signedInDevice(t, s.URL)
	admin.address = "192.0.2.1"
	expectMisses(t, admin, 4) // signed in
	d := deviceAt(t, s, "192.0.2.1")
	for _, path := range []string{"/favicon.ico", "/robots.txt", "/apple-touch-icon.png", "/.well-known/security.txt",
		"/-/nothing", "/-/files/x", "/api/v1/uploads/x", "/abc", "/d/abc", "/d", "/d/", "/" + strings.Repeat("x", 65), "/api/v1/files"} {
		if p := d.get(path); p.StatusCode == http.StatusTooManyRequests {
			t.Fatalf("%s: got %s", path, p.Status)
		}
	}
	expectMisses(t, d, 1)
	expectWait(t, d.get("/missing1"), 10*time.Minute, waitForLinks)
}

func TestLinkLimitsCanBeChanged(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses, cfg.LinkWait = 3, time.Hour })
	d := deviceAt(t, s, "192.0.2.1")
	expectMisses(t, d, 3)
	expectWait(t, d.get("/missing1"), time.Hour, "Please try again in 60 min.")
}

// Whoever has started a download may finish it.
func TestWaitingDoesNotCutADownload(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 1 })
	content := testContent(maxFileSize) // more than fits into the buffers of a connection
	file := signedInDevice(t, s.URL).upload("x", content).File
	d := deviceAt(t, s, "192.0.2.1")
	resp, err := d.http.Do(d.request(http.MethodGet, "/d/"+file.ID+"/x", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	expectMisses(t, d, 1)
	expectWait(t, d.get("/d/"+file.ID+"/x"), 10*time.Minute, waitForLinks)
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != content {
		t.Errorf("got %d bytes, %v", len(got), err)
	}
}

func TestSignInsAtTheSameTimeAreLimited(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.MaxSignIns, cfg.LogSignInIP = 1, true })

	// While somebody else writes to the database, a sign-in cannot finish.
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")))
	defer db.Close()
	writer := must(db.Conn(t.Context()))
	must(writer.ExecContext(t.Context(), "BEGIN IMMEDIATE"))
	first := deviceAt(t, s, "192.0.2.1")
	done := make(chan int, 1)
	go func() {
		// It keeps trying: one of those below can have the place, or the server can give
		// up waiting for the database.
		status := http.StatusServiceUnavailable
		for status == http.StatusServiceUnavailable || status == http.StatusInternalServerError {
			resp, err := first.http.Do(first.signInRequest(adminName, adminPassword))
			if err != nil {
				t.Error(err)
				break
			}
			resp.Body.Close()
			status = resp.StatusCode
		}
		done <- status
	}()

	addresses, wrong := 0, 0
	expectRefused := func(language, text string) page {
		t.Helper()
		for range 200 {
			addresses++
			d := deviceAt(t, s, fmt.Sprintf("198.51.%d.%d", addresses/250, addresses%250))
			p := d.api(http.MethodPost, "session", signInBody{adminName, "wrong password"},
				"Accept-Language", language)
			if p.StatusCode != http.StatusUnauthorized {
				expectPage(t, p, http.StatusServiceUnavailable, text)
				return p
			}
			wrong++
		}
		t.Fatal("nobody was refused")
		return page{}
	}
	p := expectRefused("en", "Too many people are signing in at the moment. Please try again.")
	if got := expectProblem(t, p, http.StatusServiceUnavailable, "too-many-sign-ins"); p.Header.Get("Retry-After") != "5" || got.RetryAfter != 5 {
		t.Errorf("Retry-After is %q in:\n%s", p.Header.Get("Retry-After"), p.body)
	}
	expectRefused("hu", "Jelenleg túl sokan jelentkeznek be. Kérjük, próbálja újra.")

	must(writer.ExecContext(t.Context(), "ROLLBACK"))
	if status := <-done; status != http.StatusNoContent {
		t.Errorf("the first sign-in got %d", status)
	}
	for range 3 { // each of them frees the place
		expectDone(t, first.signIn(adminName, adminPassword))
	}

	// Those without a place, and those that failed because of the database, are not logged.
	successful := strings.Count(log.String(), "result=successful")
	if lines := signInLines(&log); successful != 4 || len(lines) != 4+wrong {
		t.Errorf("after 4 successful and %d wrong attempts the log is:\n%s", wrong, strings.Join(lines, "\n"))
	}
}

// slowForm sends the body of a sign-in very slowly, until the connection is closed. It returns once
// the server has begun to read it, or has answered without that.
func slowForm(t *testing.T, s *service, contentType string) (conn net.Conn, answer *bufio.Reader) {
	t.Helper()
	conn = must(net.Dial("tcp", s.Listener.Addr().String()))
	t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(time.Minute)) // in case the server waits for the end
	fmt.Fprintf(conn, "POST /api/v1/session HTTP/1.1\r\nHost: x\r\nExpect: 100-continue\r\nContent-Length: 8000\r\n%s\r\n", contentType)
	answer = bufio.NewReader(conn)
	if _, err := answer.Peek(1); err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			if _, err := io.WriteString(conn, "a"); err != nil {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return conn, answer
}

const jsonType = "Content-Type: application/json\r\n"

func TestSlowFormTakesNoPlace(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.MaxSignIns, cfg.FormTimeout = 1, time.Hour })
	_, answer := slowForm(t, s, jsonType)
	if line, err := answer.ReadString('\n'); err != nil || !strings.Contains(line, "100 Continue") {
		t.Fatalf("the server does not read the form: %q, %v", line, err)
	}
	expectDone(t, deviceAt(t, s, "192.0.2.1").signIn(adminName, adminPassword))
}

// Whatever a slow body is said to be, it ends with the time for a form.
func TestSlowFormIsCutOff(t *testing.T) {
	for name, contentType := range map[string]string{
		"JSON":       jsonType,
		"form":       "Content-Type: application/x-www-form-urlencoded\r\n",
		"no type":    "",
		"other type": "Content-Type: text/plain\r\n",
		"multipart":  "Content-Type: multipart/form-data; boundary=x\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startBehindProxy(t, func(cfg *server.Config) { cfg.FormTimeout = 500 * time.Millisecond })
			_, answer := slowForm(t, s, contentType)
			all, err := io.ReadAll(answer) // until the server closes the connection
			if errors.Is(err, os.ErrDeadlineExceeded) || !strings.Contains(string(all), "HTTP/1.1 400 ") {
				t.Errorf("got %v after %q", err, all)
			}
		})
	}
}

func TestOnlyJSONIsAccepted(t *testing.T) {
	s := startService(t)
	content := string(must(json.Marshal(signInBody{adminName, adminPassword})))
	for name, c := range map[string]struct {
		contentType, body string
		status            int
	}{
		"JSON":                    {"application/json", content, http.StatusNoContent},
		"JSON with a parameter":   {"Application/JSON; charset=UTF-8", content, http.StatusNoContent},
		"no type":                 {"", content, http.StatusBadRequest},
		"other type":              {"text/plain", content, http.StatusBadRequest},
		"form":                    {"application/x-www-form-urlencoded", "username=david&password=x", http.StatusBadRequest},
		"nonsense":                {"/;", content, http.StatusBadRequest},
		"nothing entered":         {"application/json", "{}", http.StatusUnauthorized},
		"no body":                 {"application/json", "", http.StatusBadRequest},
		"neither a type nor body": {"", "", http.StatusBadRequest},
	} {
		for _, length := range []string{"known", "unknown"} {
			t.Run(name+", "+length+" length", func(t *testing.T) {
				var body io.Reader = strings.NewReader(c.body)
				if length == "unknown" && c.body != "" {
					body = io.MultiReader(body)
				}
				r := must(http.NewRequest(http.MethodPost, s.URL+"/api/v1/session", body))
				if c.contentType != "" {
					r.Header.Set("Content-Type", c.contentType)
				}
				resp, err := newDevice(t, s.URL).http.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				p := page{resp, string(must(io.ReadAll(resp.Body)))}
				if p.StatusCode != c.status || c.status == http.StatusBadRequest && !strings.Contains(p.body, "could not be read") {
					t.Errorf("got %s\n%s", p.Status, p.body)
				}
			})
		}
	}
}

// Once the form has arrived, a sign-in may take longer than that.
func TestFormTimeoutIsOnlyForTheForm(t *testing.T) {
	const timeout = 500 * time.Millisecond
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.FormTimeout = timeout })
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")))
	defer db.Close()
	writer := must(db.Conn(t.Context()))
	must(writer.ExecContext(t.Context(), "BEGIN IMMEDIATE")) // no sign-in can finish now
	released := make(chan error, 1)
	time.AfterFunc(2*timeout, func() {
		_, err := writer.ExecContext(context.Background(), "ROLLBACK")
		released <- err
	})
	expectDone(t, deviceAt(t, s, "192.0.2.1").signIn(adminName, adminPassword))
	if err := <-released; err != nil {
		t.Fatal(err)
	}
}

// The time for a form must not run on for the next request on the same connection.
func TestFormTimeoutEndsWithTheForm(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.FormTimeout = time.Second })
	d := signedInDevice(t, s.URL)
	d.userID()
	var connections []net.Conn
	trace := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) { connections = append(connections, info.Conn) }})
	send := func(r *http.Request) uploadState {
		t.Helper()
		resp, err := d.http.Do(r.WithContext(trace))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		return readState(t, page{resp, string(must(io.ReadAll(resp.Body)))})
	}
	started := send(d.apiRequest(http.MethodPost, "uploads", map[string]any{"name": "x", "size": 6, "modified": 1}))
	d.claims[started.ID] = started.Claim

	body, rest := io.Pipe()
	go func() {
		io.WriteString(rest, "con")
		time.Sleep(1500 * time.Millisecond)
		io.WriteString(rest, "ten")
		rest.Close()
	}()
	if state := send(must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(started.ID, 0, "conten"), body))); state.File == nil {
		t.Errorf("got %+v", state)
	}
	if len(connections) != 2 || connections[0] != connections[1] {
		t.Error("the requests did not use the same connection, so this has tested nothing")
	}
}

// While an address waits, the server does not even look for the File.
func TestNoLookupWhileWaitingForLinks(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 1 })
	d := deviceAt(t, s, "192.0.2.1")
	expectMisses(t, d, 1)
	s.damage(t, "ALTER TABLE files RENAME TO gone")
	expectWait(t, d.get("/missing1"), 10*time.Minute, waitForLinks)
	expectWait(t, d.get("/d/missing1"), 10*time.Minute, waitForLinks)
	expectPage(t, deviceAt(t, s, "192.0.2.2").get("/missing1"), http.StatusInternalServerError, "Something went wrong")
}

// If the address has to wait by the time a File is found, the answer does not say that
// there is one.
func TestLinkFoundAfterTheWaitHasBegun(t *testing.T) {
	for _, prefix := range []string{"/", "/d/"} {
		t.Run(prefix, func(t *testing.T) {
			s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 3 })
			file := signedInDevice(t, s.URL).upload("x.txt", "the content").File
			h := newHold(t, file.ID)
			s.damage(t, "ALTER TABLE files RENAME TO all_files")
			s.damage(t, "CREATE VIEW files AS SELECT * FROM all_files WHERE test_hold(id)")

			d := deviceAt(t, s, "192.0.2.1")
			answer := d.sendInBackground(d.request(http.MethodGet, prefix+file.ID+"/x.txt", nil))
			h.waitUntilReached(t)
			expectMisses(t, d, 3)
			h.release()
			p := <-answer
			if p.Response == nil {
				t.FailNow()
			}
			expectWait(t, p, 10*time.Minute, waitForLinks)
			if missing := d.get("/missing1"); p.body != missing.body {
				t.Errorf("the answer is not the same as for a missing link:\n%s", p.body)
			}
		})
	}
}

func TestSimultaneousMissingLinks(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 5 })
	// Looking for a File takes so long that all requests have begun before the first
	// one is known to be a miss.
	s.damage(t, "ALTER TABLE files RENAME TO quick_files")
	s.damage(t, `CREATE VIEW files AS SELECT f.* FROM (
		WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 6000) SELECT max(n) AS n FROM c
	) AS slow CROSS JOIN quick_files AS f WHERE slow.n > 0`)
	answers := make(chan int, 20)
	var wg sync.WaitGroup
	for i := range cap(answers) {
		d := deviceAt(t, s, "192.0.2.1")
		r := d.request(http.MethodGet, fmt.Sprintf("/missing%d", i), nil)
		wg.Go(func() {
			resp, err := d.http.Do(r)
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			answers <- resp.StatusCode
		})
	}
	wg.Wait()
	close(answers)
	count := map[int]int{}
	for status := range answers {
		count[status]++
	}
	if count[http.StatusNotFound] != 5 || count[http.StatusTooManyRequests] != 15 {
		t.Errorf("got these answers: %v", count)
	}
}
