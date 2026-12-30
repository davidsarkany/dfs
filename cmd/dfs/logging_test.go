package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/davidsarkany/dfs/internal/server"
)

const recipientAddress = "192.0.2.77"

// anyAddress matches more than IP addresses of the usual forms, but no time.
var anyAddress = regexp.MustCompile(`[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+|[0-9A-Fa-f]*::[0-9A-Fa-f]|\[[0-9A-Fa-f:.]+[%\]]`)

func expectNoAddress(t *testing.T, log string) {
	t.Helper()
	if found := anyAddress.FindString(log); found != "" {
		t.Errorf("%q is in the log:\n%s", found, log)
	}
}

// visitEverything does all that could bring the address of a Recipient into the log.
func visitEverything(t *testing.T, s *service) (fileID string) {
	t.Helper()
	admin := signedInDevice(t, s.URL)
	fileID = admin.upload("x.txt", "content").File.ID
	d := deviceAt(t, s, recipientAddress)

	// Chunks that arrive corrupt or not completely.
	admin.address = recipientAddress
	id := admin.startUpload("y", 100).ID
	if state := admin.putBody(admin.chunkPath(id, 0, "other"), strings.NewReader("chunk")); state.status != http.StatusUnprocessableEntity {
		t.Errorf("a corrupt chunk got %+v", state)
	}
	if resp, err := admin.http.Do(must(http.NewRequest(http.MethodPut, admin.base+admin.chunkPath(id, 0, "chunk"),
		brokenReader{strings.NewReader("chu")}))); err == nil {
		resp.Body.Close()
	}
	expectPage(t, d.get("/"+fileID+"/x.txt"), http.StatusOK, "x.txt")
	expectPage(t, d.get("/d/"+fileID+"/x.txt"), http.StatusOK, "content")
	s.damage(t, "ALTER TABLE files RENAME TO gone") // so that requests fail
	expectPage(t, d.get("/"+fileID+"/x.txt"), http.StatusInternalServerError, "")
	s.damage(t, "ALTER TABLE gone RENAME TO files")
	expectWrongSignIns(t, d, adminName, 5)
	expectPage(t, d.signIn(adminName, adminPassword), http.StatusTooManyRequests, "")
	expectMisses(t, d, 2)
	expectPage(t, d.get("/d/"+fileID+"/x.txt"), http.StatusTooManyRequests, "")
	return fileID
}

func TestRecipientAddressesAreNotLogged(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LinkMaxMisses = 2 })
	visitEverything(t, s)
	got := log.String()
	if !strings.Contains(got, "request failed") || !strings.Contains(got, "corrupt") {
		t.Errorf("the log is:\n%s", got)
	}
	expectNoAddress(t, got)
}

func TestRecipientAddressesGoOnlyToTheLog(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LinkMaxMisses, cfg.LogRecipientIP = 2, true })
	id := visitEverything(t, s)
	got := log.String()
	for _, want := range []string{
		`msg="link opened" address=192.0.2.77 link=/` + id + ` result=found`,
		`msg="link opened" address=192.0.2.77 link=/d/` + id + ` result=found`,
		`msg="link opened" address=192.0.2.77 link=/missing0 result=missing`,
		`msg="link opened" address=192.0.2.77 link=/d/` + id + ` result=refused`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("there is no %s in the log:\n%s", want, got)
		}
	}
	for _, path := range must(filepath.Glob(filepath.Join(s.dataDir, "*"))) {
		if content, err := os.ReadFile(path); err == nil && strings.Contains(string(content), recipientAddress) {
			t.Errorf("the address is in %s", path)
		}
	}
}

// signInLines returns the lines about sign-in attempts, without their time.
func signInLines(log *logBuffer) []string {
	var lines []string
	for line := range strings.Lines(log.String()) {
		if _, rest, ok := strings.Cut(line, " level=INFO "); ok && strings.HasPrefix(rest, `msg="sign-in attempt"`) {
			lines = append(lines, strings.TrimSuffix(rest, "\n"))
		}
	}
	return lines
}

func TestSignInsAreLogged(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
	const address = "192.0.2.1"
	d := newDevice(t, s.URL)
	d.address = "10.9.9.9, " + address // the first one is forged
	var want []string
	expectLine := func(line string) {
		t.Helper()
		want = append(want, `msg="sign-in attempt" address=`+line)
		if got := signInLines(&log); !slices.Equal(got, want) {
			t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}

	expectDone(t, d.signIn(strings.ToUpper(adminName), adminPassword))
	expectLine(address + " result=successful user=" + adminName) // as the User is really called
	for _, name := range []string{adminName, "nobody", "", "my secret password", "x result=successful user=david\nlevel=INFO msg=forged"} {
		expectWrongSignIns(t, d, name, 1)
		expectLine(address + " result=wrong-password")
	}
	expectPage(t, d.signIn(adminName, strings.Repeat("x", 129)), http.StatusUnauthorized, "Wrong") // is not even hashed
	expectLine(address + " result=wrong-password")
	for range 3 {
		expectWrongSignIns(t, d, adminName, 1)
		expectLine(address + " result=wrong-password")
	}
	for _, password := range []string{adminPassword, "wrong password"} {
		expectPage(t, d.signIn(adminName, password), http.StatusTooManyRequests, "")
		expectLine(address + " result=refused")
	}
	d.address = "2001:db8::7"
	expectDone(t, d.signIn(adminName, adminPassword))
	expectLine("2001:db8::7 result=successful user=" + adminName)

	got := log.String()
	for _, secret := range []string{"nobody", "secret", "forged", "10.9.9.9"} {
		if strings.Contains(got, secret) {
			t.Errorf("%q is in the log:\n%s", secret, got)
		}
	}
}

func TestWhatIsNotLoggedAsSignIn(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogSignInIP = true })
	d := deviceAt(t, s, recipientAddress)
	d.get("/-/sign-in")
	expectPage(t, d.api(http.MethodPost, "session", signInBody{adminName, ""}, "Content-Type", "text/plain"), http.StatusBadRequest, "")
	expectPage(t, d.api(http.MethodPost, "session", "{"), http.StatusBadRequest, "")
	expectPage(t, d.get("/missing"), http.StatusNotFound, "")

	s.damage(t, "CREATE TRIGGER fail BEFORE INSERT ON sign_ins BEGIN SELECT raise(ABORT, 'broken'); END")
	expectPage(t, d.signIn(adminName, adminPassword), http.StatusInternalServerError, "")
	s.damage(t, "DROP TRIGGER fail")
	if lines := signInLines(&log); len(lines) != 0 || !strings.Contains(log.String(), "request failed") {
		t.Errorf("the log is:\n%s", log.String())
	}
	expectNoAddress(t, log.String())

	expectDone(t, d.signIn(adminName, adminPassword))
	expectPage(t, d.changePassword("wrong password", "another long password", "another long password"), http.StatusUnprocessableEntity, "")
	expectDone(t, d.changePassword(adminPassword, "another long password", "another long password"))
	expectDone(t, d.signOut())
	if lines := signInLines(&log); len(lines) != 1 {
		t.Errorf("the log is:\n%s", log.String())
	}
}

// Each of the two settings allows only its own addresses.
func TestLogSettingsAreIndependent(t *testing.T) {
	for _, c := range []struct{ recipients, signIns bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		t.Run(fmt.Sprintf("Recipients %v, sign-ins %v", c.recipients, c.signIns), func(t *testing.T) {
			var log logBuffer
			s := startBehindProxy(t, logTo(&log), func(cfg *server.Config) { cfg.LogRecipientIP, cfg.LogSignInIP = c.recipients, c.signIns })
			signsIn, recipient := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, recipientAddress)
			expectWrongSignIns(t, signsIn, adminName, 5)
			expectPage(t, signsIn.signIn(adminName, adminPassword), http.StatusTooManyRequests, "")
			expectMisses(t, recipient, 1)
			got := log.String()
			if strings.Contains(got, "192.0.2.1 ") != c.signIns || strings.Contains(got, recipientAddress) != c.recipients || (len(signInLines(&log)) > 0) != c.signIns {
				t.Errorf("the log is:\n%s", got)
			}
		})
	}
}

// Go's HTTP server writes the address of the connection into its own messages.
func TestServerErrorsHaveNoAddress(t *testing.T) {
	var log logBuffer
	listener := must(net.Listen("tcp", "127.0.0.1:0"))
	handler := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(errors.New("read tcp [2001:db8::1]:8080->[2001:db8::77%eth0]:4000: broken"))
	})
	go serveUntil(t.Context(), listener, handler, slog.New(slog.NewTextHandler(&log, nil)))

	if resp, err := http.Get("http://" + listener.Addr().String()); err == nil {
		resp.Body.Close()
		t.Fatalf("got %s", resp.Status)
	}
	got := log.String()
	if !strings.Contains(got, "http: panic serving (address): read tcp (address)->(address): broken") || !strings.Contains(got, "logging_test.go") {
		t.Errorf("the log does not say what has happened:\n%s", got)
	}
	if strings.Contains(got, "127.0.0.1") || strings.Contains(got, "2001:db8") {
		t.Errorf("there is an address in the log:\n%s", got)
	}
}
