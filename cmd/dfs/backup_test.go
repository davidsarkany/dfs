package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

// snapshotsOf returns the names of the Snapshots of a kind, the oldest one first.
func snapshotsOf(t *testing.T, dataDir, kind string) (names []string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, "snapshots"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), kind+"-") {
			names = append(names, entry.Name())
		}
	}
	// As text, "…-2.db" would come before "….db" of the same second, and "…-10.db" before both.
	number := func(name string) (n int) {
		fmt.Sscanf(strings.TrimPrefix(name, kind)[len("-20060102-150405"):], "-%d", &n)
		return n
	}
	slices.SortFunc(names, func(a, b string) int {
		if n := len(kind) + len("-20060102-150405"); len(a) < n || len(b) < n || a[:n] != b[:n] {
			return strings.Compare(a, b)
		}
		return number(a) - number(b)
	})
	return names
}

// mustRun runs a command that must succeed and returns what it says.
func mustRun(t *testing.T, dataDir string, args ...string) string {
	t.Helper()
	stdout, stderr, err := command(dataDir, "", args...)
	if err != nil {
		t.Fatalf("%v: %s", args, stderr)
	}
	return stdout
}

// expectFailure runs a command that must fail and say why.
func expectFailure(t *testing.T, dataDir, why string, args ...string) {
	t.Helper()
	if stdout, stderr, err := command(dataDir, adminPassword, args...); err == nil || !strings.Contains(stderr, why) {
		t.Errorf("%v: %v, want %q\n%s%s", args, err, why, stdout, stderr)
	}
}

func takeOne(t *testing.T, dataDir string) (name string) {
	t.Helper()
	name = strings.TrimSpace(mustRun(t, dataDir, "snapshot"))
	if !regexp.MustCompile(`^on-demand-\d{8}-\d{6}(-\d+)?\.db$`).MatchString(name) {
		t.Fatalf("the Snapshot is %q", name)
	}
	return name
}

// contentOf returns all records of a database, by table, without those that no Snapshot has. The
// order in a table counts.
func contentOf(t *testing.T, path string) string {
	t.Helper()
	db := must(sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	db.SetMaxOpenConns(1)
	read := func(query string) (rows [][]any) {
		t.Helper()
		result, err := db.Query(query)
		if err != nil {
			t.Fatal(err)
		}
		defer result.Close()
		for columns := must(result.Columns()); result.Next(); {
			row, places := make([]any, len(columns)), make([]any, len(columns))
			for i := range row {
				places[i] = &row[i]
			}
			if err := result.Scan(places...); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, row)
		}
		if err := result.Err(); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	var all strings.Builder
	fmt.Fprintln(&all, "version", read("PRAGMA user_version"))
	for _, table := range read("SELECT name, sql FROM sqlite_schema WHERE type = 'table' ORDER BY name") {
		if name := table[0].(string); name != "sign_ins" && name != "download_windows" {
			fmt.Fprintln(&all, name, table[1], read("SELECT * FROM "+name))
		}
	}
	return all.String()
}

func databaseIn(dataDir string) string { return filepath.Join(dataDir, "dfs.db") }

func snapshotIn(dataDir, name string) string { return filepath.Join(dataDir, "snapshots", name) }

// A File, an Upload, a User and an API Key are there again after a restore, and what has
// happened since is undone. The restore itself can be undone too.
func TestSnapshotAndRestore(t *testing.T) {
	dir := t.TempDir()
	s := startServiceIn(t, dir, "", 0)
	s.stopClock() // so only the order of the records tells the Files apart
	admin := signedInDevice(t, s.URL)
	var states []uploadState
	for i := range 12 {
		states = append(states, admin.upload(fmt.Sprintf("same time %d", i), fmt.Sprint(i)))
	}
	for i := 0; i < 12; i += 3 { // with gaps
		expectDone(t, admin.deleteFile(states[i].File.ID))
	}
	states = append(states, admin.upload("protected", "secret"))
	admin.setDownloadPassword(states[12].File.ID, filePassword)
	key := admin.createKey("backup")
	_, evePage := admin.addUser("eve", "User")
	half := admin.startHalf(dir, "half")
	list := fmt.Sprint(admin.files().Files)

	name := takeOne(t, dir)
	before := contentOf(t, databaseIn(dir))
	if got := contentOf(t, snapshotIn(dir, name)); got != before {
		t.Errorf("the Snapshot has\n%s\nwant\n%s", got, before)
	}
	expectDone(t, admin.deleteFile(states[1].File.ID))
	later := admin.upload("later", "later")
	admin.disable(evePage)
	expectDone(t, admin.revokeKey(key.id))
	after := contentOf(t, databaseIn(dir))

	expectFailure(t, dir, "a server is using", "restore", name)
	if contentOf(t, databaseIn(dir)) != after || len(snapshotsOf(t, dir, "before-restore")) != 0 {
		t.Error("a restore that was refused has changed something")
	}
	s.Stop()
	if said := mustRun(t, dir, "restore", name); !strings.Contains(said, name+" has been restored") {
		t.Errorf("the restore says: %s", said)
	}
	if got := contentOf(t, databaseIn(dir)); got != before {
		t.Errorf("after the restore, there is\n%s\nwant\n%s", got, before)
	}

	cookies := admin.http.Jar.Cookies(must(url.Parse(admin.base)))
	s = startServiceIn(t, dir, strings.TrimSuffix(admin.base, "/"), 0)
	again := newDevice(t, s.URL)
	again.http.Jar.SetCookies(must(url.Parse(s.URL)), cookies)
	expectSignedOut(t, again)
	admin = signedInDevice(t, s.URL)
	files := admin.files().Files
	if !files[slices.IndexFunc(files, func(f listedFile) bool { return f.ID == states[1].File.ID })].ContentMissing {
		t.Error("the File that was deleted after the Snapshot is not a Missing File")
	}
	for i := range files {
		files[i].ContentMissing = false
	}
	if got := fmt.Sprint(files); got != list {
		t.Errorf("the list is\n%s\nwant\n%s", got, list)
	}
	admin.expectContent(states[2], "2")
	expectAsked(t, newDevice(t, s.URL).get(path(t, states[12].File.DirectLink)), "Please enter")
	expectPage(t, admin.get(path(t, later.File.DirectLink)), http.StatusNotFound, "Not available")
	admin.expectUserRow("eve", "User Active Files: 0 (0 B) Unfinished uploads: 0 (0 B)")
	key.base = s.URL
	expectPage(t, key.ask("files"), http.StatusOK, "protected")
	admin.expectHalf(dir, half)
	s.Stop()

	aside := snapshotsOf(t, dir, "before-restore")
	if len(aside) != 1 {
		t.Fatalf("put aside: %v", aside)
	}
	mustRun(t, dir, "restore", aside[0])
	if got := contentOf(t, databaseIn(dir)); got != after {
		t.Errorf("after undoing the restore, there is\n%s\nwant\n%s", got, after)
	}
}

// Whoever has a Snapshot must not learn who was there, also not from bytes that SQLite does not
// use any more.
func TestSnapshotHasNoTraces(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File

	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink)), http.StatusOK, "content")
	for i := range 300 { // enough for several pages
		s.damage(t, "INSERT INTO download_windows VALUES (randomblob(32), ?)", time.Now().Unix()+int64(i))
		if i%3 == 0 {
			s.damage(t, "INSERT INTO sign_ins SELECT randomblob(32), id, ? FROM users", time.Now().Unix())
		}
	}
	var secrets [][]byte
	db := must(sql.Open("sqlite", databaseIn(s.dataDir)+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	rows := must(db.Query("SELECT recipient FROM download_windows UNION ALL SELECT token_hash FROM sign_ins"))
	for rows.Next() {
		var secret []byte
		if err := rows.Scan(&secret); err != nil {
			t.Fatal(err)
		}
		secrets = append(secrets, secret)
	}
	rows.Close()
	if len(secrets) < 400 {
		t.Fatalf("only %d secrets", len(secrets))
	}
	// Some are deleted before the Snapshot, and others take a part of their place.
	s.damage(t, "DELETE FROM download_windows WHERE started_at % 2 = 0")
	s.damage(t, "DELETE FROM sign_ins WHERE token_hash < x'80'")
	for i := range 20 {
		s.damage(t, "INSERT INTO used_ids VALUES (?)", fmt.Sprint("some-id-", i))
	}
	traces := func(content []byte) (n int) {
		for _, secret := range secrets {
			if bytes.Contains(content, secret[8:24]) {
				n++
			}
		}
		return n
	}

	name := takeOne(t, s.dataDir)
	live := slices.Concat(must(os.ReadFile(databaseIn(s.dataDir))), must(os.ReadFile(databaseIn(s.dataDir)+"-wal")))
	if n := traces(live); n != len(secrets) {
		t.Fatalf("this test finds only %d of %d secrets where they must be", n, len(secrets))
	}
	snapshot := must(os.ReadFile(snapshotIn(s.dataDir, name)))
	if n := traces(snapshot); n != 0 {
		t.Errorf("%d of %d secrets are in the Snapshot", n, len(secrets))
	}
	if key := must(os.ReadFile(filepath.Join(s.dataDir, "fingerprint.key"))); bytes.Contains(snapshot, key) {
		t.Error("the key for fingerprints is in the Snapshot")
	}

	entries := must(os.ReadDir(filepath.Join(s.dataDir, "snapshots")))
	if len(entries) != 1 {
		t.Errorf("there is %v", entries)
	}
	for path, want := range map[string]os.FileMode{"snapshots": 0o700, "snapshots/" + name: 0o600} {
		if mode := must(os.Stat(filepath.Join(s.dataDir, path))).Mode().Perm(); mode != want {
			t.Errorf("%s has mode %v", path, mode)
		}
	}
}

func TestDailySnapshot(t *testing.T) {
	log := new(logBuffer)
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(log))
	s.stopClock()
	foreign := snapshotIn(s.dataDir, "daily-backup.db")
	expect := func(want int, when string) []string {
		t.Helper()
		got := slices.DeleteFunc(snapshotsOf(t, s.dataDir, "daily"), func(name string) bool { return name == filepath.Base(foreign) })
		if len(got) != want {
			t.Fatalf("%s: there is %v, want %d", when, got, want)
		}
		return got
	}
	s.TakeDailySnapshot()
	expect(1, "at the first start")
	s.TakeDailySnapshot()
	s.wait(day - time.Second)
	s.TakeDailySnapshot()
	expect(1, "before a day has passed")
	if err := os.WriteFile(foreign, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	onDemand := takeOne(t, s.dataDir)
	s.wait(time.Second)
	s.TakeDailySnapshot()
	expect(2, "after a day")

	first := expect(2, "after a day")[0]
	for range 5 {
		s.wait(day)
		s.TakeDailySnapshot()
	}
	if expect(7, "after 6 days")[0] != first {
		t.Error("the first one has gone too early")
	}
	s.wait(day)

	// It fails, because something is in the way.
	dir, aside := filepath.Join(s.dataDir, "snapshots"), filepath.Join(s.dataDir, "aside")
	if err := errors.Join(os.Rename(dir, aside), os.WriteFile(dir, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	failures := func() int { return strings.Count(log.String(), "the daily Snapshot has failed") }
	s.TakeDailySnapshot()
	s.wait(time.Hour - time.Second)
	s.TakeDailySnapshot()
	if failures() != 1 {
		t.Errorf("%d failures in the log:\n%s", failures(), log)
	}
	expectPage(t, newDevice(t, s.URL).get("/-/health"), http.StatusOK, "ok")
	s.wait(time.Second)
	s.TakeDailySnapshot()
	if failures() != 2 {
		t.Errorf("it was not tried again after an hour:\n%s", log)
	}
	if err := errors.Join(os.Remove(dir), os.Rename(aside, dir)); err != nil {
		t.Fatal(err)
	}
	expect(7, "after the failures")
	s.wait(time.Hour)
	s.TakeDailySnapshot()
	if expect(7, "after a week")[0] == first {
		t.Error("the first one is still there")
	}
	if got := snapshotsOf(t, s.dataDir, "on-demand"); !slices.Equal(got, []string{onDemand}) {
		t.Errorf("on demand: %v", got)
	}
	if string(must(os.ReadFile(foreign))) != "mine" {
		t.Error("a file that is not from DFS has changed")
	}
}

// Snapshots with a time in the future neither count as the last one nor push out new ones.
func TestDailySnapshotWithClockThatWasWrong(t *testing.T) {
	s := startService(t)
	s.stopClock()
	s.wait(1000 * day)
	for range 7 {
		s.TakeDailySnapshot()
		s.wait(day)
	}
	late := snapshotsOf(t, s.dataDir, "daily")
	s.wait(-1007 * day)
	for n := range 8 {
		s.TakeDailySnapshot()
		s.TakeDailySnapshot()
		want := min(n+1, 7)
		got := snapshotsOf(t, s.dataDir, "daily")
		right := slices.DeleteFunc(slices.Clone(got), func(name string) bool { return slices.Contains(late, name) })
		if len(got) != 7 || len(right) != want {
			t.Fatalf("day %d: %v, want %d with the right time", n, got, want)
		}
		s.wait(day)
	}
}

// A Snapshot that would be damaged is not kept, and the older ones stay.
func TestDamagedDatabaseGivesNoSnapshot(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, dir string){
		"a record refers to nothing": func(t *testing.T, dir string) {
			damageIn(t, dir, "INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at) VALUES ('x', 'x', 99, 'x', 1, 1)")
		},
		"a page is overwritten": func(t *testing.T, dir string) {
			page := int64(must(os.Stat(databaseIn(dir))).Size()) - 4096
			f := must(os.OpenFile(databaseIn(dir), os.O_WRONLY, 0))
			defer f.Close()
			must(f.WriteAt(bytes.Repeat([]byte{0xa5}, 4096), page))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
				t.Fatal(stderr)
			}
			for range 8 {
				takeOne(t, dir)
			}
			before := snapshotsOf(t, dir, "on-demand")
			if len(before) != 7 {
				t.Fatalf("there is %v", before)
			}
			damage(t, dir)
			for range 2 {
				expectFailure(t, dir, "", "snapshot")
			}
			if entries := must(os.ReadDir(filepath.Join(dir, "snapshots"))); len(entries) != 7 || !slices.Equal(snapshotsOf(t, dir, "on-demand"), before) {
				t.Errorf("there is %v, want %v", entries, before)
			}
			mustRun(t, dir, "restore", before[6])
			takeOne(t, dir)
		})
	}
}

// startCommand runs a command as a process of its own, whose standard input stays open.
func startCommand(t *testing.T, dataDir string, args ...string) (stdin io.WriteCloser, wait func() (string, error), kill func()) {
	t.Helper()
	cmd := exec.Command(must(os.Executable()), args...)
	cmd.Env = append(os.Environ(), "DFS_TEST_RUN_PROGRAM=1", "DFS_DATA_DIR="+dataDir, "GORACE=atexit_sleep_ms=0")
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	stdin = must(cmd.StdinPipe())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	wait = sync.OnceValues(func() (string, error) {
		err := cmd.Wait()
		return output.String(), err
	})
	kill = func() { cmd.Process.Kill() }
	t.Cleanup(func() {
		kill()
		wait()
	})
	return stdin, wait, kill
}

func TestSimultaneousSnapshots(t *testing.T) {
	s := startService(t)
	signedInDevice(t, s.URL).upload("x", "content")
	want := contentOf(t, databaseIn(s.dataDir))
	seen := map[string]bool{}
	for range 2 {
		var waits []func() (string, error)
		for range 5 {
			_, wait, _ := startCommand(t, s.dataDir, "snapshot")
			waits = append(waits, wait)
		}
		s.TakeDailySnapshot()
		for _, wait := range waits {
			output, err := wait()
			if err != nil || seen[output] {
				t.Errorf("%v, %s", err, output)
			}
			seen[output] = true
		}
	}
	names := slices.Concat(snapshotsOf(t, s.dataDir, "on-demand"), snapshotsOf(t, s.dataDir, "daily"))
	if entries := must(os.ReadDir(filepath.Join(s.dataDir, "snapshots"))); len(entries) != 8 || len(names) != 8 {
		t.Errorf("there is %v", entries)
	}
	for _, name := range names {
		if contentOf(t, snapshotIn(s.dataDir, name)) != want {
			t.Errorf("%s is not whole", name)
		}
	}
}

// A Snapshot gets its time only when its turn has come. With the time from before it had to wait for
// another one, that one would seem to be from the future and be removed first.
func TestTimeOfSnapshotIsFromItsTurn(t *testing.T) {
	var isTurn bool // at the last look at the clock
	var dir string
	clock := func() time.Time {
		f, err := os.Open(filepath.Join(dir, "snapshots"))
		if errors.Is(err, os.ErrNotExist) {
			isTurn = false
			return time.Now()
		}
		if err != nil {
			t.Error(err)
			return time.Now()
		}
		defer f.Close() // this unlocks it too
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil && !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Error(err)
		}
		isTurn = err != nil
		return time.Now()
	}
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.Now = clock })
	dir = s.dataDir

	s.TakeDailySnapshot()
	if got := snapshotsOf(t, dir, "daily"); len(got) != 1 || !isTurn {
		t.Errorf("daily: there is %v, time from its turn: %v", got, isTurn)
	}
	isTurn = false
	st := must(store.Open(t.Context(), dir, slog.New(slog.DiscardHandler)))
	defer st.Close()
	if _, err := st.TakeSnapshot(t.Context(), store.OnDemand, clock); err != nil || !isTurn {
		t.Errorf("on demand: %v, time from its turn: %v", err, isTurn)
	}
}

func TestListOfSnapshots(t *testing.T) {
	dir := t.TempDir()
	if said := mustRun(t, dir, "restore"); !strings.Contains(said, "no Snapshots") {
		t.Errorf("without any: %s", said)
	}
	if entries := must(os.ReadDir(dir)); len(entries) != 0 {
		t.Errorf("the list has created %v", entries)
	}
	expectFailure(t, dir, "there is no database", "snapshot")
	expectFailure(t, dir, "there is no database", "clean-content", "--delete")

	s := startServiceIn(t, dir, "", 0)
	names := []string{takeOne(t, dir), takeOne(t, dir), takeOne(t, dir)}
	damageSnapshot(t, dir, names[1], "PRAGMA user_version = 99")
	if err := os.WriteFile(snapshotIn(dir, names[2]), []byte("nonsense"), 0o600); err != nil {
		t.Fatal(err)
	}
	leaveScratch(t, dir)
	foreign := []string{"on-demand-20261227-120000.db.bak", "on-demand-20261327-120000.db", "notes.txt", "my.db"}
	for _, name := range foreign {
		if err := os.WriteFile(snapshotIn(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	said := mustRun(t, dir, "restore") // next to the server
	lines := strings.Split(strings.TrimSpace(said), "\n")
	if len(lines) != 4 || !strings.Contains(lines[1], names[2]) || !strings.Contains(lines[1], "damaged") ||
		!strings.Contains(lines[2], names[1]) || !strings.Contains(lines[2], "newer") || !strings.HasPrefix(lines[3], names[0]) {
		t.Errorf("the list is\n%s", said)
	}
	takeOne(t, dir)
	expectNoScratch(t, dir)
	for _, name := range foreign {
		if _, err := os.Stat(snapshotIn(dir, name)); err != nil {
			t.Error(err)
		}
	}
	s.Stop()
	for _, name := range slices.Concat(foreign, []string{"", ".", "..", "../dfs.db", "../snapshots/" + names[0], snapshotIn(dir, names[0]), names[0] + "/", strings.TrimSuffix(names[0], ".db")}) {
		expectFailure(t, dir, "there is no Snapshot named", "restore", name)
	}
}

// scratchFiles are all that a crash can leave while a Snapshot is being taken.
var scratchFiles = []string{"dfs.db.scratch", "dfs.db.scratch-journal", "snapshots/.snapshot-new.tmp", "snapshots/.snapshot-new.tmp-journal"}

func leaveScratch(t *testing.T, dataDir string) {
	t.Helper()
	for _, name := range scratchFiles {
		if err := os.WriteFile(filepath.Join(dataDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func expectNoScratch(t *testing.T, dataDir string) {
	t.Helper()
	for _, name := range scratchFiles {
		if _, err := os.Stat(filepath.Join(dataDir, name)); err == nil {
			t.Errorf("%s is still there", name)
		}
	}
}

func damageSnapshot(t *testing.T, dataDir, name, statement string) {
	t.Helper()
	db := must(sql.Open("sqlite", snapshotIn(dataDir, name)))
	defer db.Close()
	must(db.Exec(statement))
}

// everything returns what is in the data directory, apart from the files for locks.
func everything(t *testing.T, dataDir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dataDir, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Type().IsRegular() && !strings.HasSuffix(path, ".lock") {
			files[must(filepath.Rel(dataDir, path))] = string(must(os.ReadFile(path)))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func expectUnchanged(t *testing.T, dataDir string, before map[string]string) {
	t.Helper()
	after := everything(t, dataDir)
	for name, content := range before {
		if now, exists := after[name]; !exists || now != content {
			t.Errorf("%s has changed, or is gone: %v", name, !exists)
		}
	}
	for name := range after {
		if _, existed := before[name]; !existed {
			t.Errorf("%s is new", name)
		}
	}
}

func TestDamagedSnapshotIsNotRestored(t *testing.T) {
	dir := t.TempDir()
	s := startServiceIn(t, dir, "", 0)
	d := signedInDevice(t, s.URL)
	for i := range 30 {
		d.upload(fmt.Sprint(i), "x")
	}
	s.Stop()
	whole := takeOne(t, dir)
	content := must(os.ReadFile(snapshotIn(dir, whole)))
	overwritten := bytes.Clone(content)
	copy(overwritten[len(content)-4096:], bytes.Repeat([]byte{0xa5}, 4096))
	for name, c := range map[string]struct {
		content []byte
		why     string
	}{
		"empty":       {nil, "damaged"},
		"no database": {bytes.Repeat([]byte("x"), 8192), "damaged"},
		"half":        {content[:len(content)/4096/2*4096], "damaged"},
		"shortened":   {content[:len(content)-1], "damaged"},
		"overwritten": {overwritten, "damaged"},
		"newer":       {nil, "newer version of DFS"},
	} {
		t.Run(name, func(t *testing.T) {
			victim := takeOne(t, dir)
			if name == "newer" {
				damageSnapshot(t, dir, victim, "PRAGMA user_version = 99")
			} else if err := os.WriteFile(snapshotIn(dir, victim), c.content, 0o600); err != nil {
				t.Fatal(err)
			}
			before := everything(t, dir)
			expectFailure(t, dir, c.why, "restore", victim)
			expectUnchanged(t, dir, before)
		})
	}
}

// killedWithWAL returns a data directory as it is after the server was killed: its last changes
// are only in the WAL.
func killedWithWAL(t *testing.T) (dir string, file uploadState) {
	t.Helper()
	dir = t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	file = d.upload("in the WAL", "content")
	kill()
	if info, err := os.Stat(databaseIn(dir) + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("there is no WAL: %v", err)
	}
	return dir, file
}

// A database that is of no use to this program can be replaced too, and is kept.
func TestRestoreOverDatabaseThatCannotBeUsed(t *testing.T) {
	t.Run("damaged", func(t *testing.T) {
		dir, _ := killedWithWAL(t)
		want := contentOf(t, databaseIn(dir))
		name := takeOne(t, dir)
		for i := range 2 {
			damaged := bytes.Repeat([]byte(fmt.Sprint("nonsense", i)), 1000)
			if err := errors.Join(os.WriteFile(databaseIn(dir), damaged, 0o644), os.WriteFile(databaseIn(dir)+"-wal", []byte("its WAL"), 0o644)); err != nil {
				t.Fatal(err)
			}
			expectFailure(t, dir, "dfs restore", "reset-password", adminName)
			said := mustRun(t, dir, "restore", name)
			aside := regexp.MustCompile(`dfs\.db\.damaged-[0-9-]+`).FindString(said)
			if aside == "" {
				t.Fatalf("the restore says: %s", said)
			}
			if !bytes.Equal(must(os.ReadFile(filepath.Join(dir, aside))), damaged) || string(must(os.ReadFile(filepath.Join(dir, aside+"-wal")))) != "its WAL" {
				t.Error("the damaged database was not kept")
			}
			if mode := must(os.Stat(filepath.Join(dir, aside))).Mode().Perm(); mode != 0o600 {
				t.Errorf("its mode is %v", mode)
			}
			if got := contentOf(t, databaseIn(dir)); got != want {
				t.Errorf("there is\n%s\nwant\n%s", got, want)
			}
		}
	})
	t.Run("newer", func(t *testing.T) { // going back after an upgrade, with the old image
		dir, _ := killedWithWAL(t)
		name := takeOne(t, dir)
		want := contentOf(t, snapshotIn(dir, name))
		damageIn(t, dir, "CREATE TABLE from_the_future (id INTEGER)")
		damageIn(t, dir, "PRAGMA user_version = 99")
		newer := contentOf(t, databaseIn(dir))
		mustRun(t, dir, "restore", name)
		if got := contentOf(t, databaseIn(dir)); got != want {
			t.Errorf("there is\n%s\nwant\n%s", got, want)
		}
		aside := snapshotsOf(t, dir, "before-restore")
		if len(aside) != 1 || contentOf(t, snapshotIn(dir, aside[0])) != newer {
			t.Errorf("the newer one was not kept: %v", aside)
		}
		expectFailure(t, dir, "newer version", "restore", aside[0])
		startProcess(t, dir)
	})
	t.Run("none", func(t *testing.T) { // a new machine
		old, _ := killedWithWAL(t)
		name := takeOne(t, old)
		dir := t.TempDir()
		if err := errors.Join(os.CopyFS(filepath.Join(dir, "snapshots"), os.DirFS(filepath.Join(old, "snapshots"))),
			os.CopyFS(filepath.Join(dir, "content"), os.DirFS(filepath.Join(old, "content")))); err != nil {
			t.Fatal(err)
		}
		mustRun(t, dir, "restore", name)
		if aside := snapshotsOf(t, dir, "before-restore"); len(aside) != 0 {
			t.Errorf("put aside: %v", aside)
		}
		base, _ := startProcess(t, dir)
		if files := signedInDevice(t, base).files().Files; len(files) != 1 || files[0].ContentMissing {
			t.Errorf("the Files are %+v", files)
		}
	})
}

// These are all states in which a restore can be interrupted.
func TestInterruptedRestore(t *testing.T) {
	dir, _ := killedWithWAL(t)
	oldFiles := everything(t, dir) // before anything else opens it
	probe := t.TempDir()
	if err := os.CopyFS(probe, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	old := contentOf(t, databaseIn(probe))
	other := t.TempDir()
	if _, stderr, err := command(other, adminPassword, "create-admin", "other"); err != nil {
		t.Fatal(stderr)
	}
	name := takeOne(t, other)
	snapshot := string(must(os.ReadFile(snapshotIn(other, name))))
	restored := contentOf(t, snapshotIn(other, name))

	const wal, shm, journal = "dfs.db-wal", "dfs.db-shm", "dfs.db-journal"
	for state, c := range map[string]struct {
		change func(files map[string]string)
		want   string
	}{
		"half of the copy":      {func(f map[string]string) { f["dfs.db.new"] = snapshot[:5000] }, old},
		"the whole copy":        {func(f map[string]string) { f["dfs.db.new"] = snapshot }, old},
		"the time is written":   {func(f map[string]string) { f["dfs.db.new"], f["restored-at"] = snapshot, "2026-12-27T12:00:00Z\n" }, old},
		"decided":               {func(f map[string]string) { f["dfs.db.restore"] = snapshot }, restored},
		"decided, with journal": {func(f map[string]string) { f["dfs.db.restore"], f[journal] = snapshot, "x" }, restored},
		"WAL removed":           {func(f map[string]string) { f["dfs.db.restore"] = snapshot; delete(f, wal) }, restored},
		"WAL and index removed": {func(f map[string]string) { f["dfs.db.restore"] = snapshot; delete(f, wal); delete(f, shm) }, restored},
		"decided, no old one": {func(f map[string]string) {
			f["dfs.db.restore"] = snapshot
			delete(f, "dfs.db")
			delete(f, wal)
			delete(f, shm)
		}, restored},
		"done, before the end":   {func(f map[string]string) { f["dfs.db"] = snapshot; delete(f, wal); delete(f, shm) }, restored},
		"nothing has begun, yet": {func(f map[string]string) {}, old},
	} {
		// Whoever comes next finishes it: a server, a command, or another restore.
		for _, next := range []string{"server", "command", "restore"} {
			t.Run(state+", then "+next, func(t *testing.T) {
				t.Parallel()
				files := map[string]string{}
				for name, content := range oldFiles {
					files[name] = content
				}
				c.change(files)
				files["snapshots/"+name] = snapshot
				dir := t.TempDir()
				for name, content := range files {
					path := filepath.Join(dir, name)
					if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(content), 0o600)); err != nil {
						t.Fatal(err)
					}
				}
				want := c.want
				switch next {
				case "server":
					_, stop := startServer(t, dir)
					stop()
				case "command":
					expectFailure(t, dir, "no User", "reset-password", "nobody")
				case "restore":
					mustRun(t, dir, "restore", name)
					aside := snapshotsOf(t, dir, "before-restore")
					if len(aside) != 1 || contentOf(t, snapshotIn(dir, aside[0])) != want {
						t.Errorf("put aside: %v", aside)
					}
					want = restored
				}
				if got := contentOf(t, databaseIn(dir)); got != want {
					t.Errorf("there is\n%s\nwant\n%s", got, want)
				}
				expectIntact(t, dir)
				if _, err := os.Stat(filepath.Join(dir, "dfs.db.restore")); err == nil {
					t.Error("the restore has not been finished")
				}
				if _, err := os.Stat(filepath.Join(dir, "dfs.db.new")); err == nil && next != "command" {
					t.Error("the copy is still there")
				}
			})
		}
	}
}

// The process is killed at random moments, half of the times about when it decides. When exactly
// depends on the machine, so this looks for one database or the other, whichever it is.
// TestInterruptedRestore has all the states between.
func TestKilledRestore(t *testing.T) {
	t.Parallel()
	dir, file := killedWithWAL(t)
	name := takeOne(t, dir)
	restored := contentOf(t, databaseIn(dir))
	isCopied := func() bool {
		_, err := os.Stat(databaseIn(dir) + ".new")
		return err == nil
	}
	var duration time.Duration // from the copy to the end, if nobody kills it
	for i := range 13 {
		// Every time, something only in the WAL, as after a killed server.
		base, kill := startProcess(t, dir)
		signedInDevice(t, base).upload(fmt.Sprint("later ", rand.Int()), "later")
		old := contentOf(t, databaseIn(dir))
		kill()
		os.Remove(databaseIn(dir) + ".new") // from the last time; it would look like the copy of this one
		_, wait, killRestore := startCommand(t, dir, "restore", name)
		var hasEnded atomic.Bool
		go func() {
			wait()
			hasEnded.Store(true)
		}()
		for !isCopied() && !hasEnded.Load() {
			time.Sleep(100 * time.Microsecond)
		}
		begin := time.Now()
		switch {
		case i == 0:
			wait()
			duration = time.Since(begin)
		case i%2 == 0:
			time.Sleep(rand.N(duration))
		default:
			for isCopied() && !hasEnded.Load() {
				time.Sleep(100 * time.Microsecond)
			}
			time.Sleep(rand.N(5 * time.Millisecond))
		}
		killRestore()
		output, err := wait()
		if err != nil && err.Error() != "signal: killed" {
			t.Errorf("the restore: %v, %s", err, output)
		}
		expectFailure(t, dir, "no User", "reset-password", "nobody")
		switch contentOf(t, databaseIn(dir)) {
		case old, restored:
		default:
			t.Fatal("there is neither the old database nor the Snapshot")
		}
		expectIntact(t, dir)
	}

	mustRun(t, dir, "restore", name)
	base, _ := startProcess(t, dir)
	signedInDevice(t, base).expectContent(file, "content")
	if n := len(snapshotsOf(t, dir, "before-restore")); n > 7 {
		t.Errorf("%d were put aside", n)
	}
}

// Another command can have the database open for long, because it waits for a password.
func TestRestoreRefusesWhileCommandRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	name := takeOne(t, dir)
	stdin, wait, _ := startCommand(t, dir, "reset-password", adminName)
	waitFor(t, "the command to open the database", func() bool {
		f := must(os.OpenFile(filepath.Join(dir, "database.lock"), os.O_RDWR, 0))
		defer f.Close()
		return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil
	})
	expectFailure(t, dir, "another command is using the database", "restore", name)
	// It does not keep a server from starting.
	_, stop := startServer(t, dir)
	stop()
	io.WriteString(stdin, "another long password\n")
	if output, err := wait(); err != nil {
		t.Errorf("reset-password: %v, %s", err, output)
	}
	mustRun(t, dir, "restore", name)
}

// The oldest Snapshot from before a restore can be restored, although it is pushed out then.
func TestRestoreKeepsSeven(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	name := takeOne(t, dir)
	for range 9 {
		mustRun(t, dir, "restore", name)
	}
	aside := snapshotsOf(t, dir, "before-restore")
	if len(aside) != 7 {
		t.Fatalf("put aside: %v", aside)
	}
	mustRun(t, dir, "restore", aside[0])
	if got := snapshotsOf(t, dir, "before-restore"); len(got) != 7 || slices.Contains(got, aside[0]) {
		t.Errorf("put aside: %v, and before that %v", got, aside)
	}
}

// After a restore, nothing is removed by itself for 24 hours, and all times say so.
func TestNothingIsRemovedAfterRestore(t *testing.T) {
	const ttl = 48 * time.Hour
	dir := t.TempDir()
	start := func(ahead time.Duration) (*service, *device) {
		s := startServiceIn(t, dir, "", 0, func(c *server.Config) { c.ExpiredFileTTL = ttl })
		s.wait(ahead)
		return s, signedInDevice(t, s.URL)
	}
	s, d := start(0)
	expired, late := d.upload("expired", "x"), d.upload("expires late", "x")
	for _, state := range []uploadState{expired, late} {
		expectPage(t, newDevice(t, s.URL).get(path(t, state.File.DirectLink)), http.StatusOK, "x")
	}
	d.setLimits(expired.File.ID, "never", "1")
	half, discarded := d.startHalf(dir, "half"), d.startHalf(dir, "discarded")
	owned := d.upload("deleted by its Owner", "x")
	d.setLimits(owned.File.ID, "never", "")
	name := takeOne(t, dir)
	s.Stop()
	// All of that was long ago when it is restored.
	db := must(sql.Open("sqlite", snapshotIn(dir, name)))
	for _, statement := range []string{"UPDATE files SET expired_at = expired_at - 1000000, last_download_at = last_download_at - 1000000",
		"UPDATE uploads SET last_chunk_at = last_chunk_at - 1000000"} {
		must(db.Exec(statement))
	}
	db.Close()
	earliest := time.Now().Add(24 * time.Hour).Truncate(time.Second)
	mustRun(t, dir, "restore", name)
	latest := time.Now().Add(24*time.Hour + time.Second) // it is written in whole seconds, and never too early

	expectTime := func(what, got string) {
		t.Helper()
		if at, err := time.Parse(time.RFC3339, got); err != nil || at.Before(earliest) || at.After(latest) {
			t.Errorf("%s: removed at %s, want between %v and %v", what, got, earliest, latest)
		}
	}
	s, d = start(0)
	for _, ahead := range []time.Duration{0, 23*time.Hour + 50*time.Minute} { // also after a restart
		s.Stop()
		s, d = start(ahead)
		s.RemoveExpiredFiles()
		s.RemoveAbandonedUploads()
		for _, f := range d.files().Files {
			if f.ID == expired.File.ID {
				expectTime("the File", f.RemoveAt)
			}
		}
		expectTime("the File itself", d.managedFile(expired.File.ID).RemoveAt)
		expectTime("the Upload", d.askUpload(half).RemoveAt)
		for _, u := range d.uploads() {
			expectTime(u.Name, u.RemoveAt)
		}
		if n := len(d.uploads()); n != 2 {
			t.Errorf("there are %d Uploads", n)
		}
		d.expectContent(expired, "x")
	}
	// What somebody wants to be gone is gone.
	if state := d.discard(discarded); !state.Discarded || s.onDisk(discarded) {
		t.Errorf("the discarded Upload: %+v", state)
	}
	expectDone(t, d.deleteFile(owned.File.ID))
	if s.onDisk(owned.ID) {
		t.Error("the content of the deleted File is still there")
	}
	s.wait(11 * time.Minute)
	s.RemoveExpiredFiles()
	s.RemoveAbandonedUploads()
	if list := d.unfinished(); list != "" || s.onDisk(half) || s.onDisk(expired.ID) {
		t.Errorf("after 24 hours there still is something: %s", list)
	}
	d.expectContent(late, "x")
	// Now the usual times apply again.
	id := d.startUpload("new", 10).ID
	if at := must(time.Parse(time.RFC3339, d.askUpload(id).RemoveAt)); at.Before(s.now().Add(24*time.Hour-time.Minute)) || at.After(s.now().Add(24*time.Hour+time.Minute)) {
		t.Errorf("a new Upload is removed at %v", at)
	}
}

// An Upload in a Snapshot does not know what has arrived since, or that it is gone.
func TestContinueUploadAfterRestore(t *testing.T) {
	content := testContent(3 * chunkSize)
	for name, c := range map[string]struct {
		meanwhile func(d *device, dir, id string)
		isGone    bool
	}{
		"nothing": {func(*device, string, string) {}, false},
		"more has arrived": {func(d *device, _, id string) {
			d.putChunk(id, chunkSize, content[chunkSize:2*chunkSize])
		}, false},
		"it has become a File": {func(d *device, _, id string) {
			d.continueUpload(id, chunkSize, content)
		}, false},
		"it was discarded": {func(d *device, _, id string) { d.discard(id) }, true},
		"half is gone": {func(_ *device, dir, id string) {
			if err := os.Truncate(filepath.Join(dir, "content", id), chunkSize/2); err != nil {
				panic(err)
			}
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := startServiceIn(t, dir, "", 0)
			d := signedInDevice(t, s.URL)
			id := d.startUpload("x", int64(len(content))).ID
			d.putChunk(id, 0, content[:chunkSize])
			snapshot := takeOne(t, dir)
			c.meanwhile(d, dir, id)
			s.Stop()
			mustRun(t, dir, "restore", snapshot)

			s = startServiceIn(t, dir, "", 0)
			d = signedInDevice(t, s.URL)
			state := d.startUpload("x", int64(len(content))) // the same file is chosen again
			if state.ID != id || state.Received != chunkSize {
				t.Fatalf("it goes on with %+v", state)
			}
			if c.isGone {
				if state := d.putChunk(id, chunkSize, content[chunkSize:2*chunkSize]); state.status != http.StatusGone {
					t.Fatalf("got %+v", state)
				}
				state = d.startUpload("x", int64(len(content)))
				if state.ID == id || state.Received != 0 {
					t.Fatalf("it does not start again: %+v", state)
				}
			}
			state = d.continueUpload(state.ID, state.Received, content)
			d.expectContent(state, content)
			expectHash(t, dir, state, content)
		})
	}
}

// oldDatabase creates a database as an older version has left it, with an Admin and a File.
func oldDatabase(t *testing.T, version int) (dir string) {
	t.Helper()
	dir = t.TempDir()
	scripts := must(filepath.Glob("../../internal/store/migrations/*.sql"))
	if version >= len(scripts) {
		t.Fatalf("version %d is not old", version)
	}
	damageIn(t, dir, "PRAGMA journal_mode = WAL")
	for _, script := range scripts[:version] {
		damageIn(t, dir, string(must(os.ReadFile(script))))
	}
	damageIn(t, dir, fmt.Sprintf("PRAGMA user_version = %d", version))
	other := t.TempDir()
	if _, stderr, err := command(other, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	var hash string
	db := must(sql.Open("sqlite", databaseIn(other)))
	defer db.Close()
	if err := db.QueryRow("SELECT password_hash FROM users").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	damageIn(t, dir, "INSERT INTO users (id, username, is_admin, password_hash) VALUES (1, ?, 1, ?)", adminName, hash)
	damageIn(t, dir, "INSERT INTO sign_ins VALUES (x'0102', 1, 1)")
	if version >= 2 {
		damageIn(t, dir, "INSERT INTO used_ids VALUES ('oldFile1')")
		damageIn(t, dir, "INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at) VALUES ('oldFile1', 'AAAAAAAAAAAAAAAAAAAAAAAAAA', 1, 'old', 3, 1)")
		if err := errors.Join(os.Mkdir(filepath.Join(dir, "content"), 0o700),
			os.WriteFile(filepath.Join(dir, "content", "AAAAAAAAAAAAAAAAAAAAAAAAAA"), []byte("old"), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestUpgrade(t *testing.T) {
	for _, version := range []int{1, 4, 8} {
		for _, by := range []string{"server", "command"} {
			t.Run(fmt.Sprintf("from %d by %s", version, by), func(t *testing.T) {
				t.Parallel()
				dir := oldDatabase(t, version)
				old := contentOf(t, databaseIn(dir))
				if by == "command" {
					takeOne(t, dir)
				}
				base, kill := startProcess(t, dir)
				d := signedInDevice(t, base)
				if version >= 2 {
					expectPage(t, d.get("/d/oldFile1/old"), http.StatusOK, "old")
				}
				kill()
				names := snapshotsOf(t, dir, "before-migration")
				if len(names) != 1 || contentOf(t, snapshotIn(dir, names[0])) != old {
					t.Fatalf("before the migrations: %v", names)
				}
				// Back to it, which upgrades it once more.
				mustRun(t, dir, "restore", names[0])
				if got := contentOf(t, databaseIn(dir)); got != old {
					t.Errorf("after going back, there is\n%s\nwant\n%s", got, old)
				}
				_, stop := startServer(t, dir)
				stop()
				if names := snapshotsOf(t, dir, "before-migration"); len(names) != 2 {
					t.Errorf("before the second upgrade: %v", names)
				}
			})
		}
	}
	t.Run("a new database", func(t *testing.T) {
		dir := t.TempDir()
		startProcess(t, dir)
		if names := snapshotsOf(t, dir, "before-migration"); len(names) != 0 {
			t.Errorf("before the migrations: %v", names)
		}
	})
}

// tryServer runs the server, which must fail, and returns its log.
func tryServer(t *testing.T, dataDir string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	var log strings.Builder
	env := map[string]string{"DFS_BASE_URL": "http://localhost", "DFS_DATA_DIR": dataDir, "DFS_LISTEN": "127.0.0.1:0"}
	if err := run(ctx, nil, func(name string) string { return env[name] }, nil, &log, io.Discard); err == nil {
		t.Fatalf("the server has started:\n%s", &log)
	}
	return log.String()
}

func TestFailedUpgrade(t *testing.T) {
	earlier := "before-migration-20260101-120000.db"
	prepare := func(t *testing.T) (dir string) {
		dir = oldDatabase(t, 8)
		if err := errors.Join(os.Mkdir(filepath.Join(dir, "snapshots"), 0o700), os.WriteFile(snapshotIn(dir, earlier), []byte("earlier"), 0o600)); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Run("the migration fails", func(t *testing.T) {
		dir := prepare(t)
		damageIn(t, dir, "CREATE TABLE new_uploads (in_the_way INTEGER)")
		old := contentOf(t, databaseIn(dir))
		for range 9 { // like a container that starts again and again
			if log := tryServer(t, dir); !strings.Contains(log, "0009_api_keys.sql") || !strings.Contains(log, "has not been changed") {
				t.Errorf("the log is\n%s", log)
			}
		}
		expectFailure(t, dir, "0009_api_keys.sql", "snapshot")
		if got := contentOf(t, databaseIn(dir)); got != old {
			t.Errorf("there is\n%s\nwant\n%s", got, old)
		}
		if entries := must(os.ReadDir(filepath.Join(dir, "snapshots"))); len(entries) != 1 || entries[0].Name() != earlier {
			t.Errorf("the Snapshots are %v", entries)
		}
	})
	t.Run("the Snapshot fails", func(t *testing.T) {
		dir := prepare(t)
		damageIn(t, dir, "UPDATE files SET owner_id = 99")
		old := contentOf(t, databaseIn(dir))
		if log := tryServer(t, dir); !strings.Contains(log, "the Snapshot before that has failed") {
			t.Errorf("the log is\n%s", log)
		}
		if got := contentOf(t, databaseIn(dir)); got != old {
			t.Errorf("there is\n%s\nwant\n%s", got, old)
		}
		if entries := must(os.ReadDir(filepath.Join(dir, "snapshots"))); len(entries) != 1 || entries[0].Name() != earlier {
			t.Errorf("the Snapshots are %v", entries)
		}
	})
	// The server was killed right before or after the end of the migrations.
	t.Run("killed", func(t *testing.T) {
		for name, isDone := range map[string]bool{"before": false, "after": true} {
			dir := oldDatabase(t, 8)
			old := contentOf(t, databaseIn(dir))
			copied := string(must(os.ReadFile(databaseIn(dir)))) // no other connection is open, so it is whole
			if isDone {
				takeOne(t, dir)
				if err := os.RemoveAll(filepath.Join(dir, "snapshots")); err != nil {
					t.Fatal(err)
				}
			}
			const pending = "before-migration-20260101-120000.db.pending"
			if err := errors.Join(os.Mkdir(filepath.Join(dir, "snapshots"), 0o700), os.WriteFile(snapshotIn(dir, pending), []byte(copied), 0o600)); err != nil {
				t.Fatal(err)
			}
			if said := mustRun(t, dir, "restore"); !strings.Contains(said, "no Snapshots") {
				t.Errorf("%s: it is in the list: %s", name, said)
			}
			_, stop := startServer(t, dir)
			stop()
			names := snapshotsOf(t, dir, "before-migration")
			if len(names) != 1 || contentOf(t, snapshotIn(dir, names[0])) != old || (names[0] == strings.TrimSuffix(pending, ".pending")) != isDone {
				t.Errorf("%s: there is %v", name, names)
			}
		}
	})
}

// Not one byte changes, neither in the database nor in its WAL.
func TestNewerDatabaseIsRefused(t *testing.T) {
	for _, isInWAL := range []bool{false, true} {
		t.Run(fmt.Sprintf("in the WAL: %v", isInWAL), func(t *testing.T) {
			dir, _ := killedWithWAL(t)
			if err := os.RemoveAll(filepath.Join(dir, "snapshots")); err != nil {
				t.Fatal(err)
			}
			if isInWAL {
				// Copy it while another connection is open, or its end would empty the WAL.
				live := dir
				db := must(sql.Open("sqlite", databaseIn(live)))
				defer db.Close()
				must(db.Exec("PRAGMA user_version = 99"))
				dir = t.TempDir()
				for _, name := range []string{"dfs.db", "dfs.db-wal", "dfs.db-shm"} {
					if err := os.WriteFile(filepath.Join(dir, name), must(os.ReadFile(filepath.Join(live, name))), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				damageIn(t, dir, "PRAGMA user_version = 99")
				if err := os.Chmod(databaseIn(dir), 0o640); err != nil {
					t.Fatal(err)
				}
			}
			before := everything(t, dir)
			delete(before, "dfs.db-shm") // only an index of the WAL that every reader may write
			mode := must(os.Stat(databaseIn(dir))).Mode()
			latest := len(must(filepath.Glob("../../internal/store/migrations/*.sql")))
			want := fmt.Sprintf("it has schema 99, and this version knows only up to %d", latest)
			if log := tryServer(t, dir); !strings.Contains(log, want) || !strings.Contains(log, "dfs restore") {
				t.Errorf("the log is\n%s", log)
			}
			for _, args := range [][]string{{"create-admin", "eve"}, {"reset-password", adminName}, {"snapshot"}, {"clean-content", "--delete"}} {
				expectFailure(t, dir, want, args...)
			}
			after := everything(t, dir)
			for name, content := range before {
				if after[name] != content {
					t.Errorf("%s has changed", name)
				}
			}
			if now := must(os.Stat(databaseIn(dir))).Mode(); now != mode {
				t.Errorf("the mode is %v", now)
			}
		})
	}
}

// Such a server is from another version: one that has upgraded the database itself has none that
// is old.
func TestCommandsDoNotUpgradeWhileServerRuns(t *testing.T) {
	t.Parallel()
	dir := oldDatabase(t, 8)
	old := contentOf(t, databaseIn(dir))
	lock := must(os.OpenFile(filepath.Join(dir, "server.lock"), os.O_CREATE|os.O_RDWR, 0o600))
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	expectFailure(t, dir, "a server is using", "reset-password", adminName)
	const name = "daily-20261227-120000.db"
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "snapshots"), 0o700), os.WriteFile(snapshotIn(dir, name), nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	expectFailure(t, dir, "a server is using", "restore", name)
	if got := contentOf(t, databaseIn(dir)); got != old {
		t.Errorf("there is\n%s\nwant\n%s", got, old)
	}
	lock.Close()
	if _, stderr, err := command(dir, "another long password", "reset-password", adminName); err != nil || !strings.Contains(stderr, "database upgraded") {
		t.Errorf("without a server: %v, %s", err, stderr)
	}
}

// An old database is upgraded only once, whoever comes first, and everybody can go on.
func TestSimultaneousStartWithOldDatabase(t *testing.T) {
	for range 4 {
		dir := oldDatabase(t, 8)
		var waits []func() (string, error)
		for range 3 {
			_, wait, _ := startCommand(t, dir, "clean-content")
			waits = append(waits, wait)
		}
		_, kill := startProcess(t, dir)
		for _, wait := range waits {
			if output, err := wait(); err != nil {
				t.Errorf("a command: %v, %s", err, output)
			}
		}
		kill()
		if names := snapshotsOf(t, dir, "before-migration"); len(names) != 1 {
			t.Errorf("before the migrations: %v", names)
		}
	}
}
