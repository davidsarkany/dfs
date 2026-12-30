package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// logBuffer is a log that can be read while the server is running.
type logBuffer struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// logTo makes the server write its log into l.
func logTo(l *logBuffer) func(*server.Config) {
	return func(cfg *server.Config) { cfg.Log = slog.New(slog.NewTextHandler(l, nil)) }
}

const proxyWarning = "The addresses of visitors are not known."

func expectProxyWarning(t *testing.T, d *device, want bool) {
	t.Helper()
	p := d.ask("session") // every page gets it from there
	expectPage(t, p, http.StatusOK, "username")
	if got := strings.Contains(p.body, `"warning":"`+proxyWarning); got != want || !got && strings.Contains(p.body, "warning") {
		t.Fatalf("there is a warning: %v, want %v\n%s", got, want, p.body)
	}
}

func TestWarningAboutUntrustedProxy(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	expectProxyWarning(t, admin, false)

	visitor := deviceAt(t, s, "192.0.2.1")
	p := visitor.get("/-/sign-in")
	if strings.Contains(p.body, proxyWarning) {
		t.Error("a visitor sees the warning")
	}
	expectProxyWarning(t, admin, true)
	if body := admin.ask("session").body; !strings.Contains(body, "add 127.0.0.1 to DFS_TRUSTED_PROXIES") || strings.Contains(body, "192.0.2.1") {
		t.Errorf("the warning does not say what to do, or too much:\n%s", body)
	}
	expectPage(t, admin.ask("session", "Accept-Language", "hu"), http.StatusOK, "A látogatók címe nem ismert.")

	// Once is enough for the log, which has no address but says where to find it.
	visitor.get("/-/sign-in")
	if got := log.String(); strings.Count(got, "DFS_TRUSTED_PROXIES") != 1 || !strings.Contains(got, "level=WARN") ||
		!strings.Contains(got, "Admins see") {
		t.Errorf("the log is:\n%s", got)
	}
	expectNoAddress(t, log.String())

	// It is for Admins only.
	s.damage(t, "UPDATE users SET is_admin = 0")
	expectProxyWarning(t, admin, false)
	s.damage(t, "UPDATE users SET is_admin = 1")

	// It stays until 24 hours after the last such request.
	s.wait(23 * time.Hour)
	expectProxyWarning(t, admin, true)
	visitor.get("/-/sign-in")
	if got := strings.Count(log.String(), "DFS_TRUSTED_PROXIES"); got != 2 {
		t.Errorf("after hours, the log has the warning %d times, want 2", got)
	}
	s.wait(24*time.Hour - time.Minute)
	expectProxyWarning(t, admin, true)
	s.wait(time.Minute)
	expectProxyWarning(t, admin, false)
}

func TestNoWarningAboutTrustedProxy(t *testing.T) {
	var log logBuffer
	s := startBehindProxy(t, logTo(&log))
	deviceAt(t, s, "10.9.9.9, 192.0.2.1").get("/-/sign-in")
	expectProxyWarning(t, signedInDevice(t, s.URL), false)
	if got := log.String(); got != "" {
		t.Errorf("the log is:\n%s", got)
	}
}

// forwardFrom makes a request with a forwarded address over a connection from source.
func (s *service) forwardFrom(source string) {
	r := httptest.NewRequest(http.MethodGet, "/-/sign-in", nil)
	r.RemoteAddr = source
	r.Header.Set("X-Forwarded-For", "192.0.2.1")
	s.Config.Handler.ServeHTTP(httptest.NewRecorder(), r)
}

// Admins see the address of a local source. One with a public address can be a Recipient
// who has sent the header, so it is not shown. The log has either only if that is
// allowed, and the visitor behind the source never.
func TestAddressInWarning(t *testing.T) {
	for source, c := range map[string]struct {
		address string
		isShown bool
	}{
		"127.0.0.1:4000":         {"127.0.0.1", true},
		"172.18.0.1:4000":        {"172.18.0.1", true},
		"[fd00::5]:4000":         {"fd00::5", true},
		"[fe80::5%eth0]:4000":    {"fe80::5", true},
		"203.0.113.5:4000":       {"203.0.113.5", false},
		"[2001:db8::5]:4000":     {"2001:db8::5", false},
		"[::ffff:10.0.0.5]:4000": {"10.0.0.5", true},
	} {
		for _, isLogged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, logged %v", c.address, isLogged), func(t *testing.T) {
				var log logBuffer
				s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log), func(cfg *server.Config) { cfg.LogRecipientIP = isLogged })
				admin := signedInDevice(t, s.URL)
				s.forwardFrom(source)

				want := "add its address to DFS_TRUSTED_PROXIES"
				if c.isShown {
					want = "add " + c.address + " to DFS_TRUSTED_PROXIES"
				}
				body := admin.ask("session").body
				if !strings.Contains(body, want) || strings.Contains(body, c.address) != c.isShown || strings.Contains(body, "192.0.2.1") {
					t.Errorf("the page is:\n%s", body)
				}
				got := log.String()
				if !strings.Contains(got, "DFS_TRUSTED_PROXIES") || strings.Contains(got, "192.0.2.1") {
					t.Errorf("the log is:\n%s", got)
				}
				if isLogged && !strings.Contains(got, "source="+c.address+"\n") {
					t.Errorf("the source is not in the log:\n%s", got)
				} else if !isLogged {
					expectNoAddress(t, got)
				}
			})
		}
	}
}

// Others may keep the warning alive, but not the address of a proxy that is long gone.
func TestWarningForgetsOldProxy(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	expectNamed := func(want bool) {
		t.Helper()
		expectProxyWarning(t, admin, true)
		if body := admin.ask("session").body; strings.Contains(body, "172.18.0.1") != want {
			t.Fatalf("the warning names the proxy: %v, want %v\n%s", !want, want, body)
		}
	}
	s.forwardFrom("172.18.0.1:4000")
	s.wait(12 * time.Hour)
	s.forwardFrom("203.0.113.5:4000")
	expectNamed(true)
	s.wait(12*time.Hour - time.Second)
	expectNamed(true)
	s.wait(time.Second)
	expectNamed(false)
	s.forwardFrom("172.18.0.1:4000")
	expectNamed(true)
}
