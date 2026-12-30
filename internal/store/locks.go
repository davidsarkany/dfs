package store

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Two files in the data directory are only there to be locked. The kernel releases a lock when
// its process ends, however that happens. The files themselves stay and mean nothing.
//
// Whoever has the database open shares databaseLock. Whoever replaces or upgrades the database
// has it alone, so nobody else can have it open then.
//
// The server also has serverLock, for as long as it runs. It keeps track of running transfers
// in memory, so a second one could write to content that the first has already published. To
// have the database alone includes this lock too: a server from before there was databaseLock
// has only this one.
//
// So whoever shares databaseLock and cannot share serverLock knows that a server is running, or
// is just starting. Several commands can find that out at the same time.
const (
	serverLock   = "server.lock"
	databaseLock = "database.lock"
)

const (
	lockTimeout  = 5 * time.Second
	lockInterval = 10 * time.Millisecond
)

var (
	// ErrServerRunning means that something is not possible while a server uses the data
	// directory.
	ErrServerRunning = errors.New("a server is using the data directory; stop it first")

	// errInUse means the same about a command.
	errInUse = errors.New("another command is using the database; wait for its end or stop it, and try again")
)

// lock is an open file with a lock on it.
type lock struct{ file *os.File }

func openLock(path string, flags int) (lock, error) {
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return lock{}, fmt.Errorf("lock data directory: %w", err)
	}
	return lock{f}, nil
}

// try reports whether it has got the lock, which can be syscall.LOCK_SH or LOCK_EX.
func (l lock) try(kind int) (bool, error) {
	for {
		err := syscall.Flock(int(l.file.Fd()), kind|syscall.LOCK_NB)
		if errors.Is(err, syscall.EINTR) {
			continue
		} else if errors.Is(err, syscall.EWOULDBLOCK) {
			return false, nil
		} else if err != nil {
			return false, fmt.Errorf("lock data directory: %w", err)
		}
		return true, nil
	}
}

// wait tries until it has the lock. If it takes too long, the error is late.
func (l lock) wait(ctx context.Context, kind int, timeout time.Duration, late error) error {
	deadline := time.Now().Add(timeout)
	for {
		if ok, err := l.try(kind); ok || err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return late
		}
		if err := pause(ctx, lockInterval); err != nil {
			return err
		}
	}
}

func (l lock) release() { l.file.Close() }

// pause waits for about d. Processes that are in each other's way must not all try again at the
// same moment.
func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d/2 + rand.N(d)):
		return nil
	}
}

// shareDatabase must be called before the database is opened. Until release, nobody replaces or
// upgrades it. A server is the only one then.
func shareDatabase(ctx context.Context, dataDir string, isServer bool) (release func(), err error) {
	database, err := openLock(filepath.Join(dataDir, databaseLock), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	if err := database.wait(ctx, syscall.LOCK_SH, lockTimeout, errors.New("the database is being restored or upgraded; try again later")); err != nil {
		database.release()
		return nil, err
	}
	if !isServer {
		return database.release, nil
	}
	server, err := openLock(filepath.Join(dataDir, serverLock), os.O_CREATE|os.O_RDWR)
	if err != nil {
		database.release()
		return nil, err
	}
	// A command that only looks whether there is a server has it for a moment.
	if err := server.wait(ctx, syscall.LOCK_EX, time.Second, anotherServer(dataDir)); err != nil {
		server.release()
		database.release()
		return nil, err
	}
	return func() {
		server.release()
		database.release()
	}, nil
}

func anotherServer(dataDir string) error {
	return fmt.Errorf("another server is using the data directory %s", dataDir)
}

// ownDatabase makes sure that nobody else has the database open, and that no server runs or
// starts, until release. If a server is running, the error is ErrServerRunning. For the end of
// commands, it waits a little.
func ownDatabase(ctx context.Context, dataDir string) (release func(), err error) {
	for deadline := time.Now().Add(lockTimeout); ; {
		release, err := tryOwnDatabase(dataDir)
		if !errors.Is(err, errInUse) || time.Now().After(deadline) {
			return release, err
		}
		if err := pause(ctx, lockInterval); err != nil {
			return nil, err
		}
	}
}

// tryOwnDatabase is ownDatabase without waiting. If a command is in the way, the error is
// errInUse.
func tryOwnDatabase(dataDir string) (release func(), err error) {
	database, err := openLock(filepath.Join(dataDir, databaseLock), os.O_CREATE|os.O_RDWR)
	if err != nil {
		return nil, err
	}
	server, err := openLock(filepath.Join(dataDir, serverLock), os.O_CREATE|os.O_RDWR)
	if err != nil {
		database.release()
		return nil, err
	}
	release = func() { // in this order, see serverLock
		server.release()
		database.release()
	}
	isOwned, err := database.try(syscall.LOCK_EX)
	if err == nil && isOwned {
		isFree, err := server.try(syscall.LOCK_EX)
		if err == nil && isFree {
			return release, nil
		} else if err == nil {
			err = ErrServerRunning // from before there was databaseLock
		}
		release()
		return nil, err
	}
	// Who is it? Only share both locks for that: others may be asking at the same moment.
	defer release()
	if err != nil {
		return nil, err
	}
	if isShared, err := database.try(syscall.LOCK_SH); err != nil {
		return nil, err
	} else if !isShared { // somebody owns it, which no server does while it runs
		return nil, errInUse
	}
	if isFree, err := server.try(syscall.LOCK_SH); err != nil {
		return nil, err
	} else if !isFree {
		return nil, ErrServerRunning
	}
	return nil, errInUse
}
