package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// uploadState is the server's answer to requests about an Upload.
type uploadState struct {
	status      int
	ID          string
	Claim       string
	Received    int64
	Error       string  `json:"-"` // the message
	Problem     problem `json:"error"`
	Discarded   bool
	RemoveAt    string `json:"remove_at"`
	HasPassword bool   `json:"has_password"`
	NeedsChoice bool   `json:"needs_choice"`
	Limits      struct {
		ExpiryDays   int64 `json:"expiry_days"`
		MaxDownloads int64 `json:"max_downloads"`
	}
	File *struct {
		ID, Link     string
		DirectLink   string `json:"direct_link"`
		ExpiresAt    string `json:"expires_at"`
		MaxDownloads int64  `json:"max_downloads"`
		HasPassword  bool   `json:"has_password"`
	}
}

func readState(t *testing.T, p page) uploadState {
	t.Helper()
	state := uploadState{status: p.StatusCode}
	if err := json.Unmarshal([]byte(p.body), &state); err != nil {
		t.Fatalf("%s: %v in %q", p.Status, err, p.body)
	}
	state.Error = state.Problem.Message
	return state
}

// unchanged is when the files of most tests were modified.
const unchanged = 1_700_000_000_123

// startUpload starts or continues an Upload of a file that never changes.
func (d *device) startUpload(name string, size int64) uploadState {
	d.t.Helper()
	return d.startUploadOf(name, size, unchanged)
}

func (d *device) startUploadOf(name string, size, modified int64) uploadState {
	d.t.Helper()
	return d.startUploadAgain("", name, size, modified)
}

// startUploadAgain starts or continues an Upload like a window that has had it
// before, as the Upload previous.
func (d *device) startUploadAgain(previous, name string, size, modified int64) uploadState {
	d.t.Helper()
	return d.sendStart("", previous, name, size, modified)
}

// sendStart sends the request that starts or continues an Upload.
func (d *device) sendStart(attempt, previous, name string, size, modified int64) uploadState {
	d.t.Helper()
	state := readState(d.t, d.api(http.MethodPost, "uploads",
		map[string]any{"name": name, "size": size, "modified": modified, "previous": previous, "attempt": attempt}))
	if state.status == http.StatusOK {
		d.claims[state.ID] = state.Claim
	}
	return state
}

// userID is the User whom the page of the device was made for. Like that page, it does not
// change when somebody else signs in in another window.
func (d *device) userID() string {
	d.t.Helper()
	if d.user == "" {
		if p := d.ask("session"); p.StatusCode == http.StatusOK {
			var session struct{ User struct{ ID int64 } }
			decode(d.t, p, &session)
			d.user = fmt.Sprint(session.User.ID)
		}
	}
	return d.user
}

func (d *device) askUpload(id string) uploadState {
	d.t.Helper()
	return readState(d.t, d.ask("uploads/"+id))
}

// chunkPath is where to send a chunk with this content.
func (d *device) chunkPath(id string, offset int64, content string) string {
	return fmt.Sprintf("/api/v1/uploads/%s?user=%s&offset=%d&sha256=%x&claim=%s",
		id, d.userID(), offset, sha256.Sum256([]byte(content)), d.claims[id])
}

// putChunk sends a chunk.
func (d *device) putChunk(id string, offset int64, content string) uploadState {
	d.t.Helper()
	return d.putBody(d.chunkPath(id, offset, content), strings.NewReader(content))
}

// putBody sends a request body. If its type hides its length, so does the request.
func (d *device) putBody(path string, body io.Reader) uploadState {
	d.t.Helper()
	resp, err := d.http.Do(must(http.NewRequest(http.MethodPut, d.base+path, body)))
	if err != nil {
		d.t.Fatal(err)
	}
	defer resp.Body.Close()
	return readState(d.t, page{resp, string(must(io.ReadAll(resp.Body)))})
}

// upload sends a whole file in chunks and returns the last answer.
func (d *device) upload(name, content string) uploadState {
	d.t.Helper()
	created := d.startUpload(name, int64(len(content)))
	if created.status != http.StatusOK {
		d.t.Fatalf("cannot start an Upload: %+v", created)
	}
	return d.continueUpload(created.ID, created.Received, content)
}

func (d *device) continueUpload(id string, received int64, content string) uploadState {
	d.t.Helper()
	for {
		end := min(int(received)+chunkSize, len(content))
		state := d.putChunk(id, received, content[received:end])
		if state.status != http.StatusOK || state.Received != int64(end) {
			d.t.Fatalf("chunk at %d: %+v", received, state)
		}
		if state.File != nil {
			return state
		}
		received = state.Received
	}
}

// path is the part of a link after the host.
func path(t *testing.T, link string) string {
	t.Helper()
	return must(url.Parse(link)).EscapedPath()
}

func (d *device) expectContent(state uploadState, content string) {
	d.t.Helper()
	p := d.get(path(d.t, state.File.DirectLink))
	if p.StatusCode != http.StatusOK || p.body != content {
		d.t.Fatalf("got %s with %d bytes, want the %d bytes uploaded", p.Status, len(p.body), len(content))
	}
}

// testContent is different at every offset.
func testContent(size int) string {
	var b bytes.Buffer
	for b.Len() < size {
		fmt.Fprintf(&b, "%d,", b.Len())
	}
	return b.String()[:size]
}

// secondUser creates a User who is not an Admin and signs them in.
func (s *service) secondUser(t *testing.T) *device {
	t.Helper()
	s.damage(t, "INSERT INTO users (username, is_admin, password_hash) SELECT 'eve', 0, password_hash FROM users")
	d := newDevice(t, s.URL)
	expectDone(t, d.signIn("eve", adminPassword))
	return d
}

func TestUploadAndDownload(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(2*chunkSize + chunkSize/2)

	created := d.startUpload("report.pdf", int64(len(content)))
	d.putChunk(created.ID, 0, content[:chunkSize])
	d.expectNoFiles()
	expectPage(t, d.get("/d/"+created.ID), http.StatusNotFound, "Not available")
	state := d.continueUpload(created.ID, chunkSize, content)

	if !regexp.MustCompile(`^[A-Za-z0-9]{8}$`).MatchString(state.File.ID) {
		t.Errorf("the ID is %q", state.File.ID)
	}
	if want := s.URL + "/" + state.File.ID + "/report.pdf"; state.File.Link != want {
		t.Errorf("the link is %q, want %q", state.File.Link, want)
	}
	if list := d.files().Files; len(list) != 1 || list[0].Link != state.File.Link {
		t.Errorf("the list is %+v", list)
	}

	recipient := newDevice(t, s.URL)
	p := recipient.get(path(t, state.File.Link))
	for _, want := range []string{"report.pdf", "2.5 MB", `<form class="fields" method="post">`, `<button class="main">Download<`} {
		expectPage(t, p, http.StatusOK, want)
	}
	recipient.expectContent(state, content)
}

func TestEmptyFile(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	d.expectContent(d.upload("empty", ""), "")
}

func TestMaximumFileSize(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	if state := d.startUpload("largest", maxFileSize); state.status != http.StatusOK {
		t.Errorf("the largest allowed file: %+v", state)
	}
	for _, size := range []string{fmt.Sprint(maxFileSize + 1), "99999999999999999999999"} {
		p := d.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": size, "modified": 1}, "Accept-Language", "hu")
		expectPage(t, p, http.StatusRequestEntityTooLarge, "Legfeljebb 8 MB")
	}
	for _, size := range []string{"", "-1", "-99999999999999999999999", "1.5", "x"} {
		p := d.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": size, "modified": 1})
		expectPage(t, p, http.StatusBadRequest, "error")
	}
}

func TestSizeBeyondLargestNumber(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir, "DFS_MAX_FILE_SIZE", "9223372036854775807B")
	defer stop()
	d := signedInDevice(t, "http://"+env["DFS_LISTEN"])
	for size, status := range map[string]int{
		"9223372036854775807":  http.StatusInsufficientStorage,
		"9223372036854775808":  http.StatusRequestEntityTooLarge,
		"-9223372036854775809": http.StatusBadRequest,
	} {
		p := d.api(http.MethodPost, "uploads", map[string]any{"name": "x", "size": size, "modified": 1})
		if p.StatusCode != status {
			t.Errorf("size %s: %s, want %d", size, p.Status, status)
		}
	}
}

// Confirmed content can only get lost by damage. It must not become a File with
// a hole in it.
func TestDamagedUploadIsNotFinished(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(chunkSize + 10)
	for name, damage := range map[string]func(path string) error{
		"shortened": func(path string) error { return os.Truncate(path, chunkSize-1) },
		"empty":     func(path string) error { return os.Truncate(path, 0) },
		"removed":   os.Remove,
	} {
		t.Run(name, func(t *testing.T) {
			d.t = t
			id := d.startUpload("x", int64(len(content))).ID
			d.putChunk(id, 0, content[:chunkSize])
			if err := damage(filepath.Join(s.dataDir, "content", id)); err != nil {
				t.Fatal(err)
			}
			state := d.putChunk(id, chunkSize, content[chunkSize:])
			if state.status != http.StatusGone || state.File != nil || !strings.Contains(state.Error, "start again") {
				t.Errorf("got %+v", state)
			}
			d.expectNoFiles()
			if again := d.startUpload("x", int64(len(content))); again.status != http.StatusOK || again.ID == id || again.Received != 0 {
				t.Errorf("cannot start again: %+v", again)
			}
		})
	}
}

// Go would keep the connection if little is left of the body. Browsers must not
// send more on it while they are still sending that.
func TestOversizedChunkEndsConnection(t *testing.T) {
	t.Parallel()
	d := signedInDevice(t, startService(t).URL)
	id := d.startUpload("x", 2*chunkSize).ID
	junk := strings.Repeat("!", chunkSize+100)
	for name, c := range map[string]struct {
		offset int64
		status int
	}{
		"next chunk":   {0, http.StatusRequestEntityTooLarge},
		"wrong offset": {1, http.StatusConflict},
	} {
		// The reader hides the length.
		body := io.MultiReader(strings.NewReader(junk))
		resp := must(d.http.Do(must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(id, c.offset, junk), body))))
		resp.Body.Close()
		if resp.StatusCode != c.status || !resp.Close {
			t.Errorf("%s: %s, connection closed: %t", name, resp.Status, resp.Close)
		}
	}
}

// brokenReader ends in the middle of a chunk.
type brokenReader struct{ io.Reader }

func (b brokenReader) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

// putBroken sends a request that ends in the middle of its body, and returns the
// answer. The request says that its body has this length, or hides it if that is -1.
//
// Only the sending direction of the connection ends. If all of it did, nothing would
// show when the server is done with the request. It could even arrive after the next
// one, and rightly take over the Upload as the newest.
func (d *device) putBroken(path, half string, length int64) uploadState {
	d.t.Helper()
	conn := d.sendBroken(path, half, length)
	defer conn.Close()
	if err := conn.CloseWrite(); err != nil {
		d.t.Fatal(err)
	}
	resp := must(http.ReadResponse(bufio.NewReader(conn), nil))
	defer resp.Body.Close()
	return readState(d.t, page{resp, string(must(io.ReadAll(resp.Body)))})
}

// sendBroken sends the same request as putBroken, but leaves the connection open.
func (d *device) sendBroken(path, half string, length int64) *net.TCPConn {
	d.t.Helper()
	req := must(http.NewRequest(http.MethodPut, d.base+path, brokenReader{strings.NewReader(half)}))
	req.ContentLength = length
	req.AddCookie(d.http.Jar.Cookies(req.URL)[0])
	var broken bytes.Buffer
	if err := req.Write(&broken); err == nil {
		d.t.Fatal("the request is complete")
	}
	conn := must(net.Dial("tcp", req.URL.Host)).(*net.TCPConn)
	d.t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(holdTimeout))
	must(conn.Write(broken.Bytes()))
	return conn
}

func TestWrongChunksChangeNothing(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	const size = 2*chunkSize + 100
	content := testContent(size)
	junk := strings.Repeat("!", size)
	id := d.startUpload("x", size).ID

	expect := func(name string, got uploadState, status int, received int64) {
		t.Helper()
		if got.status != status || got.Received != received || got.File != nil || (got.Error == "") != (status == http.StatusOK) {
			t.Errorf("%s: %+v, want status %d and %d received", name, got, status, received)
		}
	}
	unknownLength := func(id string, offset int64, content string) uploadState {
		return d.putBody(d.chunkPath(id, offset, content), io.MultiReader(strings.NewReader(content)))
	}

	expect("gap", d.putChunk(id, 1, junk[:10]), http.StatusConflict, 0)
	expect("empty", d.putChunk(id, 0, ""), http.StatusOK, 0)
	expect("first", d.putChunk(id, 0, content[:chunkSize]), http.StatusOK, chunkSize)
	expect("repeated", d.putChunk(id, 0, junk[:chunkSize]), http.StatusConflict, chunkSize)
	expect("overlapping", d.putChunk(id, chunkSize-1, junk[:chunkSize]), http.StatusConflict, chunkSize)
	expect("oversized", d.putChunk(id, chunkSize, junk[:chunkSize+1]), http.StatusRequestEntityTooLarge, chunkSize)
	expect("oversized, unknown length", unknownLength(id, chunkSize, junk[:chunkSize+1]), http.StatusRequestEntityTooLarge, chunkSize)
	expect("negative", d.putChunk(id, -1, junk[:10]), http.StatusBadRequest, 0)

	// The connection breaks in the middle, with and without a known length.
	for _, length := range []int64{-1, chunkSize} {
		half := junk[:chunkSize/2]
		expect(fmt.Sprintf("half a chunk with length %d", length),
			d.putBroken(d.chunkPath(id, chunkSize, half), half, length), http.StatusBadRequest, chunkSize)
	}

	expect("second, unknown length", unknownLength(id, chunkSize, content[chunkSize:2*chunkSize]), http.StatusOK, 2*chunkSize)
	expect("beyond the end", d.putChunk(id, 2*chunkSize, junk[:101]), http.StatusRequestEntityTooLarge, 2*chunkSize)
	last := d.putChunk(id, 2*chunkSize, content[2*chunkSize:])
	if last.File == nil {
		t.Fatalf("not finished: %+v", last)
	}

	// Chunks after the last one only learn what has become of the Upload.
	for _, offset := range []int64{0, 2 * chunkSize, size} {
		late := d.putChunk(id, offset, junk[:100])
		if late.status != http.StatusOK || late.File == nil || *late.File != *last.File {
			t.Errorf("late chunk at %d: %+v", offset, late)
		}
	}
	d.expectContent(last, content)
	if n := len(d.files().Files); n != 1 {
		t.Errorf("there are %d Files", n)
	}
}

// The client vanishes in the middle of a chunk, so nobody gets the answer.
func TestUploadContinuesAfterLostConnection(t *testing.T) {
	t.Parallel()
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(2 * chunkSize)
	half := strings.Repeat("!", chunkSize/2)
	for name, c := range map[string]struct {
		length int64
		reset  bool
	}{
		"closed":                 {chunkSize, false},
		"closed, unknown length": {-1, false},
		"reset":                  {chunkSize, true},
		"reset, unknown length":  {-1, true},
	} {
		id := d.startUpload(name, int64(len(content))).ID
		d.putChunk(id, 0, content[:chunkSize])

		conn := d.sendBroken(d.chunkPath(id, chunkSize, half), half, c.length)
		waitFor(t, "the half chunk to arrive", func() bool {
			info, err := os.Stat(filepath.Join(s.dataDir, "content", id))
			return err == nil && info.Size() == int64(chunkSize+len(half))
		})
		if c.reset {
			if err := conn.SetLinger(0); err != nil {
				t.Fatal(err)
			}
		}
		address := conn.LocalAddr().String()
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the server to be done with the request", func() bool {
			_, closed := s.closed.Load(address)
			return closed
		})

		if state := d.askUpload(id); state.status != http.StatusOK || state.Received != chunkSize || state.File != nil {
			t.Errorf("%s: %+v, want %d received", name, state, chunkSize)
			continue
		}
		d.expectContent(d.continueUpload(id, chunkSize, content), content)
	}
}

func TestUploadOfAnotherUser(t *testing.T) {
	s := startService(t)
	david, eve := signedInDevice(t, s.URL), s.secondUser(t)
	eve.claims = david.claims // she has seen them somewhere
	const content = "secret plans"
	id := david.startUpload("x", int64(len(content))).ID
	refused := func() {
		t.Helper()
		for _, state := range []uploadState{eve.putChunk(id, 0, "!"), eve.askUpload(id)} {
			if state.status != http.StatusNotFound || state.File != nil {
				t.Errorf("another User's Upload: %+v", state)
			}
		}
	}
	refused()
	state := david.continueUpload(id, 0, content)
	refused()

	eve.expectNoFiles()
	expectPage(t, eve.deleteFile(state.File.ID), http.StatusNotFound, "not-available")
	david.expectContent(state, content)
}

// The browser may lose its connection and try again before the server notices.
func TestNewerRequestTakesOverUpload(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := testContent(chunkSize)
	id := d.startUpload("x", chunkSize).ID

	conn := d.sendHalfChunk(id, chunkSize)
	waitFor(t, "the first request to write", func() bool {
		info, err := os.Stat(filepath.Join(s.dataDir, "content", id))
		return err == nil && info.Size() > 0
	})

	state := d.continueUpload(id, 0, content)
	io.WriteString(conn, strings.Repeat("!", chunkSize/2))
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if answer, _ := io.ReadAll(conn); strings.Contains(string(answer), "200 OK") {
		t.Errorf("both requests succeeded: %s", answer)
	}
	d.expectContent(state, content)
}

// A chunk may take its time, but not pause, whatever becomes of it.
func TestChunkThatPauses(t *testing.T) {
	const pause = 400 * time.Millisecond
	s := startServiceIn(t, t.TempDir(), "", 0, func(cfg *server.Config) {
		cfg.UploadPause, cfg.FormTimeout = pause, 200*time.Millisecond
	})
	d := signedInDevice(t, s.URL)
	content := testContent(2000)
	first, second := content[:1000], content[1000:]
	id := d.startUpload("x", 2000).ID
	d.putChunk(id, 0, first)
	send := func(path, length, part string) net.Conn {
		return d.begin(request{http.MethodPut, strings.TrimPrefix(path, "/api/v1/"), nil}, length, part)
	}

	good := d.chunkPath(id, 1000, second)
	for name, c := range map[string]struct {
		path, code string
		status     int
	}{
		"right":        {good, "chunk-incomplete", http.StatusBadRequest},
		"wrong offset": {d.chunkPath(id, 0, first), "wrong-offset", http.StatusConflict},
		"wrong claim":  {good + "x", "taken-over", http.StatusLocked},
		"no Upload":    {strings.Replace(good, id, "nothing", 1), "chunk-incomplete", http.StatusBadRequest},
		"no SHA-256":   {strings.Replace(good, "sha256=", "x=", 1), "bad-request", http.StatusBadRequest},
	} {
		expectEnd(t, name, send(c.path, "1000", second[:500]), c.status, c.code)
		expectEnd(t, name+", unknown length", send(c.path, "chunked", "3e8\r\n"+second[:500]), c.status, c.code)
		// Go gives another error if only the very end is missing.
		expectEnd(t, name+", without its end", send(c.path, "chunked", "3e8\r\n"+second+"\r\n0\r\n"), c.status, c.code)
	}
	if state := d.askUpload(id); state.Received != 1000 {
		t.Fatalf("what has arrived is not there: %+v", state)
	}

	// Slowly, and then the server takes longer than the pause. The connection stays.
	conn := send(good, "1000", second[:500])
	for i := 500; i < 1000; i += 100 {
		time.Sleep(pause / 3)
		if i == 900 {
			time.AfterFunc(2*pause, s.lockDatabase(t))
		}
		io.WriteString(conn, second[i:i+100])
	}
	answers := bufio.NewReader(conn)
	resp := must(http.ReadResponse(answers, nil))
	d.expectContent(readState(t, page{resp, string(must(io.ReadAll(resp.Body)))}), content)
	fmt.Fprint(conn, "GET /-/health HTTP/1.1\r\nHost: x\r\n\r\n")
	if next, err := http.ReadResponse(answers, nil); err != nil || next.StatusCode != http.StatusOK {
		t.Errorf("the next request on the connection: %v, %v", next, err)
	}
}

// sendHalfChunk starts to send the first chunk of an Upload, but not its rest.
func (d *device) sendHalfChunk(id string, size int) net.Conn {
	return d.sendHalfChunkAt(id, 0, size)
}

func (d *device) sendHalfChunkAt(id string, offset int64, size int) net.Conn {
	d.t.Helper()
	base := must(url.Parse(d.base))
	conn := must(net.Dial("tcp", base.Host))
	d.t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "PUT %s HTTP/1.1\r\nHost: x\r\nCookie: %s\r\nContent-Length: %d\r\n\r\n%s",
		d.chunkPath(id, offset, strings.Repeat("!", size)), d.http.Jar.Cookies(base)[0], size, strings.Repeat("!", size/2))
	return conn
}

// Of three requests, the first cannot end, so the second waits until the third
// supersedes it. It must be answered although its body never arrives. The chunk is
// small, because only then does Go want to read the rest of it before answering.
func TestSupersededRequestIsAnsweredAtOnce(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	whole := testContent(1000)
	id := d.startUpload("x", int64(len(whole))).ID

	// Opening a pipe for writing blocks until somebody reads from it.
	content := filepath.Join(s.dataDir, "content", id)
	if err := syscall.Mkfifo(content, 0o600); err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() {
		pipe := filepath.Join(t.TempDir(), "pipe")
		if err := os.Rename(content, pipe); err != nil {
			t.Error(err)
			return
		}
		must(os.OpenFile(pipe, os.O_RDONLY|syscall.O_NONBLOCK, 0)).Close()
	})
	defer release()

	// Whichever arrives second is the one to be superseded.
	answers := make(chan string, 3)
	for range 3 {
		conn := d.sendHalfChunk(id, len(whole))
		go func() {
			line, _ := bufio.NewReader(conn).ReadString('\n')
			answers <- line
		}()
	}
	select {
	case line := <-answers:
		if !strings.Contains(line, "409") {
			t.Errorf("the superseded request got %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Error("the superseded request got no answer")
	}
	release()
	d.expectContent(d.continueUpload(id, 0, whole), whole)
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	if !eventually(done) {
		t.Fatalf("waited too long for %s", what)
	}
}

// eventually can be used in any goroutine, unlike waitFor.
func eventually(done func() bool) bool {
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			return false
		}
	}
	return true
}

func TestUploadKeepsSignInAlive(t *testing.T) {
	const day = 24 * time.Hour
	s := startService(t)
	d := signedInDevice(t, s.URL)
	s.wait(20 * day)
	id := d.startUpload("x", 5).ID
	for offset := range int64(5) {
		s.wait(20 * day)
		if state := d.putChunk(id, offset, "x"); state.status != http.StatusOK {
			t.Fatalf("chunk %d: %+v", offset, state)
		}
	}
	expectSignedIn(t, d)
}

func TestUploadNeedsSignIn(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	id := d.startUpload("x", 1).ID
	expectDone(t, d.signOut())
	for _, state := range []uploadState{d.startUpload("x", 1), d.putChunk(id, 0, "x")} {
		if state.status != http.StatusUnauthorized || !strings.Contains(state.Error, "sign in again") {
			t.Errorf("got %+v", state)
		}
	}
}

func TestFailedUploadLeavesNoFile(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	id := d.startUpload("x", 5).ID
	s.damage(t, "CREATE TRIGGER fail BEFORE INSERT ON files BEGIN SELECT raise(ABORT, 'disk full'); END")
	if state := d.putChunk(id, 0, "hello"); state.status != http.StatusInternalServerError || state.File != nil {
		t.Errorf("got %+v", state)
	}
	d.expectNoFiles()
	s.damage(t, "DROP TRIGGER fail")
	d.expectContent(d.continueUpload(id, 0, "hello"), "hello")
}
