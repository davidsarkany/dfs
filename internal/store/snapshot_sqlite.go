package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// This file has what is special to SQLite in the Snapshots. The rest only knows files that are
// databases.

// ErrDamaged means that a file is not a whole database of DFS.
var ErrDamaged = errors.New("it is damaged, or not a database of DFS")

// notInSnapshots are the tables that are empty in every Snapshot. Whoever has a copy must not be
// able to tell who has downloaded something, and nobody shall be signed in again after a
// restore.
var notInSnapshots = []string{"download_windows", "sign_ins"}

// writeSnapshot writes a consistent copy of db to the file path and checks it. Others can read
// and write meanwhile. The file scratch is only needed for the way. Neither may exist.
//
// Deleting rows is not enough: SQLite leaves their bytes in the file, and those of rows that have
// been deleted from db before are in it too. VACUUM writes only what there is into a new file. It
// keeps the order of the rows, which the list of Files relies on, and the user_version.
func writeSnapshot(ctx context.Context, db *sql.DB, scratch, path string) error {
	if err := vacuumInto(ctx, db, scratch); err != nil {
		return err
	}
	defer os.Remove(scratch)
	// Nobody needs it after a crash, so it does not have to be safe.
	copied, err := openSQLite(scratch, url.Values{"_pragma": {"journal_mode(OFF)", "synchronous(OFF)"}})
	if err != nil {
		return err
	}
	defer copied.Close()
	copied.SetMaxOpenConns(1)
	for _, table := range notInSnapshots {
		// Old versions and new ones can have other tables.
		var exists bool
		if err := copied.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = ?)", table).Scan(&exists); err != nil {
			return err
		} else if !exists {
			continue
		}
		if _, err := copied.ExecContext(ctx, "DELETE FROM "+table); err != nil {
			return err
		}
	}
	if err := vacuumInto(ctx, copied, path); err != nil {
		return err
	}
	if err := syncFile(path); err != nil {
		return err
	}
	_, err = checkDatabase(ctx, path)
	return err
}

func vacuumInto(ctx context.Context, db *sql.DB, path string) error {
	// SQLite accepts an empty file, but would create one that is readable by everyone.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	_, err = db.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

// writeSnapshotOf is writeSnapshot for a database that nobody has open. That stays exactly as it
// is, also if it is damaged.
func writeSnapshotOf(ctx context.Context, database, scratch, path string) error {
	db, err := openSQLite(database, url.Values{"mode": {"ro"}})
	if err != nil {
		return err
	}
	defer db.Close()
	return writeSnapshot(ctx, db, scratch, path)
}

// checkDatabase reads the whole database in a file that nobody writes to, and returns the version
// of its schema. If something is wrong with it, the error is ErrDamaged.
func checkDatabase(ctx context.Context, path string) (version int, err error) {
	damaged := func(why any) error { return fmt.Errorf("%w: %v", ErrDamaged, why) }
	// Without "immutable", SQLite would look for other files that belong to it.
	db, err := openSQLite(path, url.Values{"mode": {"ro"}, "immutable": {"1"}})
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	// SQLite does not mind if a part of the last page is missing, or if there is more.
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	var size int64
	if err := db.QueryRowContext(ctx, "SELECT page_size * page_count FROM pragma_page_size, pragma_page_count").Scan(&size); ctx.Err() != nil {
		return 0, ctx.Err()
	} else if err != nil {
		return 0, damaged(err)
	} else if size != info.Size() {
		return 0, damaged(fmt.Sprintf("it has %d bytes instead of %d", info.Size(), size))
	}
	var result string
	var hasUsers bool
	if err = db.QueryRowContext(ctx, "PRAGMA integrity_check(1)").Scan(&result); err == nil && result != "ok" {
		return 0, damaged(result)
	}
	if err == nil {
		err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	}
	if err == nil {
		err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'users')").Scan(&hasUsers)
	}
	if err == nil && (version < 1 || !hasUsers) {
		return 0, damaged("it has no Users")
	}
	var broken bool
	if err == nil {
		err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pragma_foreign_key_check)").Scan(&broken)
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	} else if err != nil {
		return 0, damaged(err)
	} else if broken {
		return 0, damaged("a record refers to one that does not exist")
	}
	return version, nil
}

// companions are the suffixes of the files that belong to a database. Without them, it can be
// incomplete, and with those of another one, it would be damaged.
var companions = []string{"-wal", "-shm", "-journal"}

// schemaVersion returns the version of the schema of a database, or 0 if there is none or it is
// empty. It changes nothing, also if the file is from a newer program or not a database at all.
// Then the error is ErrDamaged.
func schemaVersion(ctx context.Context, path string) (int, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	defer f.Close()
	// The first 100 bytes say it: https://www.sqlite.org/fileformat.html#the_database_header
	header := make([]byte, 100)
	if n, err := io.ReadFull(f, header); n == 0 && errors.Is(err, io.EOF) {
		return 0, nil
	} else if errors.Is(err, io.ErrUnexpectedEOF) || err == nil && !strings.HasPrefix(string(header), "SQLite format 3\x00") {
		return 0, ErrDamaged
	} else if err != nil {
		return 0, err
	}
	if info, err := os.Stat(path + "-wal"); errors.Is(err, fs.ErrNotExist) || err == nil && info.Size() == 0 {
		return int(binary.BigEndian.Uint32(header[60:])), nil
	} else if err != nil {
		return 0, err
	}
	// There can be a newer one in the WAL. If the database is only read, that stays there.
	db, err := openSQLite(path, url.Values{"mode": {"ro"}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds())}})
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var version int
	err = db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version)
	var failure *sqlite.Error
	if errors.As(err, &failure) && slices.Contains([]int{sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB}, failure.Code()&0xff) {
		err = fmt.Errorf("%w: %w", ErrDamaged, err)
	}
	return version, err
}

// hasAnything reports whether there is something in a database that could be lost.
func hasAnything(path string) (bool, error) {
	for _, suffix := range slices.Concat([]string{""}, companions) {
		if info, err := os.Stat(path + suffix); err == nil && info.Size() > 0 && suffix != "-shm" {
			return true, nil
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}
