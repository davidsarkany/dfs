package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestCreateAdminOnlyOnce(t *testing.T) {
	s := startService(t) // has created the first Admin
	_, stderr, err := command(s.dataDir, "another long password\n", "create-admin", "eve")
	if err == nil || !strings.Contains(stderr, "an Admin already exists") {
		t.Fatalf("got %v, %q", err, stderr)
	}
	expectPage(t, newDevice(t, s.URL).signIn("eve", "another long password"), http.StatusUnauthorized, "Wrong")
}

func TestCreateAdminRefused(t *testing.T) {
	dir := t.TempDir()
	for name, c := range map[string]struct{ username, stdin, message string }{
		"short password":    {adminName, "11 letters!\n", "12 to 128 characters"},
		"no password":       {adminName, "", "12 to 128 characters"},
		"empty username":    {"", adminPassword, "username"},
		"space in username": {"two words", adminPassword, "username"},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := command(dir, c.stdin, "create-admin", c.username)
			if err == nil || !strings.Contains(stderr, c.message) {
				t.Fatalf("got %v, %q", err, stderr)
			}
		})
	}
	// None of them has left an Admin behind.
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
}

func TestResetPassword(t *testing.T) {
	const newPassword = "a brand new password"
	s := startService(t)
	d := signedInDevice(t, s.URL)

	if _, stderr, err := command(s.dataDir, "short\n", "reset-password", adminName); err == nil || !strings.Contains(stderr, "12 to 128 characters") {
		t.Fatalf("got %v, %q", err, stderr)
	}
	if _, stderr, err := command(s.dataDir, newPassword+"\n", "reset-password", "nobody"); err == nil || !strings.Contains(stderr, "no User") {
		t.Fatalf("got %v, %q", err, stderr)
	}
	expectSignedIn(t, d)

	if _, stderr, err := command(s.dataDir, newPassword+"\r\n", "reset-password", adminName); err != nil {
		t.Fatal(stderr)
	}
	expectSignedOut(t, d)
	expectPage(t, d.signIn(adminName, adminPassword), http.StatusUnauthorized, "Wrong")
	expectDone(t, d.signIn(adminName, newPassword))
}

func TestWrongUsage(t *testing.T) {
	for _, args := range [][]string{{"create-admin"}, {"reset-password"}, {"no-such-command"}, {"health", "x"}, {"version", "x"},
		{"snapshot", "x"}, {"restore", "x", "y"}, {"clean-content", "x"}} {
		if _, stderr, err := command(t.TempDir(), "", args...); err == nil || !strings.Contains(stderr, "Usage:") {
			t.Errorf("%v: got %v, %q", args, err, stderr)
		}
	}
}

func TestDatabaseIsPrivate(t *testing.T) {
	s := startService(t)
	files := []string{"dfs.db", "dfs.db-wal", "dfs.db-shm"}
	expectPrivate := func() {
		t.Helper()
		for _, name := range files {
			info, err := os.Stat(filepath.Join(s.dataDir, name))
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0o600 {
				t.Errorf("%s has mode %v", name, mode)
			}
		}
	}
	expectPrivate()

	// As after a careless restore. Any command tightens them again.
	for _, name := range files {
		if err := os.Chmod(filepath.Join(s.dataDir, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	command(s.dataDir, "", "reset-password", "nobody")
	expectPrivate()
}

func TestServerRefusesBadSettings(t *testing.T) {
	sizes := []string{"0", "0MB", "-1MB", "10", "10XB", "1.5GB", "GB", "99999999TB", "99999999999999999999B"}
	for setting, values := range map[string][]string{
		"DFS_BASE_URL":                     {"", "files.example.com", "ftp://files.example.com", "https://", "https://example.com/files"},
		"DFS_MAX_FILE_SIZE":                sizes,
		"DFS_CHUNK_SIZE":                   sizes,
		"DFS_ID_LENGTH":                    {"3", "65", "-8", "eight"},
		"DFS_MIN_FREE_SPACE":               {"0", "-1GB", "lots"},
		"DFS_UPLOAD_TTL":                   {"0h", "-1h", "24", "1ms", "a day"},
		"DFS_EXPIRED_FILE_TTL":             {"-1h", "24", "7d", "a week"},
		"DFS_DEFAULT_EXPIRY_DAYS":          {"0", "-1", "7d", "1.5", "36501"},
		"DFS_USER_MAX_STORAGE":             append(sizes, "8193TB", "9007199254740993B"),
		"DFS_USER_MAX_FILE_SIZE":           append(sizes, "8193TB", "11GB", "10737418241B"), // the server accepts 10 GB
		"DFS_USER_MAX_EXPIRY_DAYS":         {"0", "-1", "7d", "1.5", "36501"},
		"DFS_DEFAULT_MAX_DOWNLOADS":        {"0", "-1", "many", "1000000001"},
		"DFS_DOWNLOAD_PASSWORD_MIN_LENGTH": {"3", "129", "-8", "0", "8.5", "eight"},
		"DFS_TRUSTED_PROXIES": {"nginx", "10.0.0.1,", "10.0.0.1 10.0.0.2", "10.0.0.256", "10.0.0.0/33", "10.0.0.1/8", "2001:db8::1/32",
			"10.0.0.1:80", "fe80::1%eth0", "::ffff:10.0.0.0/64"},
		"DFS_LINK_MAX_MISSES":  {"0", "-1", "many", "100001"},
		"DFS_LINK_WAIT":        {"0m", "-10m", "10", "1ms"},
		"DFS_MAX_SIGN_INS":     {"0", "-1", "many"},
		"DFS_LOG_RECIPIENT_IP": {"yes please", "2"},
		"DFS_LOG_SIGN_IN_IP":   {"yes please", "2"},
	} {
		for _, value := range values {
			env := map[string]string{"DFS_BASE_URL": "http://localhost", "DFS_DATA_DIR": t.TempDir(), "DFS_LISTEN": "127.0.0.1:0"}
			env[setting] = value
			var log strings.Builder
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second) // in case it starts
			err := run(ctx, nil, func(name string) string { return env[name] }, nil, &log, io.Discard)
			cancel()
			if err == nil || !strings.Contains(log.String(), setting) {
				t.Errorf("%s=%q: got %v, log %q", setting, value, err, log.String())
			}
		}
	}
}

// startServer runs the real server on a free port, until stop is called. More
// settings are name, value pairs.
func startServer(t *testing.T, dataDir string, more ...string) (env map[string]string, stop func()) {
	t.Helper()
	env = map[string]string{"DFS_BASE_URL": "http://localhost", "DFS_DATA_DIR": dataDir, "DFS_LISTEN": "127.0.0.1:0", "DFS_MIN_FREE_SPACE": "1MB"}
	for i := 0; i < len(more); i += 2 {
		env[more[i]] = more[i+1]
	}
	ctx, cancel := context.WithCancel(context.Background())
	logs, stdout := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := run(ctx, nil, func(name string) string { return env[name] }, nil, stdout, io.Discard)
		stdout.Close()
		done <- err
	}()
	stop = func() {
		t.Helper()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("the server did not stop")
		}
	}

	lines := bufio.NewReader(logs)
	for {
		line, err := lines.ReadString('\n')
		if address := regexp.MustCompile(`server started.* address=(\S+)`).FindStringSubmatch(line); address != nil {
			go io.Copy(io.Discard, lines)
			return map[string]string{"DFS_LISTEN": address[1]}, stop
		}
		if err != nil {
			cancel()
			t.Fatalf("the server did not start: %q, %v", line, err)
		}
	}
}

func TestSignInSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir)
	d := signedInDevice(t, "http://"+env["DFS_LISTEN"])
	cookies := d.http.Jar.Cookies(must(url.Parse(d.base)))
	stop()

	env, stop = startServer(t, dir)
	defer stop()
	d = newDevice(t, "http://"+env["DFS_LISTEN"])
	d.http.Jar.SetCookies(must(url.Parse(d.base)), cookies)
	expectSignedIn(t, d)
}

func TestHealth(t *testing.T) {
	env, stop := startServer(t, t.TempDir())
	health := func() error {
		return run(t.Context(), []string{"health"}, func(name string) string { return env[name] }, nil, io.Discard, io.Discard)
	}
	expectPage(t, newDevice(t, "http://"+env["DFS_LISTEN"]).get("/-/health"), http.StatusOK, "ok")
	if err := health(); err != nil {
		t.Errorf("the server is not healthy: %v", err)
	}
	stop()
	if err := health(); err == nil {
		t.Error("a stopped server is healthy")
	}
}

func TestPasswordIsStoredWithArgon2id(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	db, err := os.ReadFile(filepath.Join(dir, "dfs.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(db), "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Error("no Argon2id hash with 19 MB of memory in the database")
	}
	if strings.Contains(string(db), adminPassword) {
		t.Error("the password itself is in the database")
	}
}

// The README starts the server and creates the Admin right after it.
func TestSimultaneousStartOnEmptyDirectory(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for range 15 {
		dir := t.TempDir()
		process := func(output io.Writer, args ...string) *exec.Cmd {
			cmd := exec.CommandContext(t.Context(), program, args...)
			cmd.Env = append(os.Environ(), "DFS_TEST_RUN_PROGRAM=1", "DFS_DATA_DIR="+dir,
				"DFS_LISTEN=127.0.0.1:0", "DFS_BASE_URL=http://localhost",
				"GORACE=atexit_sleep_ms=0") // otherwise each process waits a second at its end
			cmd.Stdin = strings.NewReader(adminPassword)
			cmd.Stdout, cmd.Stderr = output, output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			return cmd
		}
		logs, logWriter, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		server := process(logWriter)
		logWriter.Close() // the server has its own copy
		var commands []*exec.Cmd
		var outputs []*strings.Builder
		for _, name := range []string{"anna", "bela", "cili"} {
			output := new(strings.Builder)
			commands, outputs = append(commands, process(output, "create-admin", name)), append(outputs, output)
		}

		created := 0
		for i, cmd := range commands {
			if err := cmd.Wait(); err == nil {
				created++
			} else if !strings.Contains(outputs[i].String(), "an Admin already exists") {
				t.Errorf("create-admin: %v\n%s", err, outputs[i])
			}
		}
		if created != 1 {
			t.Errorf("%d Admins were created", created)
		}

		// The first line says that the server has started. Without it, the server
		// has failed and the log ends.
		logs.SetReadDeadline(time.Now().Add(20 * time.Second))
		reader := bufio.NewReader(logs)
		first, _ := reader.ReadString('\n')
		started := strings.Contains(first, "server started")
		signalErr := server.Process.Signal(syscall.SIGTERM)
		rest, readErr := io.ReadAll(reader)
		if readErr != nil {
			server.Process.Kill() // it does not stop
		}
		waitErr := server.Wait()
		logs.Close()
		if !started || signalErr != nil || readErr != nil || waitErr != nil {
			t.Errorf("server: started %v, signal %v, log %v, exit %v\n%s%s", started, signalErr, readErr, waitErr, first, rest)
		}
		if t.Failed() {
			return
		}
	}
}

// failingListener accepts connections until it is told to fail.
type failingListener struct {
	net.Listener
	failure error
}

func (l failingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		err = l.failure
	}
	return conn, err
}

// The lock on the data directory is released after serveUntil, so by then no
// request may be running.
func TestFailedListenerWaitsForRequests(t *testing.T) {
	failure := errors.New("the listener is broken")
	listener := failingListener{must(net.Listen("tcp", "127.0.0.1:0")), failure}
	started := make(chan struct{})
	var ended atomic.Bool
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(started)
		io.Copy(io.Discard, r.Body) // until the connection is closed
		time.Sleep(50 * time.Millisecond)
		ended.Store(true)
	})
	done := make(chan error, 1)
	go func() { done <- serveUntil(t.Context(), listener, handler, slog.New(slog.DiscardHandler)) }()

	conn := must(net.Dial("tcp", listener.Addr().String()))
	defer conn.Close()
	io.WriteString(conn, "PUT / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nhalf")
	<-started
	listener.Close()
	select {
	case err := <-done:
		if err != failure || !ended.Load() {
			t.Errorf("got %v, and the request had ended: %v", err, ended.Load())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop")
	}
}

// The test binary is also the program, for tests that need real processes.
func TestMain(m *testing.M) {
	if os.Getenv("DFS_TEST_RUN_PROGRAM") != "" {
		main()
		return
	}
	registerHold()
	os.Exit(m.Run())
}
