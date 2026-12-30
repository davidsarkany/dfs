package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// logOfServer starts the server, stops it once it has started, and returns its log.
func logOfServer(t *testing.T, dataDir string) string {
	t.Helper()
	return logOfServerUntil(t, dataDir, "server started")
}

// logOfServerUntil stops the server only when something is in the log.
func logOfServerUntil(t *testing.T, dataDir, text string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	env := map[string]string{"DFS_BASE_URL": "http://localhost", "DFS_DATA_DIR": dataDir, "DFS_LISTEN": "127.0.0.1:0", "DFS_MIN_FREE_SPACE": "1MB"}
	log := new(logBuffer)
	done := make(chan error, 1)
	go func() { done <- run(ctx, nil, func(name string) string { return env[name] }, nil, log, io.Discard) }()
	waitFor(t, text, func() bool {
		return strings.Contains(log.String(), text) || strings.Contains(log.String(), "server failed")
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("the server: %v\n%s", err, log)
	}
	return log.String()
}

// lockFile takes a lock like another process.
func lockFile(t *testing.T, path string, kind int) (release func()) {
	t.Helper()
	f := must(os.Open(path))
	if err := syscall.Flock(int(f.Fd()), kind|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { f.Close() })
	t.Cleanup(release)
	return release
}

// A Snapshot from before migrations can be the only way back. It goes only if it is certain that
// they have not happened.
func TestPendingSnapshotIsKeptInDoubt(t *testing.T) {
	const name = "before-migration-20260101-120000.db"
	// prepare returns a database that has been upgraded, and a whole Snapshot from before that.
	prepare := func(t *testing.T) (dir string, before []byte) {
		t.Helper()
		dir = oldDatabase(t, 8)
		before = must(os.ReadFile(databaseIn(dir)))
		takeOne(t, dir)
		for _, name := range snapshotsOf(t, dir, "before-migration") {
			if err := os.Remove(snapshotIn(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		return dir, before
	}
	pendingIn := func(dir string) string { return snapshotIn(dir, name+".pending") }

	t.Run("unreadable", func(t *testing.T) {
		dir, before := prepare(t)
		// Reading a directory fails, as from a broken disk.
		if err := os.Mkdir(pendingIn(dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if log := logOfServer(t, dir); !strings.Contains(log, "level=ERROR") || !strings.Contains(log, name) {
			t.Errorf("the log is\n%s", log)
		}
		if _, err := os.Stat(pendingIn(dir)); err != nil {
			t.Fatal(err)
		}
		// Once it can be read, it counts.
		if err := errors.Join(os.Remove(pendingIn(dir)), os.WriteFile(pendingIn(dir), before, 0o600)); err != nil {
			t.Fatal(err)
		}
		if log := logOfServer(t, dir); strings.Contains(log, "level=ERROR") {
			t.Errorf("the log is\n%s", log)
		}
		if got := snapshotsOf(t, dir, "before-migration"); !slices.Equal(got, []string{name}) {
			t.Errorf("there is %v", got)
		}
	})
	t.Run("damaged", func(t *testing.T) {
		for how, damage := range map[string]func(content []byte) []byte{
			"overwritten": func(c []byte) []byte { return append(c[:len(c)-4096:len(c)-4096], bytes.Repeat([]byte{0xa5}, 4096)...) },
			"shortened":   func(c []byte) []byte { return c[:len(c)-4096] },
			"no database": func(c []byte) []byte { return []byte("nonsense") },
			"empty":       func(c []byte) []byte { return nil },
		} {
			t.Run(how, func(t *testing.T) {
				dir, before := prepare(t)
				var older []string
				for day := range 7 {
					older = append(older, fmt.Sprintf("before-migration-2025010%d-120000.db", day+1))
					if err := os.WriteFile(snapshotIn(dir, older[day]), before, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				damaged := damage(before)
				if err := os.WriteFile(pendingIn(dir), damaged, 0o600); err != nil {
					t.Fatal(err)
				}
				if log := logOfServer(t, dir); !strings.Contains(log, "level=ERROR") || !strings.Contains(log, name) {
					t.Errorf("the log is\n%s", log)
				}
				got := snapshotsOf(t, dir, "before-migration")
				if want := append(slices.Clone(older), name+".pending"); !slices.Equal(got, want) {
					t.Errorf("there is %v, want %v", got, want)
				}
				if now, err := os.ReadFile(pendingIn(dir)); err != nil || !bytes.Equal(now, damaged) {
					t.Errorf("it has changed: %v", err)
				}
			})
		}
	})
}

// The header of a database can be intact although the rest is not. So the same version does not
// say that the Snapshot is of no use.
func TestPendingSnapshotOutlivesDamagedDatabase(t *testing.T) {
	const name = "before-migration-20260101-120000.db"
	dir := oldDatabase(t, 8)
	content := must(os.ReadFile(databaseIn(dir)))
	want := contentOf(t, databaseIn(dir))
	const other = "on-demand-20260102-120000.db"
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "snapshots"), 0o700), os.WriteFile(snapshotIn(dir, name+".pending"), content, 0o600),
		os.WriteFile(snapshotIn(dir, other), content, 0o600),
		os.WriteFile(databaseIn(dir), append(slices.Clone(content[:len(content)-4096]), bytes.Repeat([]byte{0xa5}, 4096)...), 0o600)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if log := tryServer(t, dir); !strings.Contains(log, "the Snapshot before that has failed") {
			t.Errorf("the log is\n%s", log)
		}
		if got := snapshotsOf(t, dir, "before-migration"); !slices.Equal(got, []string{name + ".pending"}) {
			t.Fatalf("there is %v", got)
		}
	}
	mustRun(t, dir, "restore", other)
	mustRun(t, dir, "restore", name) // it is one like the others now
	if got := contentOf(t, databaseIn(dir)); got != want {
		t.Errorf("there is\n%s\nwant\n%s", got, want)
	}
}

// Seven Snapshots from before migrations, whose content differs, and one that is pending.
func sevenAndPending(t *testing.T) (dir string, names []string, pending string) {
	t.Helper()
	dir = oldDatabase(t, 8)
	if err := os.Mkdir(filepath.Join(dir, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	for day := range 8 {
		names = append(names, fmt.Sprintf("before-migration-2026010%d-120000.db", day+1))
		damageIn(t, dir, "UPDATE users SET username = ?", names[day])
		if err := os.WriteFile(snapshotIn(dir, names[day]), must(os.ReadFile(databaseIn(dir))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damageIn(t, dir, "UPDATE users SET username = ?", adminName)
	pending = names[7] + ".pending"
	if err := os.Rename(snapshotIn(dir, names[7]), snapshotIn(dir, pending)); err != nil {
		t.Fatal(err)
	}
	return dir, names[:7], pending
}

// A restore settles the pending one, but must not lose the Snapshot that it is for.
func TestRestoreOfOldestSnapshotWithPendingOne(t *testing.T) {
	for _, isUpgraded := range []bool{false, true} {
		prepare := func(t *testing.T) (dir string, names []string, settled string) {
			dir, names, pending := sevenAndPending(t)
			if isUpgraded { // before the Snapshot could be settled
				aside := filepath.Join(dir, "aside")
				if err := os.Rename(filepath.Join(dir, "snapshots"), aside); err != nil {
					t.Fatal(err)
				}
				takeOne(t, dir)
				if err := errors.Join(os.RemoveAll(filepath.Join(dir, "snapshots")), os.Rename(aside, filepath.Join(dir, "snapshots"))); err != nil {
					t.Fatal(err)
				}
			}
			return dir, names, strings.TrimSuffix(pending, ".pending")
		}

		t.Run(fmt.Sprintf("upgraded: %v, fails", isUpgraded), func(t *testing.T) {
			dir, names, settled := prepare(t)
			// It fails for a Snapshot that is damaged: nothing has changed.
			const damaged = "daily-20260101-120000.db"
			if err := os.WriteFile(snapshotIn(dir, damaged), []byte("nonsense"), 0o600); err != nil {
				t.Fatal(err)
			}
			before := everything(t, dir)
			expectFailure(t, dir, "damaged", "restore", damaged)
			expectUnchanged(t, dir, before)
			// It fails right before its decision: nothing is lost.
			inTheWay := filepath.Join(dir, "restored-at.new")
			if err := os.MkdirAll(filepath.Join(inTheWay, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
			expectFailure(t, dir, "", "restore", names[0])
			if got := snapshotsOf(t, dir, "before-migration"); !slices.Equal(got, append(slices.Clone(names), settled)) {
				t.Errorf("after the failure, there is %v", got)
			}
		})

		t.Run(fmt.Sprintf("upgraded: %v, succeeds", isUpgraded), func(t *testing.T) {
			dir, names, settled := prepare(t)
			want := contentOf(t, snapshotIn(dir, names[0]))
			mustRun(t, dir, "restore", names[0])
			if got := contentOf(t, databaseIn(dir)); got != want {
				t.Errorf("there is\n%s\nwant\n%s", got, want)
			}
			if got := snapshotsOf(t, dir, "before-migration"); !slices.Equal(got, append(slices.Clone(names[1:]), settled)) {
				t.Errorf("after the restore, there is %v", got)
			}
		})
	}
}

// After a restore, versions say nothing about an upgrade before it. So what cannot be settled
// then gets out of the way for good, whatever any clock says.
func TestRestoreKeepsPendingSnapshotThatItCannotRead(t *testing.T) {
	for _, taken := range []string{"20200101-120000", "20990101-120000"} {
		t.Run(taken, func(t *testing.T) {
			dir := oldDatabase(t, 8)
			content := must(os.ReadFile(databaseIn(dir)))
			takeOne(t, dir)
			name, other := "before-migration-"+taken+".db", "on-demand-20260102-120000.db"
			if err := errors.Join(os.Mkdir(snapshotIn(dir, name+".pending"), 0o700), os.WriteFile(snapshotIn(dir, other), content, 0o600)); err != nil {
				t.Fatal(err)
			}
			kept := snapshotIn(dir, name+".kept")
			for n := range 2 { // there can already be one with that name
				if said := mustRun(t, dir, "restore", other); !strings.Contains(said, filepath.Base(kept)) || !strings.Contains(said, "has been restored") {
					t.Errorf("the restore says %s", said)
				}
				if n == 0 {
					if err := os.Mkdir(snapshotIn(dir, name+".pending"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := os.Stat(kept + "-2"); err != nil {
				t.Error(err)
			}
			// The disk works again.
			if err := errors.Join(os.Remove(kept), os.WriteFile(kept, content, 0o600)); err != nil {
				t.Fatal(err)
			}
			logOfServer(t, dir)
			logOfServer(t, dir)
			if now, err := os.ReadFile(kept); err != nil || !bytes.Equal(now, content) {
				t.Errorf("it has changed: %v", err)
			}
			// Whoever wants it gives it its name back.
			if err := os.Rename(kept, snapshotIn(dir, name)); err != nil {
				t.Fatal(err)
			}
			mustRun(t, dir, "restore", name)
		})
	}
}

// Every attempt takes a Snapshot. They neither pile up nor push out older ones.
func TestServerKilledAgainAndAgainWhileUpgrading(t *testing.T) {
	dir, names, pending := sevenAndPending(t)
	// The upgrade has to wait for this one, but not the Snapshot before it.
	db := must(sql.Open("sqlite", databaseIn(dir)+"?_txlock=immediate"))
	defer db.Close()
	tx := must(db.Begin())
	defer tx.Rollback()
	for range 4 {
		_, wait, kill := startCommand(t, dir, "clean-content") // like a server, it upgrades first
		waitFor(t, "a new Snapshot instead of the last one", func() bool {
			got := snapshotsOf(t, dir, "before-migration")
			return len(got) == 8 && !slices.Contains(got, pending)
		})
		kill()
		if output, err := wait(); err == nil || err.Error() != "signal: killed" {
			t.Fatalf("this is no test: it has ended by itself: %v\n%s", err, output)
		}
		got := snapshotsOf(t, dir, "before-migration")
		if len(got) != 8 || !slices.Equal(got[:7], names) || !strings.HasSuffix(got[7], ".pending") {
			t.Fatalf("there is %v", got)
		}
		pending = got[7]
	}
	tx.Rollback()
	db.Close()
	want := contentOf(t, databaseIn(dir))
	logOfServer(t, dir)
	got := snapshotsOf(t, dir, "before-migration")
	if len(got) != 7 || !slices.Equal(got[:6], names[1:]) || contentOf(t, snapshotIn(dir, got[6])) != want {
		t.Errorf("after the upgrade, there is %v", got)
	}
}

// A restore that was killed after its decision could not remove the oldest Snapshots any more.
func TestServerKeepsSevenAfterInterruptedRestore(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", "restored"); err != nil {
		t.Fatal(stderr)
	}
	name := takeOne(t, dir)
	snapshot, want := must(os.ReadFile(snapshotIn(dir, name))), contentOf(t, snapshotIn(dir, name))
	kinds := []string{"before-migration", "before-restore"}
	names := map[string][]string{}
	for _, kind := range kinds {
		for day := range 8 {
			names[kind] = append(names[kind], fmt.Sprintf("%s-2026010%d-120000.db", kind, day+1))
			if err := os.WriteFile(snapshotIn(dir, names[kind][day]), snapshot, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	damageIn(t, dir, "UPDATE users SET username = ?", adminName)
	if err := os.WriteFile(filepath.Join(dir, "dfs.db.restore"), snapshot, 0o600); err != nil {
		t.Fatal(err)
	}
	expect := func(first int) {
		t.Helper()
		for _, kind := range kinds {
			if got := snapshotsOf(t, dir, kind); !slices.Equal(got, names[kind][first:]) {
				t.Errorf("there is %v", got)
			}
		}
	}

	// The server does not wait for somebody who is taking a Snapshot.
	release := lockFile(t, filepath.Join(dir, "snapshots"), syscall.LOCK_EX)
	logOfServer(t, dir)
	expect(0)
	release()
	logOfServer(t, dir)
	expect(1)
	if got := contentOf(t, databaseIn(dir)); got != want {
		t.Errorf("there is\n%s\nwant\n%s", got, want)
	}
	if got := snapshotsOf(t, dir, "on-demand"); !slices.Equal(got, []string{name}) {
		t.Errorf("there is %v", got)
	}

	// If it does not work, the server starts nevertheless.
	snapshots := filepath.Join(dir, "snapshots")
	if err := errors.Join(os.RemoveAll(snapshots), os.WriteFile(snapshots, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	if log := logOfServer(t, dir); !strings.Contains(log, "cannot remove the oldest Snapshots") || !strings.Contains(log, "server started") {
		t.Errorf("the log is\n%s", log)
	}
}

// What is not for a Snapshot is never in the directory that people copy, not even for a moment.
func TestScratchIsNotAmongSnapshots(t *testing.T) {
	s := startService(t)
	secret := bytes.Repeat([]byte("secret!!"), 4)
	s.damage(t, "INSERT INTO download_windows VALUES (?, ?)", secret, time.Now().Unix()) // or a server would forget it at once
	s.damage(t, "CREATE TRIGGER hold BEFORE DELETE ON download_windows BEGIN SELECT test_hold('scratch'); END")
	s.Stop()
	h := newHold(t, "scratch")
	done := make(chan error, 1)
	go func() {
		_, stderr, err := command(s.dataDir, "", "snapshot")
		if err != nil {
			err = errors.New(stderr)
		}
		done <- err
	}()
	h.waitUntilReached(t)
	found := 0
	for name, content := range everything(t, s.dataDir) {
		if !strings.Contains(content, string(secret)) {
			continue
		}
		found++
		if strings.HasPrefix(name, "snapshots") {
			t.Errorf("it is in %s", name)
		}
	}
	if found < 2 { // the database, and the copy
		t.Errorf("this test finds the secret in %d files", found)
	}
	// A server that starts now does not take away what is in use, and does not wait.
	logOfServer(t, s.dataDir)
	h.release()
	if err := <-done; err != nil {
		t.Error(err)
	}
	expectNoScratch(t, s.dataDir)
}

func TestServerRemovesScratch(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	takeOne(t, dir)
	logOfServerUntil(t, dir, "daily Snapshot taken") // or the next start would take it
	leaveScratch(t, dir)
	if log := logOfServer(t, dir); strings.Contains(log, "Snapshot taken") {
		t.Fatalf("this is no test: a Snapshot has removed it\n%s", log)
	}
	expectNoScratch(t, dir)
}

// Whoever has seen that something must be prepared goes on when somebody else has done it, even
// if that one keeps the database open for long.
func TestStartWhileCommandWaitsForPassword(t *testing.T) {
	dir := t.TempDir()
	stdin, wait, _ := startCommand(t, dir, "create-admin", adminName)
	waitFor(t, "the first process to have the database open", func() bool {
		// It shares the lock then. While it still creates the database, nobody else can.
		lock, err := os.Open(filepath.Join(dir, "database.lock"))
		if err != nil {
			return false
		}
		defer lock.Close()
		if syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) != nil {
			return false
		}
		for _, fd := range must(filepath.Glob("/proc/[0-9]*/fd/*")) {
			if to, err := os.Readlink(fd); err == nil && to == databaseIn(dir) && !strings.HasPrefix(fd, "/proc/"+strconv.Itoa(os.Getpid())+"/") {
				return true
			}
		}
		return false
	})
	// To the others, it looks as if there was something to do.
	if err := os.WriteFile(databaseIn(dir)+".restore", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	said := make(chan string, 1)
	go func() {
		_, stderr, err := command(dir, "", "snapshot")
		if err != nil {
			said <- stderr
		}
		close(said)
	}()
	waitFor(t, "the command that has to wait", func() bool { return strings.Contains(allStacks(), "store.pause(") })
	// Both must have seen it, and wait for the one that has the database open.
	bothWait := make(chan bool, 1)
	go func() {
		waiting := map[string]bool{} // by the first word that differs, which is their number
		bothWait <- eventually(func() bool {
			for stack := range strings.SplitSeq(allStacks(), "\n\n") {
				if strings.Contains(stack, "store.pause(") && strings.Contains(stack, "store.open(") && !strings.Contains(stack, "store.openIfReady(") {
					waiting[strings.Fields(stack)[1]] = true
				}
			}
			return len(waiting) == 2
		})
		os.Remove(databaseIn(dir) + ".restore")
	}()
	logOfServer(t, dir)
	if !<-bothWait {
		t.Error("the command and the server have not both waited")
	}
	if failure := <-said; failure != "" {
		t.Errorf("the command: %s", failure)
	}
	io.WriteString(stdin, adminPassword+"\n")
	if output, err := wait(); err != nil {
		t.Errorf("create-admin: %v, %s", err, output)
	}
}

// Commands that look at the same moment whether a server runs are no server.
func TestCommandsAreNotTakenForServer(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	name := takeOne(t, dir)
	release := lockFile(t, filepath.Join(dir, "database.lock"), syscall.LOCK_SH) // like a command that waits
	defer release()
	var restores sync.WaitGroup
	for range 8 {
		restores.Go(func() { expectFailure(t, dir, "another command is using the database", "restore", name) })
	}
	restores.Wait()
}

// The 24 hours begin when the Snapshot takes its place, however long everything before took.
func TestTimeOfRestoreIsItsEnd(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	name := takeOne(t, dir)
	release := lockFile(t, filepath.Join(dir, "snapshots"), syscall.LOCK_EX) // so it cannot put the present one aside
	done := make(chan string, 1)
	go func() {
		_, stderr, _ := command(dir, "", "restore", name)
		done <- stderr
	}()
	waitFor(t, "the copy", func() bool {
		_, err := os.Stat(databaseIn(dir) + ".new")
		return err == nil
	})
	time.Sleep(2 * time.Second)
	earliest := time.Now()
	release()
	if stderr := <-done; stderr != "" {
		t.Fatal(stderr)
	}
	if at, err := time.Parse(time.RFC3339, strings.TrimSpace(string(must(os.ReadFile(filepath.Join(dir, "restored-at")))))); err != nil || at.Before(earliest) {
		t.Errorf("it says %v, %v, but it was after %v", at, err, earliest)
	}
}
