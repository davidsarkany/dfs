// Package store keeps the service's records in a SQLite database, and the
// content of Files and Uploads next to it.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// busyTimeout is how long to wait for another process or request.
const busyTimeout = 5 * time.Second

// ErrNotFound means that the requested record does not exist.
var ErrNotFound = errors.New("not found")

// NewerError means that a newer version of the program has written a database.
type NewerError struct {
	Version, Latest int // of the schema: what the database has, and what this program knows
}

func (e *NewerError) Error() string {
	return fmt.Sprintf("it is from a newer version of DFS: it has schema %d, and this version knows only up to %d", e.Version, e.Latest)
}

//go:embed migrations/*.sql
var migrations embed.FS

// migrationFiles are sorted by name. The number of applied ones is the version of the schema,
// which is SQLite's user_version.
var migrationFiles, latestVersion = func() ([]string, int) {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		panic(err)
	}
	return files, len(files)
}()

// Store is safe for concurrent use, also by several processes at once: the
// commands can run while the server does.
type Store struct {
	db         *sql.DB
	dataDir    string
	contentDir string
	keepUntil  time.Time // see KeepUntil
	release    func()    // the locks
}

// querier is the database or a transaction.
type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// ErrNoRecords means that there is no database, or that it does not even have a schema.
var ErrNoRecords = errors.New("there is no database with records")

const databaseName = "dfs.db"

// opener says who opens the database.
type opener int

const (
	aCommand          opener = iota
	aCommandOnRecords        // makes no sense without them, so it never creates a database
	theServer
)

// Open opens the database and the content in dataDir for a command, and creates them if there
// are none. If there is only content, it creates no database, and the error is ErrNoRecords. If
// the database is from an older version, it is upgraded, after a Snapshot. That is not possible
// while a server is running: then the error is ErrServerRunning. If it is from a newer one, the
// error is a NewerError and nothing has changed.
//
// What it does besides opening gets into the log.
func Open(ctx context.Context, dataDir string, log *slog.Logger) (*Store, error) {
	return open(ctx, dataDir, aCommand, log)
}

// OpenExisting is Open for a command that makes no sense without records. If there is no
// database, or one without a schema, the error is ErrNoRecords, and nothing has been created. It
// can be like that after a crash right after the database was created, or if it was truncated.
func OpenExisting(ctx context.Context, dataDir string, log *slog.Logger) (*Store, error) {
	if exists, err := hasDatabase(dataDir); err != nil {
		return nil, err
	} else if !exists { // so there will not even be the files for locks
		return nil, fmt.Errorf("%w in %s", ErrNoRecords, dataDir)
	}
	return open(ctx, dataDir, aCommandOnRecords, log)
}

// OpenForServer is Open for the server. Until Close, there can be no other.
func OpenForServer(ctx context.Context, dataDir string, log *slog.Logger) (*Store, error) {
	return open(ctx, dataDir, theServer, log)
}

// hasDatabase reports whether there is a file with a database in dataDir, or will be after an
// interrupted restore.
func hasDatabase(dataDir string) (bool, error) {
	for _, name := range []string{databaseName, restoringName} {
		if _, err := os.Stat(filepath.Join(dataDir, name)); err == nil {
			return true, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

func open(ctx context.Context, dataDir string, who opener, log *slog.Logger) (*Store, error) {
	for deadline := time.Now().Add(lockTimeout); ; {
		s, err := openIfReady(ctx, dataDir, who, log)
		if s != nil || err != nil {
			return s, err
		}
		release, err := tryOwnDatabase(dataDir)
		if err == nil {
			err = prepare(ctx, dataDir, log)
			release()
			if err != nil {
				return nil, err
			}
			continue
		}
		isServerRunning := errors.Is(err, ErrServerRunning)
		if isServerRunning && who == theServer {
			return nil, anotherServer(dataDir)
		} else if !isServerRunning && !errors.Is(err, errInUse) {
			return nil, err
		} else if time.Now().After(deadline) {
			if isServerRunning {
				err = fmt.Errorf("the database has to be upgraded for this version of DFS, which happens when its server starts: %w", err)
			}
			return nil, err
		}
		// Whoever has it may just have done what is necessary, and keep it open for long, for
		// example while a command waits for a password. So look again whether it is ready.
		if err := pause(ctx, lockInterval); err != nil {
			return nil, err
		}
	}
}

// openIfReady returns nil if there is something to prepare first.
func openIfReady(ctx context.Context, dataDir string, who opener, log *slog.Logger) (s *Store, err error) {
	release, err := shareDatabase(ctx, dataDir, who == theServer)
	if err != nil {
		return nil, err
	}
	defer func() {
		if s == nil {
			release()
		}
	}()
	if isInterrupted, err := isRestoring(dataDir); err != nil || isInterrupted {
		return nil, err
	}
	version, err := presentVersion(ctx, dataDir)
	if err != nil {
		return nil, err
	} else if version == 0 && who == aCommandOnRecords {
		return nil, fmt.Errorf("%w in %s", ErrNoRecords, dataDir)
	} else if version != latestVersion {
		return nil, nil
	}

	contentDir, err := makeContentDir(dataDir)
	if err != nil {
		return nil, fmt.Errorf("create directory for content: %w", err)
	}
	keepUntil, err := readKeepUntil(dataDir)
	if err != nil {
		return nil, err
	}
	if who == theServer { // so nobody else is migrating or restoring
		if err := settlePending(ctx, dataDir, version); err != nil {
			log.Error("cannot tidy up the Snapshots", "error", err)
		}
		if err := removeIfThere(filepath.Join(dataDir, copiedName)); err != nil {
			log.Error("cannot remove what an interrupted restore has left", "error", err)
		}
		if err := removeScratch(dataDir); err != nil {
			log.Error("cannot remove what an interrupted Snapshot has left", "error", err)
		}
		if err := rotateAll(dataDir, time.Now()); err != nil {
			log.Error("cannot remove the oldest Snapshots", "error", err)
		}
	}
	db, err := openDatabase(ctx, dataDir)
	if err != nil {
		return nil, err
	}
	return &Store{db: db, dataDir: dataDir, contentDir: contentDir, keepUntil: keepUntil, release: release}, nil
}

// presentVersion returns the version of the schema of the database in dataDir, or 0 if there is
// none yet. It writes nothing. If the database cannot be used, it fails.
func presentVersion(ctx context.Context, dataDir string) (int, error) {
	version, err := schemaVersion(ctx, filepath.Join(dataDir, databaseName))
	if errors.Is(err, ErrDamaged) {
		return 0, fmt.Errorf("open database: %w. A Snapshot can take its place: `dfs restore` lists them", err)
	} else if err != nil {
		return 0, fmt.Errorf("open database: %w", err)
	}
	if version > latestVersion {
		return 0, fmt.Errorf("open database: %w. It has not been changed. Use the newer version again, or go back to a Snapshot from before the upgrade: `dfs restore` lists them",
			&NewerError{version, latestVersion})
	}
	return version, nil
}

// prepare does one thing that is necessary before the database can be opened: it finishes a
// restore that was interrupted, or brings the schema up to date. The caller owns the database.
func prepare(ctx context.Context, dataDir string, log *slog.Logger) error {
	if isInterrupted, err := isRestoring(dataDir); err != nil {
		return err
	} else if isInterrupted {
		if err := finishRestore(dataDir); err != nil {
			return err
		}
		log.Info("finished a restore that was interrupted")
		return nil
	}
	version, err := presentVersion(ctx, dataDir)
	if err != nil {
		return err
	}
	if version == latestVersion { // somebody else has been faster
		return nil
	}
	if version == 0 {
		if err := expectNoContent(dataDir); err != nil {
			return err
		}
	}
	if err := settlePending(ctx, dataDir, version); err != nil {
		log.Error("cannot tidy up the Snapshots", "error", err)
	}

	db, err := openDatabase(ctx, dataDir)
	if err != nil {
		return err
	}
	defer db.Close()
	if version == 0 { // there is nothing in it yet
		return migrate(ctx, db)
	}
	before, err := takePending(ctx, dataDir, db, version, time.Now())
	if err != nil {
		return fmt.Errorf("the database has to be upgraded and has not been changed, because the Snapshot before that has failed: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		err = fmt.Errorf("upgrade the database, which has not been changed: %w", err)
		db.Close()
		// If the database is still the same, the Snapshot is of no use: it has just shown that the
		// database is whole. Otherwise the next start decides about it.
		if now, failure := presentVersion(context.WithoutCancel(ctx), dataDir); failure == nil && now == version {
			err = errors.Join(err, removePending(context.WithoutCancel(ctx), dataDir, before))
		}
		return err
	}
	log.Info("database upgraded", "from", version, "to", latestVersion, "snapshot", before.Name)
	if err := settlePending(context.WithoutCancel(ctx), dataDir, latestVersion); err != nil {
		log.Error("cannot tidy up the Snapshots", "error", err) // the next start tries again
	}
	return nil
}

// expectNoContent makes sure that a new database does not make all content look left over.
//
// A crash during the first start leaves none: content comes into being only after its Upload has
// been recorded, so after the schema. SQLite brings each transaction onto the disk before the
// next one, so that is also true after a power failure.
func expectNoContent(dataDir string) error {
	dir := contentDirIn(dataDir)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("%w in %s, and whether there is content cannot be told: %w", ErrNoRecords, dataDir, err)
	} else if !slices.ContainsFunc(entries, isContent) {
		return nil
	}
	return fmt.Errorf("%w in %s, but there is content of Files or Uploads. A new database would know nothing about it, so none has been created. "+
		"A Snapshot can take its place: `dfs restore` lists them. Only to really start afresh, move or delete %s", ErrNoRecords, dataDir, dir)
}

// openDatabase opens the database for reading and writing, and creates an empty one if there is
// none.
func openDatabase(ctx context.Context, dataDir string) (*sql.DB, error) {
	path := filepath.Join(dataDir, databaseName)
	// SQLite would create the file readable by everyone.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	f.Close()
	if err := makePrivate(path); err != nil {
		return nil, err
	}
	db, err := openSQLite(path, url.Values{
		"_pragma": {fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()), "foreign_keys(1)"},
		"_txlock": {"immediate"},
	})
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(4) // each connection has its own page cache
	if err := useWAL(ctx, db); err != nil {
		db.Close()
		return nil, fmt.Errorf("switch database to WAL: %w", err)
	}
	return db, nil
}

func openSQLite(path string, options url.Values) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dsn := url.URL{Scheme: "file", OmitHost: true, Path: filepath.ToSlash(path), RawQuery: options.Encode()}
	return sql.Open("sqlite", dsn.String())
}

// Close closes the database. Only after that can another server have the data directory.
func (s *Store) Close() error {
	defer s.release()
	return s.db.Close()
}

// Ping reports whether the database can be read.
func (s *Store) Ping(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema").Scan(&n)
}

// makePrivate keeps other users of the machine away from the password hashes,
// also in a database restored with loose permissions. New WAL files take over
// the permissions of the database.
func makePrivate(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Chmod(path+suffix, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("make the database private: %w", err)
		}
	}
	return nil
}

// useWAL lets reads and writes run side by side. The database file remembers it,
// so only the first start changes anything. SQLite does not apply its busy
// timeout to this step, because waiting for the lock could end in a deadlock. So
// if the server and a command start together, one of them has to try again.
func useWAL(ctx context.Context, db *sql.DB) error {
	deadline := time.Now().Add(busyTimeout)
	for {
		_, err := db.ExecContext(ctx, "PRAGMA journal_mode = WAL")
		var failure *sqlite.Error
		busy := errors.As(err, &failure) && failure.Code()&0xff == sqlite3.SQLITE_BUSY
		if !busy || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// migrate applies the missing migrations in one transaction.
func migrate(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	for ; version < latestVersion; version++ {
		script, err := migrations.ReadFile(migrationFiles[version])
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(script)); err != nil {
			return fmt.Errorf("%s: %w", strings.TrimPrefix(migrationFiles[version], "migrations/"), err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+1)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
