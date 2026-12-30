package main

import (
	"bufio"
	"database/sql"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
	"github.com/davidsarkany/dfs/internal/store"
)

// put sends a whole file in a single request, to a path like name?expiry_days=3.
func (s *script) put(path, content string, headers ...string) page {
	s.t.Helper()
	return s.api(http.MethodPut, "upload/"+path, content, headers...)
}

func expectUploaded(t *testing.T, p page) (file listedFile) {
	t.Helper()
	if decode(t, p, &file); p.StatusCode != http.StatusCreated || file.ID == "" {
		t.Fatalf("got %s\n%s", p.Status, p.body)
	}
	return file
}

// begin sends the head of a request with content, and a part of that.
func (s *script) begin(path string, size int, part string, headers ...string) net.Conn {
	s.t.Helper()
	base := must(url.Parse(s.base))
	conn := must(net.Dial("tcp", base.Host))
	s.t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	more := ""
	for i := 0; i < len(headers); i += 2 {
		more += headers[i] + ": " + headers[i+1] + "\r\n"
	}
	fmt.Fprintf(conn, "PUT /api/v1/%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nContent-Length: %d\r\n%s\r\n%s", path, s.key, size, more, part)
	return conn
}

// readFinal returns the first answer that is not "100 Continue", or nil if there is none.
func readFinal(answers *bufio.Reader) *http.Response {
	for {
		resp, err := http.ReadResponse(answers, nil)
		if err != nil {
			return nil
		} else if resp.StatusCode != http.StatusContinue {
			return resp
		}
	}
}

// readAnswer returns the final answer on a connection.
func readAnswer(t *testing.T, conn net.Conn) page {
	t.Helper()
	resp := readFinal(bufio.NewReader(conn))
	if resp == nil {
		t.Fatal("no answer")
	}
	defer resp.Body.Close()
	return page{resp, string(must(io.ReadAll(resp.Body)))}
}

// arriving returns the ID of the only Upload that has at least n bytes on disk.
func (s *service) arriving(t *testing.T, n int64) (id string) {
	t.Helper()
	waitFor(t, "the content to arrive", func() bool {
		for _, entry := range must(os.ReadDir(filepath.Join(s.dataDir, "content"))) {
			if info, err := entry.Info(); err == nil && info.Size() >= n {
				id = entry.Name()
			}
		}
		return id != ""
	})
	return id
}

// expectNothing expects that nothing is left of a single request.
func (s *service) expectNothing(t *testing.T, d *device) {
	t.Helper()
	waitFor(t, "the end of the Upload", func() bool { return s.count(t, "uploads") == 0 })
	s.expectOnly(t)
	if n := s.count(t, "files") + s.count(t, "removals"); n != 0 {
		t.Errorf("%d rows are left", n)
	}
	d.expectUsed(0, 0)
}

func TestSingleRequest(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	content := testContent(chunkSize + 7)
	for _, name := range []string{"big.iso", "with space  .txt", "příliš žluťoučký kůň.txt", "100%.txt", "a#b?c&d=e+f;g.txt", "%2F", "..x", `quote"back\slash`, "日本🎉", strings.Repeat("é", 255)} {
		file := expectUploaded(t, key.put(url.PathEscape(name), content))
		if file.Name != name || file.Size != int64(len(content)) || file.HasPassword || file.ExpiresAt != "" || file.MaxDownloads != 0 {
			t.Errorf("%q: %+v", name, file)
		}
		if file.Link != s.URL+"/"+file.ID+"/"+url.PathEscape(name) || file.DirectLink != s.URL+"/d/"+file.ID+"/"+url.PathEscape(name) {
			t.Errorf("%q: %+v", name, file)
		}
		recipient := newDevice(t, s.URL)
		expectPage(t, recipient.get(path(t, file.Link)), http.StatusOK, "Download")
		if p := recipient.get(path(t, file.DirectLink)); p.StatusCode != http.StatusOK || p.body != content {
			t.Errorf("%q: %s with %d bytes", name, p.Status, len(p.body))
		}
	}
	if n := s.count(t, "files WHERE hex(sha256) = '"+strings.ToUpper(hashOf(content))+"'"); n != 10 {
		t.Errorf("%d Files have the right SHA-256", n)
	}
	for _, name := range []string{"a%2Fb", "%00", "%FF", strings.Repeat("x", 256)} {
		expectProblem(t, key.put(name, "x"), cannotUse, "bad-name")
	}
	for _, name := range []string{"", "a/b", "%2E", "%2E%2E"} {
		expectProblem(t, key.put(name, "x"), http.StatusNotFound, "not-available")
	}

	// The same file twice is two Files.
	first, second := expectUploaded(t, key.put("same", "")), expectUploaded(t, key.put("same", ""))
	if first.ID == second.ID || first.Size != 0 {
		t.Errorf("got %+v and %+v", first, second)
	}
	expectPage(t, newDevice(t, s.URL).get(path(t, second.DirectLink)), http.StatusOK, "")
	// It is an endpoint like any other, so it also works with a sign-in.
	expectUploaded(t, d.api(http.MethodPut, "upload/cookie", "x"))
	if strings.Contains(log.String(), key.key) || s.count(t, "uploads") != 0 {
		t.Errorf("%d Uploads are left, the log is:\n%s", s.count(t, "uploads"), log.String())
	}
}

func TestSingleRequestInParts(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.MaxFileSize = 64 << 20 })
	d := signedInDevice(t, s.URL)
	content := testContent(17 << 20)
	conn := d.createKey("x").begin("upload/x?sha256="+hashOf(content), len(content), content[:16<<20+1])
	// What is recorded does not count twice for the space on the disk.
	waitFor(t, "the first part to be recorded", func() bool { return s.count(t, "uploads WHERE received = 16777216") == 1 })
	d.expectUsed(17<<20, 17<<20)
	io.WriteString(conn, content[16<<20+1:])
	file := expectUploaded(t, readAnswer(t, conn))
	if p := newDevice(t, s.URL).get(path(t, file.DirectLink)); p.body != content {
		t.Errorf("got %s with %d bytes", p.Status, len(p.body))
	}
}

func TestChoicesOfSingleRequest(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) {
		cfg.DefaultLimits = store.ChosenLimits{ExpiryDays: 30, MaxDownloads: 7}
	})
	s.stopClock()
	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve", "User")
	key := eve.createKey("x")
	expect := func(query string, days, downloads int64) {
		t.Helper()
		file := expectUploaded(t, key.put("x"+query, "content"))
		want := ""
		if days > 0 {
			want = rfc3339(s.now().Add(time.Duration(days) * day))
		}
		if file.ExpiresAt != want || file.MaxDownloads != downloads {
			t.Errorf("%q: %+v", query, file)
		}
	}
	// What is not said is what the page would suggest. What is empty is not limited.
	expect("", 30, 7)
	expect("?expiry_days=3", 3, 7)
	expect("?max_downloads=5", 30, 5)
	expect("?expiry_days=3&max_downloads=5&sha256="+strings.ToUpper(hashOf("content"))+"&user="+eve.userID(), 3, 5)
	expect("?expiry_days=&max_downloads=", 0, 0)
	admin.setUserLimits(user, "", "", 10)
	expect("", 10, 7) // nobody has chosen it, so it is shortened
	expect("?max_downloads=5", 10, 5)
	expect("?expiry_days=10", 10, 7)
	for _, query := range []string{"?expiry_days=11", "?expiry_days="} {
		if got := expectProblem(t, key.put("x"+query, "content"), cannotUse, "expiry-too-long"); got.Minimum != 1 || got.Maximum != 10 {
			t.Errorf("%s: %+v", query, got)
		}
	}
	files := s.count(t, "files")
	for query, want := range map[string]struct {
		status int
		code   string
	}{
		"?expiry_days=0":                     {cannotUse, "bad-expiry-days"},
		"?expiry_days=x":                     {cannotUse, "bad-expiry-days"},
		"?expiry_days=36501":                 {cannotUse, "bad-expiry-days"},
		"?max_downloads=-1":                  {cannotUse, "bad-max-downloads"},
		"?max_downloads=1.5":                 {cannotUse, "bad-max-downloads"},
		"?sha256=":                           {cannotUse, "bad-sha256"},
		"?sha256=" + strings.Repeat("x", 64): {cannotUse, "bad-sha256"},
		"?sha256=abcd":                       {cannotUse, "bad-sha256"},
		"?expiry=3":                          {http.StatusBadRequest, "bad-parameter"},
		"?password=" + filePassword:          {http.StatusBadRequest, "bad-parameter"},
		"?expiry_days=3&expiry_days=4":       {http.StatusBadRequest, "bad-parameter"},
		"?Expiry_days=3":                     {http.StatusBadRequest, "bad-parameter"},
	} {
		expectProblem(t, key.put("x"+query, "content"), want.status, want.code)
	}
	r := key.request(http.MethodPut, "upload/x", "content")
	r.URL.RawQuery = "expiry_days=3;max_downloads=4"
	expectProblem(t, newDevice(t, s.URL).do(r), http.StatusBadRequest, "bad-request")

	for _, password := range []string{filePassword, "příliš %41 žluťoučký kůň", "日本🎉 with \"quotes\" & more"} {
		file := expectUploaded(t, key.put("x", "content", "Download-Password", password))
		recipient := newDevice(t, s.URL)
		expectAsked(t, recipient.get(path(t, file.DirectLink)), "Please enter the Download Password.")
		if p := recipient.get(path(t, file.DirectLink), basic(password)...); !file.HasPassword || p.body != "content" {
			t.Errorf("%q: %s", password, p.Status)
		}
		files++
	}
	for password, code := range map[string]string{"": "download-password-length", "short": "download-password-length", strings.Repeat("x", 129): "download-password-length",
		"latin-1: \xe1rv\xedz": "bad-password-header"} {
		expectProblem(t, key.put("x", "content", "Download-Password", password), cannotUse, code)
	}
	r = key.request(http.MethodPut, "upload/x", "content")
	r.Header["Download-Password"] = []string{filePassword, filePassword}
	expectProblem(t, newDevice(t, s.URL).do(r), cannotUse, "bad-password-header")
	if n := s.count(t, "files"); n != files || s.count(t, "uploads") != 0 {
		t.Errorf("there are %d Files, want %d, and %d Uploads", n, files, s.count(t, "uploads"))
	}
	s.expectNotStored(t, filePassword)
}

// A client that waits for "100 Continue" gets the answer without sending anything.
func TestSingleRequestIsRefusedBeforeItsBody(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve", "User")
	key := eve.createKey("x")
	expect := []string{"Expect", "100-continue"}
	refused := func(name string, conn net.Conn, status int, code string, maximum int64) {
		t.Helper()
		if got := expectProblem(t, readAnswer(t, conn), status, code); got.Maximum != maximum {
			t.Errorf("%s: %+v", name, got)
		}
	}
	refused("server maximum", key.begin("upload/x", maxFileSize+1, "", expect...), tooLarge, "too-large", maxFileSize)
	refused("query", key.begin("upload/x?a=b", 1000, "", expect...), http.StatusBadRequest, "bad-parameter", 0)
	refused("name", key.begin("upload/a%2Fb", 1000, "", expect...), cannotUse, "bad-name", 0)
	refused("wrong key", (&script{t: t, base: s.URL, key: "x"}).begin("upload/x", 1000, "", expect...), http.StatusUnauthorized, "wrong-key", 0)
	admin.setUserLimits(user, 5000, 3000, "")
	refused("User Limits", key.begin("upload/x", 3001, "", expect...), tooLarge, "too-large-for-user", 3000)
	expectUploaded(t, key.put("x", testContent(3000)))
	refused("storage", key.begin("upload/x", 2001, "", expect...), noRoom, "no-storage", 2000)
	// A client that does not wait gets the answer too.
	refused("already sending", key.begin("upload/x", 3000, testContent(3000)), noRoom, "no-storage", 2000)
	refused("already sending much", key.begin("upload/x", 5<<20, testContent(1000)), tooLarge, "too-large-for-user", 3000)

	conn := key.begin("upload/x", 2000, "", expect...)
	answer := bufio.NewReader(conn)
	if line := must(answer.ReadString('\n')); line != "HTTP/1.1 100 Continue\r\n" {
		t.Errorf("got %q", line)
	}
	must(answer.ReadString('\n'))
	io.WriteString(conn, testContent(2000))
	if line := must(answer.ReadString('\n')); line != "HTTP/1.1 201 Created\r\n" {
		t.Errorf("got %q", line)
	}

	// The size must be known.
	r := must(http.NewRequest(http.MethodPut, s.URL+"/api/v1/upload/x", io.MultiReader(strings.NewReader("content"))))
	r.Header.Set("Authorization", "Bearer "+key.key)
	expectProblem(t, eve.do(r), http.StatusLengthRequired, "length-required")
	conn = must(net.Dial("tcp", must(url.Parse(s.URL)).Host))
	defer conn.Close()
	fmt.Fprintf(conn, "PUT /api/v1/upload/x HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\n\r\n", key.key)
	refused("no body at all", conn, http.StatusLengthRequired, "length-required", 0)
	if n := s.count(t, "files"); n != 2 {
		t.Errorf("there are %d Files", n)
	}

	reserve := startServiceIn(t, t.TempDir(), "", 1<<60)
	key = signedInDevice(t, reserve.URL).createKey("x")
	expectProblem(t, key.put("x", ""), noRoom, "no-space")
}

// While it runs, it counts with its full size, but nobody can do anything with it.
func TestRunningSingleRequest(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	d, user := admin.addUser("eve", "User")
	key := d.createKey("x")
	content := testContent(3000)
	conn := key.begin("upload/x", 3000, content[:1000])
	id := s.arriving(t, 1000)
	d.expectUsed(3000, 3000)
	if list := d.uploads(); len(list) != 0 {
		t.Errorf("it is in the list: %+v", list)
	}
	d.expectNoFiles()
	var claim string
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
	defer db.Close()
	if err := db.QueryRow("SELECT claim FROM uploads").Scan(&claim); err != nil {
		t.Fatal(err)
	}
	d.claims[id] = claim
	for name, state := range map[string]uploadState{"state": d.askUpload(id), "chunk": d.putChunk(id, 0, "x"), "discard": d.discard(id),
		"with a key": readState(t, key.api(http.MethodDelete, "uploads/"+id, nil))} {
		if state.status != http.StatusNotFound || state.Problem.Code != "no-upload" {
			t.Errorf("%s: %+v", name, state)
		}
	}
	// The same file on a page is something else.
	if other := d.startUploadOf("x", 3000, 0); other.ID == id || other.Received != 0 || !d.discard(other.ID).Discarded {
		t.Errorf("got %+v", other)
	}
	s.wait(48 * time.Hour) // however long it takes, it is not abandoned
	s.RemoveAbandonedUploads()
	// New limits apply to what comes next, but the expiry is shortened at the end.
	admin.setUserLimits(user, 1, 1, 5)
	twin := admin.createKey("x").begin("upload/x", 3000, content)
	expectUploaded(t, readAnswer(t, twin))
	io.WriteString(conn, content[1000:])
	file := expectUploaded(t, readAnswer(t, conn))
	if left := must(time.Parse(time.RFC3339, file.ExpiresAt)).Sub(s.now()); left > 5*day || left < 5*day-time.Minute {
		t.Errorf("it expires in %v", left)
	}
	d.expectUsed(3000, 0)
}

// Of several that start at once, no more get a promise than there is room for.
func TestSingleRequestsAtTheLimitOfTheStorage(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	eve, user := admin.addUser("eve", "User")
	key := eve.createKey("x")
	admin.setUserLimits(user, 3500, "", "")
	content := testContent(1000)
	results := make(chan int, 12)
	release := make(chan bool)
	var refused sync.WaitGroup
	refused.Add(9)
	for range 12 {
		conn := key.begin("upload/same", 1000, content[:500], "Expect", "100-continue")
		go func() {
			answer := make(chan int, 1)
			go func() {
				resp := readFinal(bufio.NewReader(conn))
				if resp == nil {
					answer <- 0
					return
				}
				if resp.StatusCode == noRoom {
					refused.Done()
				}
				answer <- resp.StatusCode
			}()
			// The rest comes only when all others have been refused.
			select {
			case <-release:
				io.WriteString(conn, content[500:])
				results <- <-answer
			case status := <-answer:
				results <- status
			}
		}()
	}
	refused.Wait()
	eve.expectUsed(3000, 3000)
	close(release)
	got := map[int]int{}
	for range 12 {
		got[<-results]++
	}
	if got[http.StatusCreated] != 3 || got[noRoom] != 9 {
		t.Errorf("the answers are %v", got)
	}
	eve.expectUsed(3000, 0)
}

func TestSingleRequestThatFails(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.UploadPause = 400 * time.Millisecond })
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	content := testContent(1000)

	got := expectProblem(t, key.put("x?sha256="+hashOf("other"), content), cannotUse, "wrong-sha256")
	if !strings.Contains(got.Message, "Nothing of it was kept") {
		t.Errorf("got %+v", got)
	}
	s.expectNothing(t, d)
	expectProblem(t, key.put("x?sha256="+hashOf("other"), ""), cannotUse, "wrong-sha256")
	s.expectNothing(t, d)

	// Too few bytes: only the direction of the sender ends, or all of it does.
	conn := key.begin("upload/x", 1000, content[:999])
	conn.(*net.TCPConn).CloseWrite()
	expectProblem(t, readAnswer(t, conn), http.StatusBadRequest, "upload-incomplete")
	s.expectNothing(t, d)
	for _, part := range []string{"", content[:500]} {
		conn = key.begin("upload/x", 1000, part)
		waitFor(t, "the start", func() bool { return s.count(t, "uploads") == 1 })
		conn.Close()
		s.expectNothing(t, d)
	}

	// Data that comes slowly is fine, but not a pause.
	conn = key.begin("upload/x", 1000, content[:500])
	for i := 500; i < 1000; i += 100 {
		time.Sleep(150 * time.Millisecond)
		io.WriteString(conn, content[i:i+100])
	}
	slow := expectUploaded(t, readAnswer(t, conn))
	expectDone(t, key.api(http.MethodDelete, "files/"+slow.ID, nil))
	conn = key.begin("upload/x", 1000, content[:500])
	p := readAnswer(t, conn)
	expectProblem(t, p, http.StatusRequestTimeout, "upload-paused")
	if !p.Close {
		t.Error("the connection is still open")
	}
	s.expectNothing(t, d)

	// Too many: what follows is no part of the File.
	conn = key.begin("upload/x", 1000, content+"more")
	if file := expectUploaded(t, readAnswer(t, conn)); file.Size != 1000 {
		t.Errorf("got %+v", file)
	} else if p := d.get(path(t, file.DirectLink)); p.body != content {
		t.Errorf("got %d bytes", len(p.body))
	}
}

// The rest never comes, so nothing may wait for it.
func TestCuttingSingleRequest(t *testing.T) {
	for name, c := range map[string]struct {
		cut    func(admin, eve *device, user, key string) page
		status int
		code   string
	}{
		"key revoked":   {func(_, eve *device, _, key string) page { return eve.revokeKey(key) }, http.StatusUnauthorized, "wrong-key"},
		"User disabled": {func(admin, _ *device, user, _ string) page { return admin.act(user, "disable") }, http.StatusForbidden, "user-disabled"},
		"User deleted":  {func(admin, _ *device, user, _ string) page { return admin.deleteUser(user, "0") }, http.StatusUnauthorized, "wrong-key"},
	} {
		t.Run(name, func(t *testing.T) {
			var log logBuffer
			s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log))
			admin := signedInDevice(t, s.URL)
			eve, user := admin.addUser("eve", "User")
			key, other := eve.createKey("x"), admin.createKey("other")
			content := testContent(1000)
			conn := key.begin("upload/x", 1000, content[:500])
			s.arriving(t, 500)
			mine := other.begin("upload/mine", 1000, content[:600])
			s.arriving(t, 600)
			begin := time.Now()
			expectDone(t, c.cut(admin, eve, user, key.id))
			expectProblem(t, readAnswer(t, conn), c.status, c.code)
			if took := time.Since(begin); took > 5*time.Second {
				t.Errorf("it took %v", took)
			}
			io.WriteString(mine, content[600:])
			expectUploaded(t, readAnswer(t, mine))
			if n := s.count(t, "uploads"); n != 0 || s.count(t, "files") != 1 {
				t.Errorf("%d Uploads and %d Files are left", n, s.count(t, "files"))
			}
			if entries := must(os.ReadDir(filepath.Join(s.dataDir, "content"))); len(entries) != 1 {
				t.Errorf("on disk: %v", entries)
			}
			if strings.Contains(log.String(), "level=ERROR") {
				t.Errorf("the log is:\n%s", log.String())
			}
		})
	}
}

// Everything has arrived when the key is revoked, or the User disabled or deleted, but it is
// not recorded yet.
func TestSingleRequestCutAtTheLastMoment(t *testing.T) {
	for name, c := range map[string]struct {
		change []string
		status int
		code   string
	}{
		"key revoked":   {[]string{"DELETE FROM api_keys"}, http.StatusUnauthorized, "wrong-key"},
		"User disabled": {disableEve, http.StatusForbidden, "user-disabled"},
		"User deleted":  {deleteEve, http.StatusUnauthorized, "wrong-key"},
	} {
		t.Run(name, func(t *testing.T) {
			s := startService(t)
			admin := signedInDevice(t, s.URL)
			eve, _ := admin.addUser("eve", "User")
			conn := eve.createKey("x").begin("upload/x", 1000, testContent(1000)[:999])
			s.arriving(t, 999)
			s.afterChange(t, 1, func() { io.WriteString(conn, "!") }, c.change...)
			expectProblem(t, readAnswer(t, conn), c.status, c.code)
			s.RemoveExpiredFiles() // this also removes the content of what was deleted
			s.expectNothing(t, admin)
			expectIntact(t, s.dataDir)
		})
	}
}

// If even the removal fails, the next regular one does it.
func TestSingleRequestThatCannotBeRemoved(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	s.damage(t, "CREATE TRIGGER fail BEFORE DELETE ON uploads BEGIN SELECT raise(ABORT, 'no'); END")
	expectProblem(t, d.createKey("x").put("x?sha256="+hashOf("other"), "content"), cannotUse, "wrong-sha256")
	if n := s.count(t, "uploads"); n != 1 {
		t.Fatalf("there are %d Uploads", n)
	}
	s.damage(t, "DROP TRIGGER fail")
	s.RemoveAbandonedUploads()
	s.expectNothing(t, d)
}

func TestSingleRequestOnFullDisk(t *testing.T) {
	s := startServiceIn(t, smallDisk(t), "", 0)
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	key.ask("files") // so this use does not have to be recorded any more
	content := testContent(4 << 20)
	conn := key.begin("upload/x", len(content), content[:1000])
	s.arriving(t, 1000)
	free := fill(t, s.dataDir, 1<<20)
	go io.WriteString(conn, content[1000:]) // it may not be read to the end
	expectProblem(t, readAnswer(t, conn), noRoom, "upload-disk-full")
	waitFor(t, "the removal", func() bool {
		s.RemoveAbandonedUploads()
		return s.count(t, "uploads") == 0
	})
	s.expectOnly(t)
	free()
	expectUploaded(t, key.put("x", content))
}

// Whatever had arrived when the server was killed is gone after the next start.
func TestSingleRequestInKilledServer(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	s := &service{dataDir: dir}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	cookies := d.http.Jar.Cookies(must(url.Parse(base)))
	key := d.createKey("x")
	for name, c := range map[string]struct {
		part    int
		reached string
	}{
		"nothing has arrived":    {0, "uploads"},
		"a part":                 {1 << 20, "uploads"},
		"more than was recorded": {17 << 20, "uploads WHERE received > 0"},
	} {
		conn := key.begin("upload/x", 20<<20, strings.Repeat("x", c.part))
		waitFor(t, name, func() bool { return s.count(t, c.reached) == 1 })
		if c.part > 0 {
			s.arriving(t, int64(c.part))
		}
		kill()
		conn.Close()
		if n := s.count(t, "uploads"); n != 1 {
			t.Fatalf("%s: %d Uploads", name, n)
		}
		base, kill = startProcess(t, dir)
		d = newDevice(t, base)
		d.http.Jar.SetCookies(must(url.Parse(base)), cookies)
		key.base = base
		s.expectNothing(t, d)
	}
	expectUploaded(t, key.put("x", "content"))
}

// A server that is stopped does not leave anything either.
func TestSingleRequestInStoppedServer(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	s := &service{dataDir: dir}
	env, stop := startServer(t, dir)
	key := signedInDevice(t, "http://"+env["DFS_LISTEN"]).createKey("x")
	key.begin("upload/x", 1000, "part")
	s.arriving(t, 4)
	stop()
	if n := s.count(t, "uploads"); n != 0 {
		t.Errorf("%d Uploads are left", n)
	}
	s.expectOnly(t)
}

// The log says nothing that is secret, whatever goes wrong.
func TestSecretsOfScriptsAreNotLogged(t *testing.T) {
	var log logBuffer
	s := startServiceIn(t, t.TempDir(), "", 0, logTo(&log), func(cfg *server.Config) { cfg.LogRecipientIP, cfg.LogSignInIP = true, true })
	d := signedInDevice(t, s.URL)
	key := d.createKey("x")
	s.damage(t, "CREATE TRIGGER fail BEFORE INSERT ON files BEGIN SELECT raise(ABORT, 'no'); END")
	expectProblem(t, key.put("x", "the content", "Download-Password", filePassword), http.StatusInternalServerError, "error")
	s.expectNothing(t, d)
	expectProblem(t, (&script{t: t, base: s.URL, key: "dfs_wrong"}).put("x", "the content", "Download-Password", filePassword), http.StatusUnauthorized, "wrong-key")
	got := log.String()
	if !strings.Contains(got, "request failed") {
		t.Errorf("the log is:\n%s", got)
	}
	for _, secret := range []string{"dfs_", filePassword, "the content", key.key} {
		if strings.Contains(got, secret) {
			t.Errorf("%q is in the log:\n%s", secret, got)
		}
	}
}
