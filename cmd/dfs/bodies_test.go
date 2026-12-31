package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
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
)

// begin sends the head of a request to an endpoint and a part of its body. The length says
// how much is announced: a Content-Length, or "chunked".
func (d *device) begin(r request, length, part string, headers ...string) net.Conn {
	d.t.Helper()
	conn := must(net.Dial("tcp", must(url.Parse(d.base)).Host))
	d.t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	head := d.apiRequest(r.method, r.path, nil, headers...)
	for _, cookie := range d.http.Jar.Cookies(head.URL) {
		head.AddCookie(cookie)
	}
	head.Header.Set("Content-Type", "application/json")
	if length == "chunked" {
		head.Header.Set("Transfer-Encoding", "chunked")
	} else {
		head.Header.Set("Content-Length", length)
	}
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\n", r.method, head.URL.RequestURI(), head.URL.Host)
	head.Header.Write(conn)
	fmt.Fprintf(conn, "\r\n%s", part)
	return conn
}

// expectEnd expects an answer with a status, and that the server closes the connection
// after it, without waiting for more of the body than the time for one allows.
func expectEnd(t *testing.T, name string, conn net.Conn, status int, code string) {
	t.Helper()
	begin := time.Now()
	answer := bufio.NewReader(conn)
	resp, err := http.ReadResponse(answer, nil)
	if err != nil {
		t.Errorf("%s: no answer: %v", name, err)
		return
	}
	body, err := io.ReadAll(resp.Body)
	if resp.StatusCode != status || err != nil || !strings.Contains(string(body), `"code":"`+code+`"`) {
		t.Errorf("%s: got %s, %v, want %d with %s\n%s", name, resp.Status, err, status, code, body)
	}
	if _, err := io.Copy(io.Discard, answer); errors.Is(err, os.ErrDeadlineExceeded) || time.Since(begin) > 10*time.Second {
		t.Errorf("%s: the connection is still open after %v", name, time.Since(begin))
	}
}

func hasBody(method string) bool {
	return method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch
}

func isContent(e endpoint) bool {
	return e.method == http.MethodPut && (strings.HasPrefix(e.path, "uploads/") || strings.HasPrefix(e.path, "upload/"))
}

// bodyFixture is a service with something for every endpoint to change.
func bodyFixture(t *testing.T) (s *service, admin *device, endpoints []endpoint, state func() string) {
	s = startBehindProxy(t, func(cfg *server.Config) { cfg.FormTimeout = 500 * time.Millisecond })
	admin = signedInDevice(t, s.URL)
	_, user := admin.addUser("eve", "User")
	file := admin.uploadWithPassword("x", filePassword).File.ID
	upload := admin.startUpload("half", 100).ID
	key := admin.createKey("script").id
	state = func() string {
		return admin.ask("session").body + admin.ask("uploads").body + admin.ask("users").body + admin.ask("keys").body +
			admin.ask("files/"+file).body
	}
	return s, admin, allEndpoints(file, upload, key, user), state
}

// Where no body belongs, it is refused before anything changes, whatever it says.
func TestUnexpectedBody(t *testing.T) {
	_, admin, endpoints, state := bodyFixture(t)
	before := state()
	endless := "ffffffff\r\n" + strings.Repeat("x", 100_000)
	for _, e := range endpoints {
		if hasBody(e.method) {
			continue
		}
		for name, body := range map[string]io.Reader{
			"known length": strings.NewReader("{}"), "unknown length": io.MultiReader(strings.NewReader("{}")),
			"too large": strings.NewReader(strings.Repeat("x", 100_000)),
		} {
			r := admin.apiRequest(e.method, e.path, nil)
			sent := must(http.NewRequest(e.method, r.URL.String(), body))
			sent.Header = r.Header
			expectProblem(t, admin.do(sent), http.StatusBadRequest, "bad-request")
			if t.Failed() {
				t.Fatalf("%v with %s", e, name)
			}
		}
		expectEnd(t, e.String()+" with an endless body", admin.begin(e.request, "chunked", endless), http.StatusBadRequest, "bad-request")
	}
	if after := state(); after != before {
		t.Errorf("something has changed:\n%s\n%s", before, after)
	}
}

// A proxy can pass on a request without a body as one of unknown length.
func TestEmptyBodyOfUnknownLength(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	file := d.upload("x", "content").File.ID
	conn := d.begin(request{http.MethodDelete, "files/" + file, nil}, "chunked", "0\r\n\r\n")
	if line, err := bufio.NewReader(conn).ReadString('\n'); err != nil || !strings.Contains(line, " 204 ") {
		t.Errorf("got %q, %v", line, err)
	}
	d.expectNoFiles()
}

// Nobody can keep a connection by not sending the body, whoever they are and whatever the
// answer is.
func TestBodyThatNeverArrives(t *testing.T) {
	s, admin, endpoints, state := bodyFixture(t)
	nobody := newDevice(t, s.URL)
	nobody.user = admin.userID()
	other := admin.anotherWindow()
	other.user = "99"
	before := state()
	var all sync.WaitGroup
	endpoints = append(endpoints, endpoint{request: request{http.MethodPost, "session", nil}}, endpoint{request: request{http.MethodPost, "nothing", nil}},
		endpoint{request: request{http.MethodDelete, "nothing", nil}})
	for _, e := range endpoints {
		for _, length := range []string{"100", "chunked"} {
			part := "{"
			if length == "chunked" {
				part = "64\r\n{"
			}
			name := e.String() + ", " + length
			expect := func(who string, d *device, status int, code string, headers ...string) {
				t.Helper()
				switch {
				case e.path == "nothing" && code != "cross-site":
					status, code = http.StatusNotFound, "not-available"
				case e.String() == "POST session" && code != "cross-site", e.path == "session" && code == "signed-out", e.String() == "GET session":
					status, code = http.StatusBadRequest, "bad-request" // for everybody
				}
				all.Go(func() {
					expectEnd(t, name+", "+who, d.begin(e.request, length, part, headers...), status, code)
				})
			}
			expect("signed out", nobody, http.StatusUnauthorized, "signed-out")
			if e.method != http.MethodGet {
				expect("from another site", admin, http.StatusForbidden, "cross-site", "Origin", "https://evil.example", "Sec-Fetch-Site", "cross-site")
			}
			expect("of another User", other, http.StatusPreconditionFailed, "other-user")
			if !isContent(e) { // that may take its time
				expect("signed in", admin, http.StatusBadRequest, "bad-request")
			}
		}
	}
	all.Wait()
	if after := state(); after != before {
		t.Errorf("something has changed:\n%s\n%s", before, after)
	}
}

// beginPage is begin for what is not an endpoint, without anybody signed in.
func beginPage(t *testing.T, s *service, method, path, length, part string) net.Conn {
	t.Helper()
	conn := must(net.Dial("tcp", s.Listener.Addr().String()))
	t.Cleanup(func() { conn.Close() })
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	announced := "Content-Length: " + length
	if length == "chunked" {
		announced = "Transfer-Encoding: chunked"
	}
	fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\n%s\r\n\r\n%s", method, path, announced, part)
	return conn
}

// The same as TestBodyThatNeverArrives, for the pages and links.
func TestPageBodyThatNeverArrives(t *testing.T) {
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.FormTimeout = 500 * time.Millisecond })
	d := signedInDevice(t, s.URL)
	open, protected := d.upload("x", "content").File, d.uploadWithPassword("y", filePassword).File
	var all sync.WaitGroup
	for _, c := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/", http.StatusBadRequest},
		{http.MethodGet, "/-/", http.StatusBadRequest},
		{http.MethodGet, "/-/health", http.StatusBadRequest},
		{http.MethodGet, "/-/static/x/style.css", http.StatusBadRequest},
		{http.MethodGet, path(t, open.Link), http.StatusBadRequest},
		{http.MethodGet, path(t, open.DirectLink), http.StatusBadRequest},
		{http.MethodPost, path(t, open.Link), http.StatusSeeOther},
		{http.MethodPost, path(t, protected.Link), http.StatusBadRequest},
		{http.MethodPost, "/nothing", http.StatusNotFound},
		{http.MethodPut, "/nothing", http.StatusNotFound},
		{http.MethodDelete, "/-/", http.StatusNotFound},
		{http.MethodOptions, "/nothing", http.StatusNotFound},
		{http.MethodOptions, "*", http.StatusBadRequest},
	} {
		for length, part := range map[string]string{"100": "p", "chunked": "64\r\np"} {
			all.Go(func() {
				name := c.method + " " + c.path + ", " + length
				begin := time.Now()
				answer := bufio.NewReader(beginPage(t, s, c.method, c.path, length, part))
				resp, err := http.ReadResponse(answer, nil)
				if err != nil {
					t.Errorf("%s: no answer: %v", name, err)
					return
				}
				if resp.StatusCode != c.status {
					t.Errorf("%s: got %s, want %d", name, resp.Status, c.status)
				}
				page, _ := io.ReadAll(resp.Body)
				if c.method == http.MethodGet && !strings.Contains(string(page), "The request could not be read completely") {
					t.Errorf("%s: got %s", name, page)
				}
				if _, err := io.Copy(io.Discard, answer); errors.Is(err, os.ErrDeadlineExceeded) || time.Since(begin) > 10*time.Second {
					t.Errorf("%s: the connection is still open after %v", name, time.Since(begin))
				}
			})
		}
	}
	all.Wait()
}

// Go would answer this request itself, and wait for its body without limit.
func TestGeneralOptionsReachTheHandler(t *testing.T) {
	env, stop := startServer(t, t.TempDir())
	defer stop()
	conn := must(net.Dial("tcp", env["DFS_LISTEN"]))
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	fmt.Fprint(conn, "OPTIONS * HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("X-Robots-Tag") == "" {
		t.Errorf("got %s, %v", resp.Status, resp.Header)
	}
}

// A proxy can pass on a request without a body as one of unknown length. The time for a body is
// over long before the end of the Download, and must not cut it.
func TestDownloadWithEmptyBodyOfUnknownLength(t *testing.T) {
	const timeout = 300 * time.Millisecond
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) { cfg.FormTimeout = timeout })
	content := strings.Repeat("x", maxFileSize)
	file := signedInDevice(t, s.URL).upload("x", content).File
	conn := beginPage(t, s, http.MethodGet, path(t, file.DirectLink), "chunked", "0\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * timeout) // most of the content does not fit into the buffers of the connection
	got, err := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || err != nil || string(got) != content {
		t.Errorf("got %s with %d bytes, %v", resp.Status, len(got), err)
	}
}

// What has no body may take longer than the time for one.
func TestFormTimeoutDoesNotCutChanges(t *testing.T) {
	s, admin, _, _ := bodyFixture(t)
	file, upload := admin.fileID("x"), admin.uploads()[0].ID
	for _, path := range []string{"files/" + file, "uploads/" + upload} {
		release := s.lockDatabase(t)
		time.AfterFunc(1200*time.Millisecond, release)
		p := admin.api(http.MethodDelete, path, nil)
		if p.StatusCode/100 != 2 {
			t.Errorf("%s: got %s\n%s", path, p.Status, p.body)
		}
	}
	admin.expectNoFiles()
	if list := admin.unfinished(); list != "" {
		t.Errorf("the Upload is still there: %s", list)
	}
}

// lockDatabase lets nobody write until release is called.
func (s *service) lockDatabase(t *testing.T) (release func()) {
	t.Helper()
	db := must(sql.Open("sqlite", filepath.Join(s.dataDir, "dfs.db")+"?_pragma=busy_timeout(5000)"))
	writer := must(db.Conn(context.Background()))
	must(writer.ExecContext(context.Background(), "BEGIN IMMEDIATE"))
	return func() {
		if _, err := writer.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
		db.Close()
	}
}
