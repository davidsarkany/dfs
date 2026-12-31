// DFS is a small self-hosted file sharing service. See README.md.
package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

// version is what this program is. A release sets it when it is built, see the Dockerfile.
var version = "dev"

const usage = `Usage:
  dfs                            run the server
  dfs create-admin <username>    create the first Admin
  dfs reset-password <username>  set a new password for a User
  dfs snapshot                   take a Snapshot of the database
  dfs restore                    list the Snapshots
  dfs restore <name>             put a Snapshot in the place of the database
  dfs clean-content              say how much content has no record in the database
  dfs clean-content --delete     delete that content
  dfs health                     check that the server on this machine is healthy
  dfs version                    say which version this is

create-admin and reset-password ask for the password, or read it from standard input.
Only "restore <name>" needs the server to be stopped.
Settings are environment variables, see README.md.
`

func main() {
	err := run(context.Background(), os.Args[1:], os.Getenv, os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		os.Exit(1)
	}
}

// run is the whole program. It has already reported the error it returns.
func run(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		log := slog.New(slog.NewTextHandler(stdout, nil))
		err := serve(ctx, getenv, log)
		if err != nil {
			log.Error("server failed", "error", err)
		}
		return err
	}

	var err error
	switch {
	case args[0] == "create-admin" && len(args) == 2:
		err = createAdmin(ctx, args[1], getenv, stdin, stdout, stderr)
	case args[0] == "reset-password" && len(args) == 2:
		err = resetPassword(ctx, args[1], getenv, stdin, stdout, stderr)
	case args[0] == "snapshot" && len(args) == 1:
		err = takeSnapshot(ctx, getenv, stdout, stderr)
	case args[0] == "restore" && len(args) == 1:
		err = listSnapshots(ctx, getenv, stdout)
	case args[0] == "restore" && len(args) == 2:
		err = restoreSnapshot(ctx, args[1], getenv, stdout)
	case args[0] == "clean-content" && (len(args) == 1 || len(args) == 2 && args[1] == "--delete"):
		err = cleanContent(ctx, len(args) == 2, getenv, stdout, stderr)
	case args[0] == "health" && len(args) == 1:
		err = checkHealth(ctx, getenv)
	case args[0] == "version" && len(args) == 1:
		_, err = fmt.Fprintln(stdout, version)
	default:
		fmt.Fprint(stderr, usage)
		return errors.New("wrong usage")
	}
	if err != nil {
		fmt.Fprintln(stderr, "Error:", err)
	}
	return err
}

// memoryLimit makes the garbage collector work harder before the server grows
// beyond it. The spec allows the process 100 MB, and SQLite keeps some memory
// outside of Go. Two password checks at once need 38 MB of it.
const memoryLimit = 64 << 20

// serve runs the server until ctx is done or the process is told to stop.
func serve(ctx context.Context, getenv func(string) string, log *slog.Logger) error {
	debug.SetMemoryLimit(memoryLimit)
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	settings, err := readServerSettings(getenv)
	if err != nil {
		return err
	}
	st, err := store.OpenForServer(ctx, settings.dataDir, log)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.RemoveContent(ctx); err != nil {
		log.Warn("cannot remove the content of deleted Files and Uploads", "error", err)
	}
	handler, err := server.New(server.Config{
		Store:       st,
		BaseURL:     settings.baseURL,
		MaxFileSize: settings.maxFileSize,
		ChunkSize:   settings.chunkSize,
		MinFree:     settings.minFree,
		UploadTTL:   settings.uploadTTL,
		NewFileID:   func() string { return store.NewFileID(settings.idLength) },
		Log:         log,
		Now:         time.Now,

		ExpiredFileTTL: settings.expiredFileTTL,
		DefaultLimits:  settings.defaultLimits,
		NewUserLimits:  settings.newUserLimits,

		TrustedProxies:            settings.trustedProxies,
		LinkMaxMisses:             settings.linkMaxMisses,
		LinkWait:                  settings.linkWait,
		MaxSignIns:                settings.maxSignIns,
		FormTimeout:               10 * time.Second,
		UploadPause:               10 * time.Minute,
		DownloadPasswordMinLength: settings.downloadPasswordMinLength,

		LogRecipientIP: settings.logRecipientIP,
		LogSignInIP:    settings.logSignInIP,
	})
	if err != nil {
		return err
	}
	handler.CheckContent(ctx)
	listener, err := net.Listen("tcp", settings.listen)
	if err != nil {
		return err
	}
	log.Info("server started", "version", version, "address", listener.Addr().String(), "base_url", settings.baseURL.String())
	defer every(min(settings.uploadTTL, time.Minute), handler.RemoveAbandonedUploads)()
	defer every(time.Minute, handler.ForgetRecipients)()
	defer every(time.Hour, handler.RemoveExpiredFiles)()
	defer every(time.Minute, handler.TakeDailySnapshot)()
	return serveUntil(ctx, listener, handler, log)
}

// every calls do now and then after each interval, until stop is called. After
// that, do is not running any more.
func every(interval time.Duration, do func(context.Context)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			do(ctx)
			select {
			case <-ctx.Done():
			case <-time.After(interval):
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// serveUntil answers requests until ctx is done or the listener fails. When it
// returns, no request is running any more.
func serveUntil(ctx context.Context, listener net.Listener, handler http.Handler, log *slog.Logger) error {
	// Every request holds this for reading.
	var requests sync.RWMutex
	// There is no limit on how long a request may take: Files can be large and
	// connections slow. TCP keep-alive ends the requests of vanished peers.
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !requests.TryRLock() {
				panic(http.ErrAbortHandler) // the server is about to exit
			}
			defer requests.RUnlock()
			handler.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          stdlog.New(withoutAddresses{log}, "", 0),
		// Go would wait for the body of "OPTIONS *" without limit.
		DisableGeneralOptionsHandler: true,
	}
	failed := make(chan error, 1)
	go func() { failed <- srv.Serve(listener) }()

	var failure error
	select {
	case failure = <-failed:
		srv.Close()
	case <-ctx.Done():
		log.Info("server stopping")
		// Quick requests can finish. Transfers of content are cut, they can resume.
		graceful, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(graceful); err != nil {
			srv.Close()
		}
	}
	// Even without a connection, a request may still write to an Upload. Only
	// after that may another server have the data directory.
	requests.Lock()
	return failure
}

// withoutAddresses writes the messages of Go's HTTP server into a log. Some have the
// address of the connection, which can be that of a Recipient.
type withoutAddresses struct{ log *slog.Logger }

// ipAddress matches how Go writes the address of a connection, with or without port.
var ipAddress = regexp.MustCompile(`(\b[0-9]{1,3}(\.[0-9]{1,3}){3}|\[[0-9A-Fa-f.]*:[0-9A-Fa-f:.]*(%[^\]]*)?\])(:[0-9]+)?`)

func (w withoutAddresses) Write(message []byte) (int, error) {
	w.log.Warn(ipAddress.ReplaceAllString(strings.TrimSpace(string(message)), "(address)"))
	return len(message), nil
}

// openStore opens the data directory for a command. What has to be done before that is said on
// stderr.
func openStore(ctx context.Context, getenv func(string) string, stderr io.Writer) (*store.Store, error) {
	return store.Open(ctx, readSettings(getenv).dataDir, slog.New(slog.NewTextHandler(stderr, nil)))
}

func createAdmin(ctx context.Context, username string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	_, limits, err := readUserLimits(getenv)
	if err != nil {
		return err
	}
	st, err := openStore(ctx, getenv, stderr)
	if err != nil {
		return err
	}
	defer st.Close()
	hash, err := readNewPassword(ctx, stdin, stderr)
	if err != nil {
		return err
	}
	if err := st.CreateFirstAdmin(ctx, username, hash, limits); errors.Is(err, store.ErrAdminExists) {
		return fmt.Errorf("%w; use reset-password if the password is lost", err)
	} else if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Admin %q created.\n", username)
	return nil
}

func resetPassword(ctx context.Context, username string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	st, err := openStore(ctx, getenv, stderr)
	if err != nil {
		return err
	}
	defer st.Close()
	user, err := st.UserByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("there is no User named %q", username)
	} else if err != nil {
		return err
	}
	hash, err := readNewPassword(ctx, stdin, stderr)
	if err != nil {
		return err
	}
	if err := st.ResetPassword(ctx, user, hash); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Password of %q changed. They are signed out on every device.\n", user.Username)
	if user.IsDisabled {
		fmt.Fprintln(stdout, "They are still disabled. Only an Admin can enable them.")
	}
	return nil
}

// readNewPassword asks for a password twice on a terminal, and otherwise reads
// one line. It returns the password's hash.
func readNewPassword(ctx context.Context, stdin io.Reader, stderr io.Writer) (string, error) {
	var entered string
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		ask := func(prompt string) (string, error) {
			fmt.Fprint(stderr, prompt)
			line, err := term.ReadPassword(int(f.Fd()))
			fmt.Fprintln(stderr)
			return string(line), err
		}
		first, err := ask(fmt.Sprintf("New password (%d to %d characters): ", password.MinLength, password.MaxLength))
		if err != nil {
			return "", err
		}
		second, err := ask("New password again: ")
		if err != nil {
			return "", err
		}
		if first != second {
			return "", errors.New("the two passwords differ")
		}
		entered = first
	} else {
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		entered = strings.TrimRight(line, "\r\n")
	}

	return password.Hash(ctx, entered, password.MinLength)
}

func checkHealth(ctx context.Context, getenv func(string) string) error {
	url, err := readSettings(getenv).healthURL()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the server answered %s", resp.Status)
	}
	return nil
}
