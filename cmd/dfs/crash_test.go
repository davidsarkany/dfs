package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// startProcess runs the server as a process of its own, so it can be killed.
func startProcess(t *testing.T, dataDir string, settings ...string) (base string, kill func()) {
	t.Helper()
	cmd := exec.Command(must(os.Executable()))
	cmd.Env = append(os.Environ(), "DFS_TEST_RUN_PROGRAM=1", "DFS_DATA_DIR="+dataDir,
		"DFS_LISTEN=127.0.0.1:0", "DFS_BASE_URL=http://localhost", "DFS_MIN_FREE_SPACE=1MB")
	cmd.Env = append(cmd.Env, settings...)
	log := must(cmd.StdoutPipe())
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	kill = sync.OnceFunc(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	t.Cleanup(kill)
	lines := bufio.NewReader(log)
	for {
		line, err := lines.ReadString('\n')
		if address := regexp.MustCompile(`server started.* address=(\S+)`).FindStringSubmatch(line); address != nil {
			go io.Copy(io.Discard, lines)
			return "http://" + address[1], kill
		}
		if err != nil {
			t.Fatalf("the server did not start: %v", err)
		}
	}
}

// readerWithHook calls half once, after half of the content has been read.
type readerWithHook struct {
	*strings.Reader
	half func()
}

func (r *readerWithHook) Read(p []byte) (int, error) {
	if r.half != nil && r.Len() <= int(r.Size()/2) {
		r.half()
		r.half = nil
	}
	return r.Reader.Read(p[:min(len(p), 32<<10)])
}

// Kills the server during an Upload, first in the middle of a chunk and then at
// random moments. Everything it has confirmed must still be there, and the
// Upload must go on to a whole File.
func TestUploadSurvivesKilledServer(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	content := testContent(maxFileSize)
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	cookies := d.http.Jar.Cookies(must(url.Parse(base)))
	id := d.startUpload("x", maxFileSize).ID
	claims, user := d.claims, d.user

	var confirmed int64
	var last uploadState
	kills := 0
	halfOnDisk := make(chan bool, 1)
	for last.File == nil {
		if kills > 0 && kills < 6 {
			time.AfterFunc(rand.N(20*time.Millisecond), kill)
		}
		for last.File == nil {
			end := min(confirmed+chunkSize, maxFileSize)
			chunk := &readerWithHook{Reader: strings.NewReader(content[confirmed:end])}
			if kills == 0 && confirmed == 2*chunkSize {
				offset := confirmed
				chunk.half = func() {
					// This runs in a goroutine of the HTTP client, which must not
					// end the test. The kill ends the request in any case.
					halfOnDisk <- eventually(func() bool {
						info, err := os.Stat(filepath.Join(dir, "content", id))
						return err == nil && info.Size() > offset
					})
					kill()
				}
			}
			req := must(http.NewRequest(http.MethodPut, base+d.chunkPath(id, confirmed, content[confirmed:end]), chunk))
			req.ContentLength = end - confirmed
			resp, err := d.http.Do(req)
			if err != nil {
				break // killed
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				break
			}
			state := readState(t, page{resp, string(body)})
			// The chunk before may have been saved without its confirmation.
			lostAnswer := state.status == http.StatusConflict && state.Received == end
			if !lostAnswer && (state.status != http.StatusOK || state.Received != end) {
				t.Fatalf("after %d kills, chunk at %d: %+v", kills, confirmed, state)
			}
			confirmed, last = state.Received, state
		}
		if last.File != nil {
			break
		}
		if kills == 0 {
			select {
			case ok := <-halfOnDisk:
				if !ok {
					t.Fatal("waited too long for half a chunk on disk")
				}
			default:
				t.Fatal("a request failed before the server was killed")
			}
		}
		kill()
		kills++
		base, kill = startProcess(t, dir)
		d = newDevice(t, base)
		d.http.Jar.SetCookies(must(url.Parse(base)), cookies)
		d.claims, d.user = claims, user
		if confirmed < maxFileSize-chunkSize {
			d.expectNoFiles()
		}
	}
	if kills == 0 {
		t.Error("the server was never killed during the Upload")
	}
	t.Logf("%d kills", kills)
	kill()

	base, _ = startProcess(t, dir)
	d = newDevice(t, base)
	d.expectContent(last, content)
	expectHash(t, dir, last, content)
}

// The server can be killed after a File is deleted and before its content is.
func TestDeletionSurvivesKilledServer(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	kept := d.upload("kept", "kept")
	present, gone := d.upload("present", "present"), d.upload("gone", "gone")

	// A directory in place of the content makes its removal fail.
	aside := t.TempDir()
	for _, state := range []uploadState{present, gone} {
		content := filepath.Join(dir, "content", state.ID)
		if err := os.Rename(content, filepath.Join(aside, state.ID)); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(content, "x"), 0o700); err != nil {
			t.Fatal(err)
		}
		expectDone(t, d.deleteFile(state.File.ID))
		if _, err := os.Stat(content); err != nil {
			t.Fatalf("the removal has not failed: %v", err)
		}
	}
	kill()
	for _, state := range []uploadState{present, gone} {
		if err := os.RemoveAll(filepath.Join(dir, "content", state.ID)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Rename(filepath.Join(aside, present.ID), filepath.Join(dir, "content", present.ID)); err != nil {
		t.Fatal(err)
	}

	base, _ = startProcess(t, dir)
	d = newDevice(t, base)
	for _, state := range []uploadState{present, gone} {
		expectPage(t, d.get(path(t, state.File.DirectLink)), http.StatusNotFound, "Not available")
	}
	d.expectContent(kept, "kept")
	if entries := must(os.ReadDir(filepath.Join(dir, "content"))); len(entries) != 1 || entries[0].Name() != kept.ID {
		t.Errorf("on disk: %v", entries)
	}
}

// Two servers would not know of each other's requests.
func TestOnlyOneServerPerDataDirectory(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	second := exec.CommandContext(ctx, must(os.Executable()))
	second.Env = append(os.Environ(), "DFS_TEST_RUN_PROGRAM=1", "DFS_DATA_DIR="+dir,
		"DFS_LISTEN=127.0.0.1:0", "DFS_BASE_URL=http://localhost", "GORACE=atexit_sleep_ms=0")
	output, err := second.CombinedOutput()
	if ctx.Err() != nil || err == nil || !strings.Contains(string(output), "another server is using") {
		t.Errorf("the second server: %v\n%s", err, output)
	}

	// The commands are not servers.
	if _, stderr, err := command(dir, "another long password", "reset-password", adminName); err != nil {
		t.Errorf("reset-password: %s", stderr)
	}
	expectDone(t, newDevice(t, base).signIn(adminName, "another long password"))

	// Nothing of a killed server is in the way of the next one.
	kill()
	startProcess(t, dir)
}

// The server can be killed after an Upload is discarded and before its content
// is, or at any other moment. Afterwards there is all of the Upload or nothing.
func TestDiscardSurvivesKilledServer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	base, kill := startProcess(t, dir)
	d := signedInDevice(t, base)
	cookies := d.http.Jar.Cookies(must(url.Parse(base)))
	restart := func() {
		kill()
		base, kill = startProcess(t, dir)
		claims, user := d.claims, d.user
		d = newDevice(t, base)
		d.http.Jar.SetCookies(must(url.Parse(base)), cookies)
		d.claims, d.user = claims, user
	}
	expectNothing := func(id string) {
		t.Helper()
		if entries := must(os.ReadDir(filepath.Join(dir, "content"))); len(entries) != 0 {
			t.Errorf("on disk: %v", entries)
		}
		if state := d.askUpload(id); state.status != http.StatusNotFound {
			t.Errorf("the Upload is still there: %+v", state)
		}
		if list := d.unfinished(); list != "" {
			t.Errorf("its space is still reserved: %s", list)
		}
	}

	// A directory in place of the content makes its removal fail.
	id := d.startHalf(dir, "x")
	content, aside := filepath.Join(dir, "content", id), filepath.Join(t.TempDir(), id)
	if err := errors.Join(os.Rename(content, aside), os.MkdirAll(filepath.Join(content, "x"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if state := d.discard(id); !state.Discarded {
		t.Fatalf("got %+v", state)
	}
	kill()
	if err := errors.Join(os.RemoveAll(content), os.Rename(aside, content)); err != nil {
		t.Fatal(err)
	}
	restart()
	expectNothing(id)

	for range 5 {
		id := d.startHalf(dir, "x")
		req := must(http.NewRequest(http.MethodDelete, base+"/api/v1/uploads/"+id+"?user="+d.userID(), nil))
		time.AfterFunc(rand.N(5*time.Millisecond), kill)
		confirmed := false
		if resp, err := d.http.Do(req); err == nil {
			confirmed = resp.StatusCode == http.StatusOK
			resp.Body.Close()
		}
		restart()
		if !confirmed && d.askUpload(id).status == http.StatusOK {
			d.expectHalf(dir, id) // it was killed before the discard counted
			d.discard(id)
		}
		expectNothing(id)
	}
}
