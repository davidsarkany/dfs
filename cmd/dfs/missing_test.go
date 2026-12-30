package main

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// To everybody, also to its Owner, the links of a Missing File look exactly like those of a File
// that never existed. In the list and the API it is marked, for as long as that is true.
func TestMissingFile(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"gone":        os.Remove,
		"shorter":     func(path string) error { return os.Truncate(path, 3) },
		"longer":      func(path string) error { return os.Truncate(path, 100) },
		"a directory": func(path string) error { return errors.Join(os.Remove(path), os.Mkdir(path, 0o700)) },
	} {
		t.Run(name, func(t *testing.T) {
			log := new(logBuffer)
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(log), func(c *server.Config) { c.LinkMaxMisses = 1000 })
			admin := signedInDevice(t, s.URL)
			eve := s.secondUser(t)
			plain, protected := admin.upload("a name.txt", "content"), admin.uploadWithPassword("protected", filePassword)

			// Before that, one Recipient has a Download Window and has given the password.
			known := newDevice(t, s.URL)
			known.pressButton(plain.File.Link)
			known.enter(protected.File.Link, filePassword)
			for _, state := range []uploadState{plain, protected} {
				content := filepath.Join(s.dataDir, "content", state.ID)
				if err := errors.Join(os.Rename(content, content+"-aside"), os.WriteFile(content, must(os.ReadFile(content+"-aside")), 0o600), damage(content)); err != nil {
					t.Fatal(err)
				}
			}
			downloads := func() (all []int64) {
				for _, f := range admin.files().Files {
					all = append(all, f.Downloads)
				}
				return all
			}
			before := fmt.Sprint(downloads())

			for who, d := range map[string]*device{"Recipient": newDevice(t, s.URL), "with a window": known, "Owner": admin, "User": eve} {
				for _, state := range []uploadState{plain, protected} {
					for _, link := range []string{state.File.Link, state.File.DirectLink, d.base + "/" + state.File.ID, d.base + "/d/" + state.File.ID + "/wrong"} {
						link = path(t, link)
						never := strings.Replace(link, state.File.ID, "neverWas", 1)
						for _, headers := range [][]string{nil, basic(filePassword), basic(wrongPassword), {"Range", "bytes=0-1"}} {
							expectSameAnswer(t, who, d.get(link, headers...), d.get(never, headers...))
						}
						expectSameAnswer(t, who, d.send(http.MethodHead, link, nil), d.send(http.MethodHead, never, nil))
						if !strings.HasPrefix(link, "/d/") {
							form := url.Values{"password": {filePassword}}
							expectSameAnswer(t, who, d.send(http.MethodPost, link, form), d.send(http.MethodPost, never, form))
						}
					}
				}
			}
			if after := fmt.Sprint(downloads()); after != before {
				t.Errorf("the Downloads were %s and are %s", before, after)
			}
			if used := admin.allowance().Used; used != 14 {
				t.Errorf("used is %d", used)
			}
			for _, f := range admin.files().Files {
				if !f.ContentMissing || !strings.Contains(admin.ask("files/"+f.ID).body, `"content_missing":true`) {
					t.Errorf("not marked: %+v", f)
				}
			}
			if !strings.Contains(log.String(), "file="+plain.File.ID) || strings.Contains(log.String(), "a name") {
				t.Errorf("the log is\n%s", log)
			}

			for _, state := range []uploadState{plain, protected} {
				content := filepath.Join(s.dataDir, "content", state.ID)
				if err := errors.Join(os.RemoveAll(content), os.Rename(content+"-aside", content)); err != nil {
					t.Fatal(err)
				}
			}
			if p := admin.ask("files"); strings.Contains(p.body, "content_missing") {
				t.Errorf("still marked: %s", p.body)
			}
			admin.expectContent(plain, "content")
			expectAsked(t, newDevice(t, s.URL).get(path(t, protected.File.DirectLink)), "Please enter")

			if err := os.Remove(filepath.Join(s.dataDir, "content", plain.ID)); err != nil {
				t.Fatal(err)
			}
			expectDone(t, admin.deleteFile(plain.File.ID))
			if files := admin.files().Files; len(files) != 1 {
				t.Errorf("the Files are %+v", files)
			}
		})
	}
}

// Its links count for the wait like all that lead to nothing, also with the right password.
func TestMissingFileCountsAsMissingLink(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(c *server.Config) { c.LinkMaxMisses = 3 })
	admin := signedInDevice(t, s.URL)
	state := admin.uploadWithPassword("x", filePassword)
	if err := os.Remove(filepath.Join(s.dataDir, "content", state.ID)); err != nil {
		t.Fatal(err)
	}
	d := newDevice(t, s.URL)
	link, direct := path(t, state.File.Link), path(t, state.File.DirectLink)
	for _, p := range []page{d.get(link), d.get(direct), d.get(direct, basic(filePassword)...)} {
		expectPage(t, p, http.StatusNotFound, "Not available")
	}
	expectPage(t, d.get(link), http.StatusTooManyRequests, "")
	expectPage(t, d.get("/neverWas"), http.StatusTooManyRequests, "")
	expectPage(t, admin.get(link), http.StatusNotFound, "Not available")
}

// If a File is deleted while a request for it is on its way, its content is gone too, but nothing
// is wrong.
func TestDeletedFileIsNotMissing(t *testing.T) {
	for name, c := range map[string]struct {
		table  string // the request is held while it reads this one
		isList bool
		prefix string // of the link
		isCut  bool   // like every running Download of a File that is deleted
	}{
		// The content was there when the server looked, but not any more when it opens it.
		"Direct Link, before it opens the content": {table: "download_windows", prefix: "/d/", isCut: true},
		// The record was there, but the content not any more.
		"Direct Link, before it looks for the content":   {table: "files", prefix: "/d/", isCut: true},
		"Download Page, before it looks for the content": {table: "files", prefix: "/"},
		"list": {table: "files", isList: true},
	} {
		t.Run(name, func(t *testing.T) {
			log := new(logBuffer)
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(log))
			admin := signedInDevice(t, s.URL)
			kept, deleted := admin.upload("kept", "content"), admin.uploadWithPassword("deleted", filePassword)
			// This Recipient has given the password so long ago that the server has to look
			// whether they can still continue their Download.
			d := newDevice(t, s.URL)
			d.enter(deleted.File.Link, filePassword)
			s.wait(2 * time.Hour)
			expectPage(t, d.get(path(t, deleted.File.DirectLink)), http.StatusOK, "content")
			s.wait(23 * time.Hour)

			var request *http.Request
			if c.isList {
				d = admin.anotherWindow()
				request = d.request(http.MethodGet, "/api/v1/files?user="+d.userID(), nil)
			} else {
				request = d.request(http.MethodGet, c.prefix+deleted.File.ID+"/deleted", nil)
			}
			d.http.CloseIdleConnections() // on a new connection, Go does not repeat a request that was cut
			h := newHold(t, "request")
			s.damage(t, "ALTER TABLE "+c.table+" RENAME TO all_"+c.table)
			columns := "*"
			if c.table == "files" {
				columns = "*, rowid AS rowid" // the list is sorted by it
			}
			s.damage(t, "CREATE VIEW "+c.table+" AS SELECT "+columns+" FROM all_"+c.table+" WHERE test_hold('request')")
			type answer struct {
				status int
				body   string
				err    error
			}
			answers := make(chan answer, 1)
			go func() {
				resp, err := d.http.Do(request)
				if err != nil {
					answers <- answer{err: err}
					return
				}
				defer resp.Body.Close()
				body, err := io.ReadAll(resp.Body)
				answers <- answer{resp.StatusCode, string(body), err}
			}()
			h.waitUntilReached(t)
			s.damage(t, "DROP VIEW "+c.table)
			s.damage(t, "ALTER TABLE all_"+c.table+" RENAME TO "+c.table)
			expectDone(t, admin.deleteFile(deleted.File.ID))
			if s.onDisk(deleted.ID) {
				t.Fatal("the content is still there")
			}
			h.release()

			switch got := <-answers; {
			case c.isCut:
				if got.err == nil {
					t.Errorf("it was not cut: %+v", got)
				}
			case c.isList:
				if got.err != nil || got.status != http.StatusOK || strings.Contains(got.body, deleted.File.ID) || !strings.Contains(got.body, kept.File.ID) || strings.Contains(got.body, "content_missing") {
					t.Errorf("the list: %+v", got)
				}
			default:
				if got.err != nil || got.status != http.StatusNotFound || !strings.Contains(got.body, "Not available") {
					t.Errorf("the page: %+v", got)
				}
			}
			if got := log.String(); strings.Contains(got, "content is missing") || strings.Contains(got, "level=ERROR") {
				t.Errorf("the log is\n%s", got)
			}
		})
	}
}

func TestCheckAtStart(t *testing.T) {
	log := new(logBuffer)
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(log))
	d := signedInDevice(t, s.URL)
	check := func() string {
		t.Helper()
		before := len(log.String())
		s.CheckContent()
		return log.String()[before:]
	}
	d.upload("intact", "x")
	var states []uploadState
	for i := range 25 {
		states = append(states, d.upload(fmt.Sprintf("private name %d", i), "content"))
	}
	half := d.startHalf(s.dataDir, "private half")
	d.startUpload("private, not begun", 10)
	if got := check(); got != "" {
		t.Errorf("there is no difference, but the log is\n%s", got)
	}

	content := func(name string) string { return filepath.Join(s.dataDir, "content", name) }
	const orphan = "ZZZZZZZZZZZZZZZZZZZZZZZZZZ"
	if err := errors.Join(os.Remove(content(states[3].ID)), os.Truncate(content(states[4].ID), 1), os.Truncate(content(half), 1),
		os.WriteFile(content(orphan), []byte("12345"), 0o600)); err != nil {
		t.Fatal(err)
	}
	got := check()
	for _, want := range []string{"file=" + states[3].File.ID, "file=" + states[4].File.ID, "number=2 size=14\n",
		`cannot go on, because content is missing" number=1`, "content without a record, see `dfs clean-content`\" number=1 size=5"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not in the log:\n%s", want, got)
		}
	}
	if strings.Contains(got, "private") || strings.Count(got, "\n") != 5 {
		t.Errorf("the log is\n%s", got)
	}

	// The disk with the content is not there.
	if err := os.Rename(content(""), content("")+"-gone"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(content(""), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := check(); strings.Count(got, "file=") != 20 || !strings.Contains(got, "number=26 size=176") || strings.Count(got, "\n") != 22 {
		t.Errorf("the log is\n%s", got)
	}
	if list := d.files().Files; len(list) != 26 {
		t.Errorf("something has been deleted: %+v", list)
	}
	if err := errors.Join(os.Remove(content("")), os.Rename(content("")+"-gone", content(""))); err != nil {
		t.Fatal(err)
	}

	// The real server does this when it starts, and nothing is deleted.
	s.Stop()
	before := everything(t, s.dataDir)
	_, stop := startServer(t, s.dataDir)
	stop()
	for name, want := range before {
		if strings.HasPrefix(name, "content/") {
			if now, err := os.ReadFile(filepath.Join(s.dataDir, name)); err != nil || string(now) != want {
				t.Errorf("%s has changed: %v", name, err)
			}
		}
	}
}

func TestCleanContent(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	kept := d.upload("x", "content")
	half := d.startHalf(s.dataDir, "half")
	content := filepath.Join(s.dataDir, "content")
	if said := mustRun(t, s.dataDir, "clean-content", "--delete"); said != "Content without a record: 0 (0 B)\n" {
		t.Errorf("without any: %s", said)
	}
	for name, size := range map[string]int{"ZZZZZZZZZZZZZZZZZZZZZZZZZZ": 1024, "22222222222222222222222222": 512,
		"zzzzzzzzzzzzzzzzzzzzzzzzzz": 1, "ZZZZZZZZZZZZZZZZZZZZZZZZZZ.bak": 1, "notes.txt": 1} {
		if err := os.WriteFile(filepath.Join(content, name), make([]byte, size), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Mkdir(filepath.Join(content, "AAAAAAAAAAAAAAAAAAAAAAAAAA"), 0o700),
		os.Symlink("notes.txt", filepath.Join(content, "BBBBBBBBBBBBBBBBBBBBBBBBBB"))); err != nil {
		t.Fatal(err)
	}
	names := func() (all []string) {
		for _, entry := range must(os.ReadDir(content)) {
			all = append(all, entry.Name())
		}
		return all
	}
	const found = "Content without a record: 2 (1.5 KB)\nNot from DFS, and left alone: 5\n"
	before := fmt.Sprint(names())
	if said := mustRun(t, s.dataDir, "clean-content"); !strings.HasPrefix(said, found) || fmt.Sprint(names()) != before {
		t.Errorf("it says\n%s and there is %v", said, names())
	}
	if said := mustRun(t, s.dataDir, "clean-content", "--delete"); said != found+"Deleted: 2 (1.5 KB)\n" || len(names()) != 7 {
		t.Errorf("it says\n%s and there is %v", said, names())
	}
	d.expectContent(kept, "content")
	d.expectHalf(s.dataDir, half)
	expectFailure(t, s.dataDir, "Usage:", "clean-content", "--force")
}

// Without records, all content would look left over, also with a new database.
func TestDatabaseWithoutRecordsIsRefused(t *testing.T) {
	whole, _ := killedWithWAL(t)
	name := takeOne(t, whole)
	snapshot := string(must(os.ReadFile(snapshotIn(whole, name))))
	for state, change := range map[string]func(files map[string]string){
		"no database":     func(f map[string]string) { delete(f, "dfs.db") },
		"0 bytes":         func(f map[string]string) { f["dfs.db"] = "" },
		"0 bytes and WAL": func(f map[string]string) { f["dfs.db"], f["dfs.db-wal"] = "", strings.Repeat("x", 5000) },
		"only a WAL":      func(f map[string]string) { delete(f, "dfs.db"); f["dfs.db-wal"] = strings.Repeat("x", 5000) },
		"no schema": func(f map[string]string) {
			empty := filepath.Join(t.TempDir(), "dfs.db")
			db := must(sql.Open("sqlite", empty))
			must(db.Exec("PRAGMA user_version = 0; CREATE TABLE x (x); DROP TABLE x"))
			db.Close()
			f["dfs.db"] = string(must(os.ReadFile(empty)))
		},
	} {
		t.Run(state, func(t *testing.T) {
			files := everything(t, whole)
			delete(files, "dfs.db-wal")
			delete(files, "dfs.db-shm")
			// Nobody may tidy up either.
			files["dfs.db.scratch"], files["snapshots/before-migration-20260101-120000.db.pending"] = "x", "x"
			change(files)
			dir := t.TempDir()
			for name, content := range files {
				file := filepath.Join(dir, name)
				if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o700), os.WriteFile(file, []byte(content), 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			afresh := t.TempDir()
			if err := os.CopyFS(afresh, os.DirFS(dir)); err != nil {
				t.Fatal(err)
			}
			before := everything(t, dir)
			for _, args := range [][]string{{"snapshot"}, {"clean-content"}, {"clean-content", "--delete"}} {
				expectFailure(t, dir, "no database with records in "+dir, args...)
			}
			refusals := []string{tryServer(t, dir)}
			for _, args := range [][]string{{"create-admin", "eve"}, {"reset-password", adminName}} {
				_, stderr, err := command(dir, adminPassword, args...)
				if err == nil {
					t.Errorf("%v has worked", args)
				}
				refusals = append(refusals, stderr)
			}
			for _, said := range refusals {
				for _, want := range []string{"no database with records in " + dir, "dfs restore", "move or delete " + filepath.Join(dir, "content")} {
					if !strings.Contains(said, want) {
						t.Errorf("it does not say %q: %s", want, said)
					}
				}
			}
			expectUnchanged(t, dir, before)
			if said := mustRun(t, dir, "restore"); !strings.Contains(said, name) {
				t.Errorf("the list is %s", said)
			}
			said := mustRun(t, dir, "restore", name)
			if wal := before["dfs.db-wal"]; wal != "" { // it is not lost
				aside := regexp.MustCompile(`dfs\.db\.damaged-[0-9]+-[0-9]+(-wal)?`).FindString(said)
				if _, isThere := before["dfs.db"]; isThere == strings.HasSuffix(aside, "-wal") {
					t.Errorf("the restore says %s", said)
				}
				if now := everything(t, dir); now[strings.TrimSuffix(aside, "-wal")+"-wal"] != wal || now[aside] == "" && strings.HasSuffix(aside, "-wal") {
					t.Errorf("the WAL has not been kept as %q", aside)
				}
			}
			base, _ := startProcess(t, dir)
			if list := signedInDevice(t, base).files().Files; len(list) != 1 || list[0].ContentMissing {
				t.Errorf("after the restore, the Files are %+v", list)
			}
			// The other way out.
			if err := os.Rename(filepath.Join(afresh, "content"), filepath.Join(afresh, "old content")); err != nil {
				t.Fatal(err)
			}
			logOfServer(t, afresh)
		})
	}
	// If a restore was interrupted after its decision, there is one.
	t.Run("restore interrupted", func(t *testing.T) {
		dir := t.TempDir()
		if err := errors.Join(os.CopyFS(filepath.Join(dir, "content"), os.DirFS(filepath.Join(whole, "content"))),
			os.WriteFile(databaseIn(dir), nil, 0o600), os.WriteFile(databaseIn(dir)+".restore", []byte(snapshot), 0o600)); err != nil {
			t.Fatal(err)
		}
		if said := mustRun(t, dir, "clean-content", "--delete"); said != "Content without a record: 0 (0 B)\n" {
			t.Errorf("it says %s", said)
		}
	})
}

// What an earlier restore has put aside in the same second is never replaced, also if there is only
// a part of it. The clock can also have been corrected since.
func TestRestoreReplacesNothingPutAside(t *testing.T) {
	whole, _ := killedWithWAL(t)
	name := takeOne(t, whole)
	for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q, fails: %v", suffix, fails), func(t *testing.T) {
				dir := t.TempDir()
				if err := errors.Join(os.CopyFS(filepath.Join(dir, "snapshots"), os.DirFS(filepath.Join(whole, "snapshots"))),
					os.WriteFile(databaseIn(dir)+"-wal", []byte("the new one"), 0o600)); err != nil {
					t.Fatal(err)
				}
				if fails { // after the WAL has been copied
					if err := os.Mkdir(databaseIn(dir)+"-journal", 0o700); err != nil {
						t.Fatal(err)
					}
				}
				now := time.Now()
				for second := range 60 {
					at := now.Add(time.Duration(second) * time.Second).UTC().Format("20060102-150405")
					if err := os.WriteFile(databaseIn(dir)+".damaged-"+at+suffix, []byte("an earlier one"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				before := everything(t, dir)
				if fails {
					expectFailure(t, dir, "cannot be put aside", "restore", name)
					expectUnchanged(t, dir, before)
					return
				}
				said := mustRun(t, dir, "restore", name)
				aside := regexp.MustCompile(`dfs\.db\.damaged-[0-9]+-[0-9]+-2-wal`).FindString(said)
				after := everything(t, dir)
				if aside == "" || after[aside] != "the new one" {
					t.Errorf("the restore says %s", said)
				}
				for name, content := range before {
					if strings.Contains(name, ".damaged-") && after[name] != content {
						t.Errorf("%s has changed", name)
					}
				}
			})
		}
	}
}

// What is not from DFS in content/ does not keep a new installation from starting, whoever is the
// first.
func TestNewInstallation(t *testing.T) {
	const name = "AAAAAAAAAAAAAAAAAAAAAAAAAA" // as DFS gives them
	for state, prepare := range map[string]func(dir, content string) error{
		"nothing":       func(dir, content string) error { return nil },
		"empty content": func(dir, content string) error { return os.Mkdir(content, 0o700) },
		"foreign content": func(dir, content string) error {
			return errors.Join(os.MkdirAll(filepath.Join(content, name), 0o700), os.Mkdir(filepath.Join(content, "lost+found"), 0o700),
				os.WriteFile(filepath.Join(content, ".keep"), nil, 0o600), os.WriteFile(filepath.Join(content, name+".txt"), []byte("x"), 0o600),
				os.WriteFile(filepath.Join(content, strings.ToLower(name)), []byte("x"), 0o600), os.Symlink(".keep", filepath.Join(content, name[1:]+"B")))
		},
		"foreign content, 0 bytes": func(dir, content string) error {
			return errors.Join(os.Mkdir(content, 0o700), os.WriteFile(filepath.Join(content, "x"), nil, 0o600), os.WriteFile(databaseIn(dir), nil, 0o600))
		},
	} {
		for _, first := range []string{"server", "create-admin", "both"} {
			t.Run(state+", "+first, func(t *testing.T) {
				dir := t.TempDir()
				if err := prepare(dir, filepath.Join(dir, "content")); err != nil {
					t.Fatal(err)
				}
				foreign := everything(t, dir)
				delete(foreign, "dfs.db")
				createAdmin := func() {
					if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
						t.Error(stderr)
					}
				}
				var admin sync.WaitGroup
				t.Cleanup(admin.Wait) // also if the server does not start
				switch first {
				case "create-admin":
					createAdmin()
				case "both":
					admin.Go(createAdmin)
				}
				base, _ := startProcess(t, dir)
				if first == "server" {
					createAdmin()
				}
				admin.Wait()
				d := signedInDevice(t, base)
				d.expectContent(d.upload("x", "content"), "content")
				for name, content := range foreign { // only these: the server changes others meanwhile
					if now, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(now) != content {
						t.Errorf("%s has changed: %v", name, err)
					}
				}
			})
		}
	}
}

// While Files come into being in every way, nothing of them may be taken for left over.
func TestCleanContentWhileUploading(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	key := d.createKey("script")
	stop := make(chan struct{})
	var others sync.WaitGroup
	for range 2 {
		others.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, stderr, err := command(s.dataDir, "", "clean-content", "--delete"); err != nil {
					t.Error(stderr)
					return
				}
			}
		})
	}
	var uploads sync.WaitGroup
	for worker := range 4 {
		uploads.Go(func() {
			own := d.anotherWindow()
			for i := range 25 {
				name := fmt.Sprintf("%d-%d", worker, i)
				if worker%2 == 0 {
					if state := own.startUpload(name, 10); state.status == http.StatusOK {
						own.putChunk(state.ID, 0, "hello")
						own.putChunk(state.ID, 5, "world")
					}
				} else if p := key.put(name, "helloworld"); p.StatusCode != http.StatusCreated {
					t.Errorf("%s: %s\n%s", name, p.Status, p.body)
				}
			}
		})
	}
	uploads.Wait()
	close(stop)
	others.Wait()
	files := d.files().Files
	if len(files) != 100 {
		t.Errorf("there are %d Files", len(files))
	}
	for _, f := range files {
		if f.ContentMissing {
			t.Errorf("the content of %s has been deleted", f.Name)
		}
	}
}
