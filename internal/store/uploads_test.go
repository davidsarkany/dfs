package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func sumOf(content string) []byte {
	sum := sha256.Sum256([]byte(content))
	return sum[:]
}

func atNoon() time.Time { return noon }

func testFileID() string { return "file" }

// startTestUpload creates the User eve and starts an Upload for them.
func (s *Store) startTestUpload(t *testing.T, size int64) (eve User, u Upload) {
	t.Helper()
	eve = s.addTestUser(t, "eve", false, UserLimits{})
	u, _, err := s.StartUpload(t.Context(), eve, SourceFile{Name: "x", Size: size}, UploadChoice{}, "", "", Capacity{MaxFileSize: 1000}, func() time.Time { return noon.Add(-time.Hour) })
	if err != nil {
		t.Fatal(err)
	}
	return eve, u
}

func (s *Store) expectUnchanged(t *testing.T, eve User, u Upload) {
	t.Helper()
	got, err := s.Upload(t.Context(), eve, u.ID)
	if err != nil || got.Received != u.Received || !got.LastChunkAt.Equal(u.LastChunkAt) || !bytes.Equal(got.hashState, u.hashState) {
		t.Errorf("the Upload has become %+v, %v", got, err)
	}
	if _, err := s.FileOfUpload(t.Context(), eve, u.ID); err != ErrNotFound {
		t.Errorf("there is a File: %v", err)
	}
}

// expectContent checks what is on disk. The SHA-256 is no proof of that, because it is computed
// while the content arrives.
func (s *Store) expectContent(t *testing.T, want string) {
	t.Helper()
	content := must(s.OpenContent(must(s.File(t.Context(), testFileID()))))
	defer content.Close()
	if got := string(must(io.ReadAll(content))); got != want {
		t.Errorf("the content is %q, want %q", got, want)
	}
}

func TestReceiveChunk(t *testing.T) {
	s := testStore(t)
	eve, u := s.startTestUpload(t, 7)
	for _, c := range []struct {
		content  string
		received int64
	}{{"con", 3}, {"", 3}, {"te", 5}} {
		next, file, err := s.ReceiveChunk(t.Context(), u, Chunk{Content: strings.NewReader(c.content), SHA256: sumOf(c.content)}, testFileID, atNoon)
		if err != nil || file != nil || next.Received != c.received || !next.LastChunkAt.Equal(noon) {
			t.Fatalf("%q: %+v, %v, %v", c.content, next, file, err)
		}
		s.expectUnchanged(t, eve, next) // what is returned is what is recorded
		u = next
	}
	next, file, err := s.ReceiveChunk(t.Context(), u, Chunk{strings.NewReader("nt"), sumOf("nt"), sumOf("content")}, testFileID, atNoon)
	if err != nil || file == nil || next.Received != 7 {
		t.Fatalf("the last chunk: %+v, %v, %v", next, file, err)
	}
	if file.ID != "file" || file.UploadID != u.ID || file.Size != 7 || !bytes.Equal(file.SHA256, sumOf("content")) || !file.UploadedAt.Equal(noon) {
		t.Errorf("the File is %+v", file)
	}
	if _, err := s.Upload(t.Context(), eve, u.ID); err != ErrNotFound {
		t.Errorf("the Upload is still there: %v", err)
	}
	s.expectContent(t, "content")
}

func TestReceiveEmptyFile(t *testing.T) {
	s := testStore(t)
	_, u := s.startTestUpload(t, 0)
	_, file, err := s.ReceiveChunk(t.Context(), u, Chunk{strings.NewReader(""), sumOf(""), sumOf("")}, testFileID, atNoon)
	if err != nil || file == nil || file.Size != 0 || !bytes.Equal(file.SHA256, sumOf("")) {
		t.Errorf("got %+v, %v", file, err)
	}
}

// What has failed must not count, and the next chunk goes where it should have gone.
func TestChunkThatFails(t *testing.T) {
	gone := errors.New("the sender is gone")
	for name, c := range map[string]struct {
		chunk Chunk
		want  error
	}{
		"corrupt":                       {Chunk{Content: strings.NewReader("TE"), SHA256: sumOf("te")}, ErrCorrupt},
		"corrupt, and the last":         {Chunk{Content: strings.NewReader("TENT"), SHA256: sumOf("tent")}, ErrCorrupt},
		"the whole content is another":  {Chunk{strings.NewReader("TENT"), sumOf("TENT"), sumOf("content")}, ErrCorrupt},
		"not all of it arrives":         {Chunk{Content: io.MultiReader(strings.NewReader("TE"), iotest.ErrReader(gone)), SHA256: sumOf("TE")}, gone},
		"an error right after the last": {Chunk{Content: io.MultiReader(strings.NewReader("TENT"), iotest.ErrReader(gone))}, gone},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			eve, u := s.startTestUpload(t, 7)
			u, _, err := s.ReceiveChunk(t.Context(), u, Chunk{Content: strings.NewReader("con")}, testFileID, atNoon)
			if err != nil {
				t.Fatal(err)
			}
			next, file, err := s.ReceiveChunk(t.Context(), u, c.chunk, testFileID, func() time.Time { return noon.Add(time.Hour) })
			if !errors.Is(err, c.want) || file != nil || next.Received != 3 {
				t.Errorf("got %+v, %v, %v", next, file, err)
			}
			s.expectUnchanged(t, eve, u)
			if _, file, err = s.ReceiveChunk(t.Context(), u, Chunk{Content: strings.NewReader("tent"), WholeSHA256: sumOf("content")}, testFileID, atNoon); err != nil || file == nil {
				t.Fatalf("the next chunk: %v, %v", file, err)
			}
			s.expectContent(t, "content")
		})
	}
}

// Only a sender that misses the answer would send the chunk again.
func TestChunkCountsWhenItsSenderIsGone(t *testing.T) {
	for name, size := range map[string]int64{"a chunk": 7, "the last chunk": 3} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			_, u := s.startTestUpload(t, size)
			ctx, cancel := context.WithCancel(t.Context())
			next, file, err := s.ReceiveChunk(ctx, u, Chunk{Content: io.MultiReader(strings.NewReader("con"), cancelAtEnd(cancel))}, testFileID, atNoon)
			if err != nil || next.Received != 3 || (file != nil) != (size == 3) {
				t.Errorf("got %+v, %v, %v", next, file, err)
			}
		})
	}
}

type cancelAtEnd context.CancelFunc

func (cancel cancelAtEnd) Read([]byte) (int, error) {
	cancel()
	return 0, io.EOF
}

// While a chunk arrives, much can happen to its Upload.
func TestUploadChangesWhileAChunkArrives(t *testing.T) {
	for name, statement := range map[string]string{
		"somebody else has claimed it": "UPDATE uploads SET claim = 'other'",
		"another chunk was faster":     "UPDATE uploads SET received = 1",
		"its User has been disabled":   "UPDATE users SET is_disabled = 1",
		"it is gone":                   "DELETE FROM uploads",
	} {
		for part, content := range map[string]string{"a chunk": "con", "the last chunk": "content"} {
			t.Run(name+"/"+part, func(t *testing.T) {
				s := testStore(t)
				_, u := s.startTestUpload(t, 7)
				change := cancelAtEnd(func() {
					if _, err := s.db.Exec(statement); err != nil {
						t.Error(err)
					}
				})
				next, file, err := s.ReceiveChunk(t.Context(), u, Chunk{Content: io.MultiReader(strings.NewReader(content), change)}, testFileID, atNoon)
				if err != ErrNotFound || file != nil || next.Received != 0 {
					t.Errorf("got %+v, %v, %v", next, file, err)
				}
				if _, err := s.File(t.Context(), "file"); err != ErrNotFound {
					t.Errorf("there is a File: %v", err)
				}
			})
		}
	}
}

func TestChunkWithoutWhatCameBefore(t *testing.T) {
	for name, damage := range map[string]func(path string) error{
		"no content": os.Remove,
		"not all":    func(path string) error { return os.Truncate(path, 2) },
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			eve, u := s.startTestUpload(t, 7)
			u, _, err := s.ReceiveChunk(t.Context(), u, Chunk{Content: strings.NewReader("con")}, testFileID, atNoon)
			if err != nil {
				t.Fatal(err)
			}
			if err := damage(s.contentPath(u.ID)); err != nil {
				t.Fatal(err)
			}
			if _, file, err := s.ReceiveChunk(t.Context(), u, Chunk{Content: strings.NewReader("tent")}, testFileID, atNoon); !errors.Is(err, ErrContentMissing) || file != nil {
				t.Errorf("got %v, %v", file, err)
			}
			s.expectUnchanged(t, eve, u)
		})
	}
}

// Nobody would ever remove the content of an Upload that is gone already.
func TestChunkOfDeletedUploadLeavesNothing(t *testing.T) {
	s := testStore(t)
	_, u := s.startTestUpload(t, 7)
	if _, err := s.db.Exec("DELETE FROM uploads"); err != nil {
		t.Fatal(err)
	}
	if _, file, err := s.ReceiveChunk(t.Context(), u, Chunk{Content: strings.NewReader("con")}, testFileID, atNoon); err != ErrNotFound || file != nil {
		t.Errorf("got %v, %v", file, err)
	}
	if left := must(os.ReadDir(s.contentDir)); len(left) > 0 {
		t.Errorf("left on disk: %v", left)
	}
}
