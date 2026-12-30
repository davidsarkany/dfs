// The client of the acceptance test: it uploads and downloads one large file through Nginx,
// interrupts both on purpose, and measures the memory of the server. scripts/acceptance.sh
// starts it, see "Acceptance test" in CONTRIBUTING.md.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	maxMemory = 100_000_000 // bytes

	// If nothing moves for so long, the test fails.
	maxPause = 5 * time.Minute

	// So many chunks at the end of a Download are left alone: the server can have sent them
	// already while they are still on their way.
	downloadTail = 4
)

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "certificate":
		err = makeCertificate()
	case len(os.Args) == 2 && os.Args[1] == "run":
		err = run(os.Getenv("SEED"), os.Getenv("SIZE"), os.Getenv("PASSWORD"))
	default:
		err = errors.New("use scripts/acceptance.sh")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

type test struct {
	content   content
	seed      string
	chunkSize int64

	relay     *relay
	user      *http.Client // with the cookie of the sign-in
	recipient *http.Client // without
	key       string       // the API Key

	server process // the one that is running
	peaks  []int64 // of the server processes that have ended
}

func run(seed, sizeText, password string) (err error) {
	size, err := strconv.ParseInt(sizeText, 10, 64)
	if err != nil {
		return err
	}
	t := &test{content: newContent(seed, size), seed: seed}
	if t.relay, err = startRelay(host + ":443"); err != nil {
		return err
	}
	if t.user, t.recipient, err = newClients(t.relay.address()); err != nil {
		return err
	}
	if t.server, err = findServer(); err != nil {
		return err
	}
	// Also after an error, say what is known about the memory.
	defer func() { err = errors.Join(err, t.reportMemory()) }()
	if err := t.signIn(password); err != nil {
		return fmt.Errorf("sign in: %w", err)
	}

	expected := make(chan [sha256.Size]byte, 1)
	go func() { expected <- t.content.sha256() }()

	start := time.Now()
	file, err := t.upload()
	if err != nil {
		return fmt.Errorf("upload: %w", err)
	}
	report("upload", size, time.Since(start))

	start = time.Now()
	actual, err := t.download(file)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	report("download", size, time.Since(start))

	if want := <-expected; actual != want {
		return fmt.Errorf("the SHA-256 of the download is %x, but that of the content is %x", actual, want)
	}
	fmt.Printf("SHA-256: %x, as expected\n", actual)
	return nil
}

func report(direction string, size int64, duration time.Duration) {
	fmt.Printf("Duration of the %s: %s, %.0f MB/s\n", direction, duration.Round(100*time.Millisecond),
		float64(size)/(1<<20)/duration.Seconds())
}

// reportMemory fails if any server process has used too much, or if one is not known.
func (t *test) reportMemory() error {
	// The last process is stopped like the others before their end, so this is its peak too. It
	// stays stopped until everything is removed.
	err := t.server.stop()
	if err == nil {
		var peak int64
		if peak, err = t.server.peakMemory(); err == nil {
			t.peaks = append(t.peaks, peak)
		}
	}
	highest := int64(0)
	for i, peak := range t.peaks {
		fmt.Printf("Peak memory of server process %d: %s bytes\n", i+1, group(peak))
		highest = max(highest, peak)
	}
	if err != nil {
		return fmt.Errorf("the memory of the last server process is not known: %w", err)
	}
	fmt.Printf("Peak memory in total: %s of %s bytes\n", group(highest), group(maxMemory))
	if highest > maxMemory {
		return errors.New("the server has used too much memory")
	}
	return nil
}

// group writes a number like 1,234,567.
func group(n int64) string {
	if n < 1000 {
		return strconv.FormatInt(n, 10)
	}
	return fmt.Sprintf("%s,%03d", group(n/1000), n%1000)
}

func newClients(relay string) (user, recipient *http.Client, err error) {
	certificate, err := os.ReadFile(certificatePath)
	if err != nil {
		return nil, nil, err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(certificate) {
		return nil, nil, errors.New("the certificate cannot be read")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, nil, err
	}
	transport := &http.Transport{
		// Whatever the address is, there is only one way.
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, network, relay)
		},
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}
	return &http.Client{Transport: transport, Jar: jar}, &http.Client{Transport: transport}, nil
}

// ask sends a small request to an endpoint, with JSON or without, and reads the answer.
func (t *test) ask(method, path string, given, answer any) error {
	var body io.Reader
	if given != nil {
		text, err := json.Marshal(given)
		if err != nil {
			return err
		}
		body = bytes.NewReader(text)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+host+"/api/v1/"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if t.key != "" {
		req.Header.Set("Authorization", "Bearer "+t.key)
	}
	resp, err := t.user.Do(req)
	if err != nil {
		return err
	}
	return readAnswer(resp, answer)
}

func readAnswer(resp *http.Response, answer any) error {
	defer resp.Body.Close()
	text, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: %s", resp.Status, text)
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(text, answer)
}

func (t *test) signIn(password string) error {
	if err := t.ask("POST", "session", map[string]string{"username": "acceptance", "password": password}, nil); err != nil {
		return err
	}
	var session struct {
		User    struct{ ID int64 }
		Warning string
	}
	if err := t.ask("GET", "session", nil, &session); err != nil {
		return err
	}
	if session.Warning != "" {
		return fmt.Errorf("the server does not trust Nginx: %s", session.Warning)
	}
	var key struct{ Key string }
	if err := t.ask("POST", fmt.Sprintf("keys?user=%d", session.User.ID), map[string]string{"name": "acceptance"}, &key); err != nil {
		return err
	}
	if key.Key == "" {
		return errors.New("there is no API Key")
	}
	t.key = key.Key
	var allowance struct {
		ChunkSize int64 `json:"chunk_size"`
	}
	if err := t.ask("GET", "allowance", nil, &allowance); err != nil {
		return err
	}
	if allowance.ChunkSize <= 0 {
		return errors.New("the server does not say how large a chunk is")
	}
	t.chunkSize = allowance.ChunkSize
	return nil
}

type file struct {
	ID             string
	Size           int64
	DirectLink     string `json:"direct_link"`
	Downloads      int64
	ContentMissing bool `json:"content_missing"`
}

type uploadState struct {
	ID       string
	Claim    string
	Received int64
	File     *file
}

func (t *test) upload() (file, error) {
	planned, err := plan(t.seed, "upload", t.content.size, t.chunkSize, 1)
	if err != nil {
		return file{}, err
	}
	var state uploadState
	if err := t.ask("POST", "uploads", map[string]any{"name": "acceptance.bin", "size": t.content.size,
		"modified": 0, "attempt": "acceptance"}, &state); err != nil {
		return file{}, err
	}
	id, claim := state.ID, state.Claim
	if state.Received != 0 {
		return file{}, fmt.Errorf("a new Upload already has %d bytes", state.Received)
	}
	buffer := make([]byte, t.chunkSize)
	number := 0
	for confirmed := int64(0); confirmed < t.content.size; {
		chunk := buffer[:min(t.chunkSize, t.content.size-confirmed)]
		t.content.fill(chunk, confirmed)
		end := confirmed + int64(len(chunk))
		body := &pausingReader{data: chunk}
		var done chan error
		if len(planned) > 0 && planned[0].at < end {
			next := planned[0]
			planned = planned[1:]
			number++
			done = make(chan error, 1)
			body.pauseAt = int(next.at - confirmed)
			body.pause = func() {
				done <- t.interrupt(next, fmt.Sprintf("Upload, interruption %d", number), func(size, _ int64) (string, error) {
					if size <= confirmed || size >= end {
						return "", fmt.Errorf("the server has written %d bytes, so it is not in the chunk from %d to %d", size, confirmed, end)
					}
					return "at " + group(size), nil
				})
			}
		}
		state, err := t.putChunk(id, claim, confirmed, chunk, body)
		if done == nil {
			if err != nil {
				return file{}, fmt.Errorf("chunk at %d: %w", confirmed, err)
			}
			if state.Received != end {
				return file{}, fmt.Errorf("chunk at %d: the server says %d instead of %d", confirmed, state.Received, end)
			}
			confirmed = end
			if confirmed == t.content.size {
				if state.File == nil || state.File.Size != t.content.size {
					return file{}, fmt.Errorf("the Upload is complete, but there is no such File: %+v", state.File)
				}
				if len(planned) > 0 {
					return file{}, fmt.Errorf("%d planned interruptions have not happened", len(planned))
				}
				return *state.File, nil
			}
			continue
		}

		if err := waitFor(done); err != nil {
			return file{}, err
		}
		if err == nil {
			return file{}, fmt.Errorf("the chunk at %d has succeeded in spite of the interruption", confirmed)
		}
		if err := t.waitUntilHealthy(); err != nil {
			return file{}, err
		}
		if err := t.ask("GET", "uploads/"+id, nil, &state); err != nil {
			return file{}, fmt.Errorf("after an interruption: %w", err)
		}
		// Not less, because that was confirmed, and not more, because the chunk was not complete.
		if state.Received != confirmed {
			return file{}, fmt.Errorf("the server had confirmed %d bytes, but after the interruption it has %d", confirmed, state.Received)
		}
		fmt.Printf("  confirmed before: %s; kept: %s; the upload goes on from there\n", group(confirmed), group(state.Received))
	}
	return file{}, errors.New("there is nothing to upload")
}

func (t *test) putChunk(id, claim string, offset int64, chunk []byte, body *pausingReader) (state uploadState, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), maxPause)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, fmt.Sprintf("https://%s/api/v1/uploads/%s?offset=%d&sha256=%x&claim=%s",
		host, id, offset, sha256.Sum256(chunk), claim), body)
	if err != nil {
		return state, err
	}
	req.ContentLength = int64(len(chunk))
	req.Header.Set("Authorization", "Bearer "+t.key)
	resp, err := t.user.Do(req)
	if err != nil {
		return state, err
	}
	return state, readAnswer(resp, &state)
}

// pausingReader calls pause once, when so much of the data has been read. Until that returns,
// the request cannot be completed.
type pausingReader struct {
	data    []byte
	read    int
	pauseAt int
	pause   func()
}

func (r *pausingReader) Read(p []byte) (int, error) {
	rest := r.data[r.read:]
	if r.pause != nil {
		if r.read == r.pauseAt {
			r.pause()
			r.pause = nil
		} else {
			rest = r.data[r.read:r.pauseAt]
		}
	}
	if len(rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p, rest)
	r.read += n
	return n, nil
}

func waitFor(done chan error) error {
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Minute):
		return errors.New("a planned interruption has not happened")
	}
}

func (t *test) download(f file) (sum [sha256.Size]byte, err error) {
	planned, err := plan(t.seed, "download", t.content.size, t.chunkSize, downloadTail)
	if err != nil {
		return sum, err
	}
	h := sha256.New()
	received, etag, number := int64(0), "", 0
	for received < t.content.size {
		var next *interruption
		if len(planned) > 0 {
			next, planned = &planned[0], planned[1:]
			number++
		}
		start := received
		// The part that is asked for must be on its way. What proves it: the server has the content
		// open, which it closes as soon as it has sent everything, while the client is here in the
		// middle of it. And afterwards, the transfer must really break, see below.
		//
		// The position can be outdated, see openContent, but it is never too high. So if it is beyond
		// the start, the server has really begun with this part. How far it is by now is only known
		// while it is stopped, so right before a kill.
		isRunning := func(_, position int64) (string, error) {
			if position <= start || position >= t.content.size {
				return "", fmt.Errorf("the position of the server is %d, so it is not sending the part from %d", position, start)
			}
			if !next.isKill {
				return "still sending", nil
			}
			return "at " + group(position), nil
		}
		// A part never goes beyond the planned position, so that is where the transfer is interrupted.
		pauseAt := t.content.size
		if next != nil {
			pauseAt = next.at
		}
		// What was already on its way still arrives after that. It counts too, but only until
		// shortly before the next interruption, so that this one has its planned position as well.
		keepUntil := t.content.size
		if len(planned) > 0 {
			keepUntil = planned[0].at - t.chunkSize/10
		}
		isInterrupted := false
		err := t.get(f.DirectLink, start, pauseAt, &etag, func(part []byte) error {
			if isInterrupted {
				part = part[:min(int64(len(part)), keepUntil-received)]
			}
			h.Write(part)
			received += int64(len(part))
			if next == nil || isInterrupted || received < next.at {
				return nil
			}
			if received != next.at {
				return fmt.Errorf("the interruption planned at %d would be at %d", next.at, received)
			}
			isInterrupted = true
			return t.interrupt(*next, fmt.Sprintf("Download, interruption %d", number), isRunning)
		})
		var broken *brokenError
		if next == nil {
			if err != nil {
				return sum, err
			}
			continue
		} else if err != nil && !errors.As(err, &broken) {
			return sum, err
		} else if !isInterrupted {
			return sum, fmt.Errorf("a planned interruption at %d has not happened: %w", next.at, err)
		} else if err == nil {
			return sum, errors.New("the download has succeeded in spite of the interruption")
		}
		if err := t.waitUntilHealthy(); err != nil {
			return sum, err
		}
		kept, err := t.askFile(f.ID)
		if err != nil {
			return sum, fmt.Errorf("after an interruption: %w", err)
		}
		fmt.Printf("  arrived in the end: %s; the server still has the File with %s bytes; the download goes on from there\n",
			group(received), group(kept.Size))
	}
	if received != t.content.size {
		return sum, fmt.Errorf("%d bytes have arrived instead of %d", received, t.content.size)
	}
	if len(planned) > 0 {
		return sum, fmt.Errorf("%d planned interruptions have not happened", len(planned))
	}
	if _, err := t.askFile(f.ID); err != nil {
		return sum, err
	}
	return [sha256.Size]byte(h.Sum(nil)), nil
}

// askFile asks for the File during or after its Download. That counts once, however often it was
// interrupted.
func (t *test) askFile(id string) (f file, err error) {
	if err := t.ask("GET", "files/"+id, nil, &f); err != nil {
		return f, err
	}
	if f.Size != t.content.size || f.ContentMissing || f.Downloads != 1 {
		return f, fmt.Errorf("the File is not as it was, or its Download has not counted once: %+v", f)
	}
	return f, nil
}

// brokenError means that content was arriving, but has ended too early.
type brokenError struct{ err error }

func (e *brokenError) Error() string { return "the download was broken off: " + e.err.Error() }

// get downloads the content from an offset to the end and passes on what arrives, in parts of
// which one ends at pauseAt. If the offset is not 0, it continues with Range, and with If-Range for
// the case that the File has changed.
func (t *test) get(link string, offset, pauseAt int64, etag *string, arrived func([]byte) error) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pause := time.AfterFunc(maxPause, cancel)
	defer pause.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return err
	}
	status := http.StatusOK
	if offset > 0 {
		status = http.StatusPartialContent
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		req.Header.Set("If-Range", *etag)
	}
	resp, err := t.recipient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != status || resp.ContentLength != t.content.size-offset {
		return fmt.Errorf("from %d: %s with %d bytes", offset, resp.Status, resp.ContentLength)
	}
	if offset == 0 {
		*etag = resp.Header.Get("ETag")
		if *etag == "" || strings.HasPrefix(*etag, "W/") {
			return fmt.Errorf("the ETag %q cannot be used to continue", *etag)
		}
	} else if want := fmt.Sprintf("bytes %d-%d/%d", offset, t.content.size-1, t.content.size); resp.Header.Get("Content-Range") != want {
		return fmt.Errorf("the server sends %q instead of %q", resp.Header.Get("Content-Range"), want)
	} else if resp.Header.Get("ETag") != *etag {
		return fmt.Errorf("the ETag was %s and is now %s", *etag, resp.Header.Get("ETag"))
	}
	buffer := make([]byte, 256<<10)
	for position := offset; ; {
		part := buffer
		if position < pauseAt {
			part = buffer[:min(int64(len(buffer)), pauseAt-position)]
		}
		n, err := resp.Body.Read(part)
		position += int64(n)
		pause.Reset(maxPause)
		if n > 0 {
			if err := arrived(part[:n]); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		} else if ctx.Err() != nil {
			return fmt.Errorf("nothing has arrived for %s", maxPause)
		} else if err != nil {
			return &brokenError{err}
		}
	}
}

// interrupt cuts the connection or kills the server, once it is certain that this hits a running
// transfer. The function where gets the size of the content that the server has open and its
// position in it, see openContent. It says for the output where the server is, or fails if the
// transfer is not running.
//
// The caller holds the transfer at its side meanwhile, so it cannot come to its end.
func (t *test) interrupt(i interruption, name string, where func(size, position int64) (string, error)) error {
	name += fmt.Sprintf(" at %s", group(i.at))
	var reached string
	look := func() (err error) {
		size, position, err := t.server.openContent()
		if err == nil {
			reached, err = where(size, position)
		}
		return err
	}
	if !t.server.isRunning() {
		return fmt.Errorf("%s: the server process has ended by itself", name)
	}
	if err := eventually(name+" hits no running transfer", look); err != nil {
		return err
	}
	if !i.isKill {
		if n := t.relay.cut(); n == 0 {
			return fmt.Errorf("%s: there was no connection to cut", name)
		}
		fmt.Printf("%s: connection cut, the server was %s\n", name, reached)
		return nil
	}

	// While it is stopped, neither the transfer nor the memory changes any more. So this is
	// the peak until its very end.
	if err := t.server.stop(); err != nil {
		return err
	}
	if err := look(); err != nil {
		return fmt.Errorf("%s hits no running transfer: %w", name, err)
	}
	peak, err := t.server.peakMemory()
	if err != nil {
		return err
	}
	killed := t.server
	if err := killed.kill(); err != nil {
		return err
	}
	t.peaks = append(t.peaks, peak)
	if err := eventually("the server does not start again", func() error {
		next, err := findServer()
		if err == nil {
			t.server = next
		}
		return err
	}); err != nil {
		return err
	}
	fmt.Printf("%s: server killed, it was %s, with a peak memory of %s bytes\n", name, reached, group(peak))
	return nil
}

// waitUntilHealthy waits until the server answers through Nginx.
func (t *test) waitUntilHealthy() error {
	return eventually("the server is not healthy", func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/-/health", nil)
		if err != nil {
			return err
		}
		resp, err := t.recipient.Do(req)
		if err != nil {
			return err
		}
		return readAnswer(resp, nil)
	})
}
