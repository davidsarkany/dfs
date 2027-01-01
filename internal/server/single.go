package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/store"
)

// passwordHeader has the Download Password for the File. It is not in the query, because
// addresses get into the logs of proxies.
const passwordHeader = "Download-Password"

// recordEvery is how much of a single request may arrive before it is recorded. Until then, it
// counts twice for the space on the disk, see availableSpace in the store.
const recordEvery = 16 << 20

// The reasons why a single request does not become a File, besides those of the store.
var (
	errIncomplete  = errors.New("the content has not arrived completely")
	errWrongSHA256 = errors.New("the content does not have the SHA-256 that was announced")
)

// uploadSingle turns the body of one request into a File, completely or not at all. The size
// must be known from the start. The query can have "expiry_days" and "max_downloads". For what
// is missing, the default applies, as in the fields of the page; what is empty is not limited.
// It can also have the "sha256" of the content, in hexadecimal.
//
// Everything is checked before the body is read. So a client that waits for "100 Continue"
// does not send it in vain.
//
// Inside, this is an Upload that receives its content in parts, like one from a page. But
// nobody else knows of it, and it ends with this request in any case. If the server is killed,
// RemoveAbandonedUploads removes it after the next start.
func (s *Server) uploadSingle(w http.ResponseWriter, r *http.Request, user store.User) {
	// Without any body, Go says that the size is 0. That is not what somebody wants who has
	// forgotten the file.
	if r.ContentLength < 0 || r.Header.Get("Content-Length") == "" {
		s.refuse(w, r, http.StatusLengthRequired, newProblem(r, "length-required"))
		return
	}
	choice, sum, status, p := s.singleChoice(r)
	if p != nil {
		s.refuse(w, r, status, p)
		return
	}
	if given := r.Header.Values(passwordHeader); len(given) > 0 {
		if len(given) > 1 || !utf8.ValidString(given[0]) {
			s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "bad-password-header"))
			return
		}
		var err error
		choice.PasswordHash, err = password.Hash(r.Context(), given[0], s.cfg.DownloadPasswordMinLength)
		if errors.Is(err, password.ErrLength) {
			s.refuse(w, r, http.StatusUnprocessableEntity, s.downloadPasswordProblem(r))
			return
		} else if err != nil {
			s.failRequest(w, r, err)
			return
		}
	}

	// From here on, the request can be cut. Whatever happens to the User or the key before is
	// noticed when the Upload starts.
	answer := &cuttableAnswer{ResponseWriter: w}
	w = answer
	defer s.cutWithKey(user, answer.cut)()
	id := store.NewUploadID()
	end, err := s.uploads.TakeOver(r.Context(), singleTurnKey(user.ID, id), answer.cut)
	if err != nil {
		return // the client is gone
	}
	defer end()

	upload, err := s.cfg.Store.StartSingle(r.Context(), user, id, r.PathValue("name"), r.ContentLength, choice, s.capacity(), s.cfg.Now)
	if status, p := startProblem(r, err); p != nil {
		s.refuse(w, r, status, p)
		return
	} else if err != nil {
		s.failSingle(w, r, answer, err)
		return
	}
	file, err := s.receiveSingle(r, answer, upload, sum)
	if err != nil {
		if err := s.discardUpload(r.Context(), upload); err != nil && !errors.Is(err, store.ErrNotFound) {
			// RemoveAbandonedUploads tries again.
			s.cfg.Log.Error("cannot remove an Upload that was cut", "upload", id, "error", err)
		}
		s.failSingle(w, r, answer, err)
		return
	}
	info, err := s.newFileInfo(context.WithoutCancel(r.Context()), file)
	if err != nil && !errors.Is(err, store.ErrNotFound) { // it can have been deleted already
		s.failRequest(w, r, err)
		return
	}
	s.answer(w, r, http.StatusCreated, info)
}

// singleChoice reads the query of a single request. If something in it cannot be used, it
// returns what.
func (s *Server) singleChoice(r *http.Request) (choice store.UploadChoice, sum []byte, status int, p *problem) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return choice, nil, http.StatusBadRequest, newProblem(r, "bad-request")
	}
	for name, values := range query {
		if len(values) > 1 || !slices.Contains([]string{"user", "expiry_days", "max_downloads", "sha256"}, name) {
			return choice, nil, http.StatusBadRequest, newProblem(r, "bad-parameter", name)
		}
	}
	given := enteredLimits{ExpiryDays: entered(query.Get("expiry_days")), MaxDownloads: entered(query.Get("max_downloads"))}
	limits, code := given.chosen()
	if code != "" {
		return choice, nil, http.StatusUnprocessableEntity, limitsProblem(r, code)
	}
	// Only a default expiry may be shortened to what the User Limits allow.
	choice.IsDefault = !query.Has("expiry_days")
	if choice.IsDefault {
		limits.ExpiryDays = s.cfg.DefaultLimits.ExpiryDays
	}
	if !query.Has("max_downloads") {
		limits.MaxDownloads = s.cfg.DefaultLimits.MaxDownloads
	}
	choice.Limits = limits
	if query.Has("sha256") {
		if sum, err = hex.DecodeString(query.Get("sha256")); err != nil || len(sum) != sha256.Size {
			return choice, nil, http.StatusUnprocessableEntity, newProblem(r, "bad-sha256")
		}
	}
	return choice, sum, 0, nil
}

// receiveSingle streams the body of a request to the disk and turns upload into a File. If it
// fails, the caller must discard the Upload. A sum that is not nil must be the SHA-256.
func (s *Server) receiveSingle(r *http.Request, answer *cuttableAnswer, upload store.Upload, sum []byte) (store.File, error) {
	body := &incoming{body: steadyBody{r.Body, answer, s.cfg.UploadPause}}
	var next store.Upload
	for {
		part := min(recordEvery, upload.Size-upload.Received)
		var err error
		next, err = s.cfg.Store.WriteChunk(r.Context(), upload, io.LimitReader(body, part), nil)
		if body.err != nil {
			return store.File{}, errors.Join(errIncomplete, body.err)
		} else if err != nil {
			return store.File{}, err
		} else if next.Received != upload.Received+part {
			return store.File{}, errIncomplete
		}
		if next.Received == next.Size {
			break
		}
		next.LastChunkAt = s.cfg.Now()
		if err := s.cfg.Store.RecordChunk(r.Context(), upload, next); err != nil {
			return store.File{}, err
		}
		upload = next
	}
	answer.allowUntil(time.Time{})
	if sum != nil {
		if got, err := next.SHA256(); err != nil {
			return store.File{}, err
		} else if !slices.Equal(got, sum) {
			return store.File{}, errWrongSHA256
		}
	}
	// Everything has arrived, so it counts even if the client is gone by now.
	return s.cfg.Store.FinishUpload(context.WithoutCancel(r.Context()), upload, next, s.cfg.NewFileID, s.cfg.Now)
}

// steadyBody is a request body that may take any time, but must not pause for longer than
// pause.
type steadyBody struct {
	body   io.Reader
	answer *cuttableAnswer
	pause  time.Duration
}

func (b steadyBody) Read(p []byte) (int, error) {
	b.answer.allowUntil(time.Now().Add(b.pause))
	return b.body.Read(p)
}

// failSingle says why a single request has not become a File. Nothing of it is left.
func (s *Server) failSingle(w http.ResponseWriter, r *http.Request, answer *cuttableAnswer, err error) {
	switch {
	case answer.wasCut(), errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrNotAllowed):
		s.refuseSignedOut(w, r) // the User has been disabled or deleted, or the key revoked
	case errors.Is(err, os.ErrDeadlineExceeded):
		s.refuse(w, r, http.StatusRequestTimeout, newProblem(r, "upload-paused"))
	case errors.Is(err, errIncomplete):
		s.refuse(w, r, http.StatusBadRequest, newProblem(r, "upload-incomplete"))
	case errors.Is(err, errWrongSHA256):
		s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "wrong-sha256"))
	case errors.Is(err, store.ErrDiskFull):
		s.refuseFullDisk(w, r, err, "upload-disk-full")
	default:
		s.failRequest(w, r, err)
	}
}
