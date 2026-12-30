package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// keepAfterRestore is how long nothing is removed by itself after a restore, see KeepUntil.
const keepAfterRestore = 24 * time.Hour

// These files are in the data directory while a Snapshot is being restored, see Restore.
const (
	copiedName    = "dfs.db.new"     // can be incomplete, and is worth nothing
	restoringName = "dfs.db.restore" // is complete, and is the database from now on
)

// restoredAtName is the file with the time of the last restore. It is not in the database,
// because that can be from an older version, which has no place for it.
const restoredAtName = "restored-at"

// Restored says what has become of the database that was there before a restore. If all of it is
// empty, there was none.
type Restored struct {
	Before string // the name of its Snapshot
	// Damaged is the name of a copy in the data directory, if there could be no Snapshot. The
	// reason is Why.
	Damaged string
	Why     error
	// Doubts say which Snapshots from before an upgrade cannot be used, and what has become of
	// them. That does not keep a restore from being done.
	Doubts error
}

// Restore puts the Snapshot with a name in the place of the database. The present database is put
// aside first: as a Snapshot, or as it is if it is damaged. If there is no such Snapshot, the
// error is ErrNotFound. It can also be ErrDamaged, a NewerError or ErrServerRunning. Whatever the
// error, the database is still the one from before.
//
// It can be interrupted at any moment. Everything is prepared in other files first. Then one
// rename decides: from then on, the file restoringName is the database, and whoever wants to
// open it calls finishRestore before. So SQLite never sees the new database together with a WAL
// of the old one.
func Restore(ctx context.Context, dataDir, name string, clock func() time.Time) (Restored, error) {
	snapshot, ok := parseSnapshot(name) // so it cannot be a path
	if !ok {
		return Restored{}, ErrNotFound
	}
	source := snapshotPath(dataDir, snapshot)
	if info, err := os.Lstat(source); errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
		return Restored{}, ErrNotFound
	} else if err != nil {
		return Restored{}, err
	}
	release, err := ownDatabase(ctx, dataDir)
	if err != nil {
		return Restored{}, err
	}
	defer release()
	if isInterrupted, err := isRestoring(dataDir); err != nil {
		return Restored{}, err
	} else if isInterrupted {
		if err := finishRestore(dataDir); err != nil {
			return Restored{}, err
		}
	}

	copied := filepath.Join(dataDir, copiedName)
	defer os.Remove(copied) // there is none if it has become the database
	if err := copyFile(source, copied); err != nil {
		return Restored{}, nameDiskFull(err)
	}
	// Check the copy, not the Snapshot: it is what will be used.
	if version, err := schemaVersion(ctx, copied); err == nil && version > latestVersion {
		return Restored{}, &NewerError{version, latestVersion}
	}
	if _, err := checkDatabase(ctx, copied); err != nil {
		return Restored{}, err
	}
	now := clock()
	done, err := putAside(ctx, dataDir, now)
	if err != nil {
		return Restored{}, fmt.Errorf("the present database cannot be put aside: %w", nameDiskFull(err))
	}
	if done.Doubts, err = settleForRestore(ctx, dataDir); err != nil {
		return Restored{Doubts: done.Doubts}, fmt.Errorf("the Snapshots from before an upgrade cannot be settled: %w", err)
	}
	failed := Restored{Doubts: done.Doubts}
	// If it goes no further than this, the old database is just kept from removing something.
	// Everything until here can have taken long. The time is in whole seconds, but never too
	// early.
	restoredAt := clock().Add(time.Second - 1).Truncate(time.Second)
	if err := writeFile(filepath.Join(dataDir, restoredAtName), restoredAt.UTC().Format(time.RFC3339)+"\n"); err != nil {
		return failed, nameDiskFull(err)
	}
	if err := ctx.Err(); err != nil {
		return failed, err
	}
	if err := os.Rename(copied, filepath.Join(dataDir, restoringName)); err != nil {
		return failed, err
	}
	if err := finishRestore(dataDir); err != nil {
		return done, fmt.Errorf("the Snapshot will be the database after the next start of the server or a command, but not yet: %w", err)
	}
	// Only now, because the Snapshot that was restored could be the oldest one.
	unlock, err := lockSnapshots(ctx, dataDir)
	if err == nil {
		err = errors.Join(rotateSnapshots(dataDir, BeforeRestore, now), rotateSnapshots(dataDir, BeforeMigration, now))
		unlock()
	}
	if err != nil {
		return done, fmt.Errorf("the Snapshot has been restored, but older ones cannot be removed: %w", err)
	}
	return done, nil
}

// isRestoring reports whether a restore was interrupted after it had been decided.
func isRestoring(dataDir string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dataDir, restoringName))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// finishRestore makes the file restoringName the database. If it is interrupted, it can be called
// again. The caller owns the database.
func finishRestore(dataDir string) error {
	// The deciding rename must be on the disk for sure before anything of the old database goes,
	// or after a power failure there could be the old one without its WAL. Whoever did the rename
	// may have been interrupted before that.
	if err := syncDir(dataDir); err != nil {
		return err
	}
	database := filepath.Join(dataDir, databaseName)
	for _, suffix := range companions {
		if err := removeIfThere(database + suffix); err != nil {
			return err
		}
	}
	// They must be gone for sure before the new database is there.
	if err := syncDir(dataDir); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(dataDir, restoringName), database); err != nil {
		return err
	}
	return syncDir(dataDir)
}

// putAside keeps the present database, however it is. It changes nothing about it. The caller
// owns it.
func putAside(ctx context.Context, dataDir string, now time.Time) (Restored, error) {
	database := filepath.Join(dataDir, databaseName)
	if exists, err := hasAnything(database); err != nil || !exists {
		return Restored{}, err
	}
	unlock, err := lockSnapshots(ctx, dataDir)
	if err != nil {
		return Restored{}, err
	}
	defer unlock()
	before, why := addSnapshot(dataDir, BeforeRestore, now, "", func(scratch, path string) error {
		// Without the file itself, there are only companions. SQLite would delete a WAL then.
		if info, err := os.Stat(database); errors.Is(err, fs.ErrNotExist) || err == nil && info.Size() == 0 {
			return fmt.Errorf("%w: %s is empty or gone", ErrDamaged, databaseName)
		}
		return writeSnapshotOf(ctx, database, scratch, path)
	})
	if why == nil {
		return Restored{Before: before.Name}, nil
	} else if ctx.Err() != nil {
		return Restored{}, ctx.Err()
	}

	// Under this name, SQLite finds the companions, so tools that repair a database can use it.
	name := databaseName + ".damaged-" + now.UTC().Format(snapshotTime)
	for n := 2; ; n++ {
		if isFree, err := isFreeForDatabase(filepath.Join(dataDir, name)); err != nil {
			return Restored{}, errors.Join(why, err)
		} else if isFree {
			break
		}
		name = fmt.Sprintf("%s.damaged-%s-%d", databaseName, now.UTC().Format(snapshotTime), n)
	}
	// What has been kept: the database, or if that is gone, one of its companions.
	damaged := ""
	var made []string
	for _, suffix := range slices.Concat(companions, []string{""}) { // the most important one last
		if suffix == "-shm" { // only an index, and SQLite makes it again
			continue
		}
		path := filepath.Join(dataDir, name+suffix)
		made = append(made, path) // also if only a part of it can be copied
		if err := copyFile(database+suffix, path); err == nil {
			damaged = name + suffix
		} else if !errors.Is(err, fs.ErrNotExist) {
			return Restored{}, errors.Join(why, err, removeAll(made))
		}
	}
	return Restored{Damaged: damaged, Why: why}, syncDir(dataDir)
}

// isFreeForDatabase reports whether there is neither a file at a path nor a companion of one:
// from a database that was gone, only those have been put aside.
func isFreeForDatabase(path string) (bool, error) {
	for _, suffix := range slices.Concat([]string{""}, companions) {
		if _, err := os.Lstat(path + suffix); err == nil {
			return false, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return true, nil
}

// copyFile copies a file for sure onto the disk, with a mode that keeps others away. It replaces
// what is there.
func copyFile(from, to string) error {
	source, err := os.Open(from)
	if err != nil {
		return err
	}
	defer source.Close()
	return writeFrom(to, source)
}

func writeFrom(path string, content io.Reader) error {
	if err := removeIfThere(path); err != nil { // it could have another mode
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, content)
	return errors.Join(err, f.Sync(), f.Close())
}

// writeFile replaces a file in one step, so that a crash leaves no incomplete one.
func writeFile(path, content string) error {
	if err := writeFrom(path+".new", strings.NewReader(content)); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

// KeepUntil returns until when neither Expired Files nor abandoned Uploads may be removed. If a
// wrong Snapshot was restored, some of them can still be needed. It is zero, or has passed, if
// there was no restore lately.
func (s *Store) KeepUntil() time.Time { return s.keepUntil }

func readKeepUntil(dataDir string) (time.Time, error) {
	path := filepath.Join(dataDir, restoredAtName)
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	} else if err != nil {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(content)))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is damaged; it must have the time of the last restore, like 2026-12-27T12:00:00Z, and can be deleted if that is more than 24 hours ago", path)
	}
	return at.Add(keepAfterRestore), nil
}
