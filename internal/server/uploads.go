package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/store"
	"github.com/davidsarkany/dfs/internal/turns"
)

// maxAttemptLength is in bytes. The browser uses 32.
const maxAttemptLength = 64

// uploadState is the answer to every request about an Upload, with an error or without.
type uploadState struct {
	ID          string      `json:"id,omitempty"`
	Claim       string      `json:"claim,omitempty"`        // must be sent with every chunk
	Received    int64       `json:"received"`               // where the next chunk starts
	RemoveAt    string      `json:"remove_at,omitempty"`    // if no further chunk arrives
	Limits      *limitsInfo `json:"limits,omitempty"`       // that the File will have if nothing changes, not those that the sender wanted
	HasPassword bool        `json:"has_password,omitempty"` // whether the File will have a Download Password
	File        *fileInfo   `json:"file,omitempty"`
	NeedsChoice bool        `json:"needs_choice,omitempty"` // nothing goes on until the User has chosen a Download Password, or none
	Discarded   bool        `json:"discarded,omitempty"`
	Error       *problem    `json:"error,omitempty"`
}

// listedUpload is an unfinished Upload in the list of all.
type listedUpload struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	uploadState
}

func (s *Server) listUploads(w http.ResponseWriter, r *http.Request, user store.User) {
	uploads, err := s.cfg.Store.UploadsOf(r.Context(), user)
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	list := []listedUpload{}
	for _, u := range uploads {
		list = append(list, listedUpload{u.Name, u.Size, s.unfinished(u)})
	}
	s.answer(w, r, http.StatusOK, map[string][]listedUpload{"uploads": list})
}

// startUpload starts an Upload, or continues it if the User has already started
// one of the same file. The request describes the file: its "name", its "size" and when
// it was "modified", in Unix milliseconds.
// If the sender has had the Upload before, the request also has its ID as "previous".
// Then the answer can be the File that it has become meanwhile.
//
// The request can also have the File Limits as "limits": "expiry_days", counted from the end
// of the Upload, and "max_downloads". What is empty or missing in there is not limited.
// Without "limits", the defaults apply to a new Upload, as far as the User Limits allow. If an
// Upload goes on, those of the request replace its File Limits, unless "keep_limits" is true:
// then nobody has chosen them anew.
//
// And it can have a Download Password, "password". If an Upload goes on, that replaces an
// earlier one. If it is empty, the earlier one stays. If "keep_password" is true, it
// stays in any case: the sender has been told that there is one and has not chosen it anew.
// Then "password" is only for the case that there is none any more, because the Upload has
// been discarded meanwhile, and perhaps started again without one. If "password" cannot be
// used either, nothing goes on, because the File would not be protected. The answer then has
// "needs_choice".
//
// A sender that repeats the request until there is an answer gives it the same
// random "attempt" each time. So it does not bring back an Upload that has been
// discarded meanwhile.
//
// Whoever starts or continues an Upload has a claim on it, until somebody else
// does. Without this, two windows that send the same file would keep cutting each
// other's chunks.
func (s *Server) startUpload(w http.ResponseWriter, r *http.Request, user store.User) {
	badName := func() { s.refuseUpload(w, r, http.StatusUnprocessableEntity, 0, newProblem(r, "bad-name")) }
	badRequest := func() { s.refuseUpload(w, r, http.StatusBadRequest, 0, newProblem(r, "bad-request")) }
	var given struct {
		Name         string         `json:"name"`
		Size         entered        `json:"size"`
		Modified     entered        `json:"modified"`
		Previous     string         `json:"previous"`
		Attempt      string         `json:"attempt"`
		Limits       *enteredLimits `json:"limits"`
		KeepLimits   bool           `json:"keep_limits"`
		Password     string         `json:"password"`
		KeepPassword bool           `json:"keep_password"`
	}
	switch readJSON(w, r, &given) {
	case bodyIsUnreadable:
		badRequest()
		return
	case bodyIsTooLarge:
		badName()
		return
	}
	size, err := strconv.ParseInt(string(given.Size), 10, 64)
	beyondRange := errors.Is(err, strconv.ErrRange) && size > 0
	modifiedAt, modifiedErr := strconv.ParseInt(string(given.Modified), 10, 64)
	if err != nil && !beyondRange || size < 0 || modifiedErr != nil || len(given.Attempt) > maxAttemptLength {
		badRequest()
		return
	}
	if beyondRange { // so there cannot be an Upload of it that goes on
		allowance, err := s.cfg.Store.Allowance(r.Context(), user)
		if err != nil {
			s.failUpload(w, r, 0, err)
			return
		}
		status, p := startProblem(r, allowance.TooLarge(s.cfg.MaxFileSize))
		s.refuseUpload(w, r, status, 0, p)
		return
	}
	choice := store.UploadChoice{Limits: s.cfg.DefaultLimits, KeepLimits: true, IsDefault: true, KeepPassword: given.KeepPassword}
	if given.Limits != nil {
		limits, code := given.Limits.chosen()
		if code != "" {
			s.refuseUpload(w, r, http.StatusUnprocessableEntity, 0, limitsProblem(r, code))
			return
		}
		choice.Limits, choice.KeepLimits, choice.IsDefault = limits, given.KeepLimits, false
	}
	if given.Password != "" {
		choice.PasswordHash, err = password.Hash(r.Context(), given.Password, s.cfg.DownloadPasswordMinLength)
		// If the minimum has been raised since, one that is kept can be too short to be set again.
		if errors.Is(err, password.ErrLength) && !choice.KeepPassword {
			s.refuseUpload(w, r, http.StatusUnprocessableEntity, 0, s.downloadPasswordProblem(r))
			return
		} else if err != nil && !errors.Is(err, password.ErrLength) {
			s.failUpload(w, r, 0, err)
			return
		}
	}
	upload, finished, err := s.cfg.Store.StartUpload(r.Context(), user,
		store.SourceFile{Name: given.Name, Size: size, ModifiedAt: modifiedAt}, choice,
		given.Previous, given.Attempt, s.capacity(), s.cfg.Now)
	if status, p := startProblem(r, err); p != nil {
		s.refuseUpload(w, r, status, 0, p)
		return
	} else if errors.Is(err, store.ErrNotFound) && choice.KeepPassword && choice.PasswordHash == "" {
		s.answerUpload(w, r, http.StatusNotFound, uploadState{NeedsChoice: true, Error: newProblem(r, "no-protected-upload")})
		return
	} else if errors.Is(err, store.ErrNotFound) {
		s.refuseUpload(w, r, http.StatusNotFound, 0, newProblem(r, "no-upload"))
		return
	} else if err != nil {
		s.failUpload(w, r, 0, err)
		return
	} else if finished != nil {
		s.answerFinished(w, r, *finished)
		return
	}
	state := s.unfinished(upload)
	state.Claim = upload.Claim
	s.answerUpload(w, r, http.StatusOK, state)
}

func (s *Server) capacity() store.Capacity {
	return store.Capacity{MaxFileSize: s.cfg.MaxFileSize, MinFree: s.cfg.MinFree}
}

// startProblem says why a new Upload is refused. If err is not about that, it returns nil.
func startProblem(r *http.Request, err error) (status int, p *problem) {
	var noSpace *store.NoSpaceError
	var noStorage *store.NoStorageError
	var tooLarge *store.TooLargeError
	var tooLong *store.ExpiryDaysError
	size := func(n int64) string { return formatSize(language(r), n) }
	switch {
	case errors.Is(err, store.ErrInvalidName):
		return http.StatusUnprocessableEntity, newProblem(r, "bad-name")
	case errors.As(err, &tooLarge):
		code := "too-large"
		if tooLarge.IsOfUser { // an Admin could allow more
			code = "too-large-for-user"
		}
		return http.StatusRequestEntityTooLarge, newProblem(r, code, size(tooLarge.Max)).between(0, tooLarge.Max)
	case errors.As(err, &tooLong):
		return http.StatusUnprocessableEntity, newProblem(r, "expiry-too-long", tooLong.Max).between(1, tooLong.Max)
	case errors.As(err, &noStorage):
		return http.StatusInsufficientStorage, newProblem(r, "no-storage", size(noStorage.Available)).between(0, noStorage.Available)
	case errors.As(err, &noSpace):
		return http.StatusInsufficientStorage, newProblem(r, "no-space", size(noSpace.Available)).between(0, noSpace.Available)
	}
	return 0, nil
}

// unfinished describes an Upload that goes on.
func (s *Server) unfinished(u store.Upload) uploadState {
	limits := newLimitsInfo(u.FileLimits())
	return uploadState{ID: u.ID, Received: u.Received, RemoveAt: formatTime(s.removeAt(u)), Limits: &limits, HasPassword: u.PasswordHash != ""}
}

// removeAt is when an Upload is removed if no further chunk arrives.
func (s *Server) removeAt(u store.Upload) time.Time {
	return s.notBeforeKeepUntil(u.LastChunkAt.Add(s.cfg.UploadTTL))
}

// formatTime writes a time for programs, or nothing if it is zero.
func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// getUpload says where an Upload goes on, or which File it has become.
func (s *Server) getUpload(w http.ResponseWriter, r *http.Request, user store.User) {
	upload, err := s.cfg.Store.Upload(r.Context(), user, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		s.answerEnded(w, r, user)
		return
	} else if err != nil {
		s.failUpload(w, r, 0, err)
		return
	}
	s.answerUpload(w, r, http.StatusOK, s.unfinished(upload))
}

// putChunk receives the next chunk of an Upload. The query says at which offset
// of the content it starts, its SHA-256 in hexadecimal, and the sender's claim.
// The chunk that completes the content turns the Upload into a File; for an empty
// file, that is one empty chunk.
//
// A chunk counts completely or not at all. If it does not start where the last
// one ended, the answer says where to go on, so a sender that has missed an
// answer can always continue.
func (s *Server) putChunk(w http.ResponseWriter, r *http.Request, user store.User) {
	answer := &cuttableAnswer{ResponseWriter: w}
	w = answer
	if r.ContentLength != 0 { // or there must be no deadline, see limitBody
		// A chunk may take longer than other bodies, also if it is only skipped.
		r.Body = io.NopCloser(steadyBody{r.Body, answer, s.cfg.UploadPause})
	}
	id, query := r.PathValue("id"), r.URL.Query()
	offset, err := strconv.ParseInt(query.Get("offset"), 10, 64)
	sum, sumErr := hex.DecodeString(query.Get("sha256"))
	if err != nil || offset < 0 || sumErr != nil || len(sum) != sha256.Size {
		s.refuseUpload(w, r, http.StatusBadRequest, 0, newProblem(r, "bad-request"))
		return
	}

	// Somebody without a claim must not cut the request of somebody with one.
	if _, ok := s.claimedUpload(w, r, user); !ok {
		return
	}
	// If a connection breaks, the server may notice much later than the browser.
	// So the newest request wins, and there is never more than one writing.
	defer s.cutWithKey(user, answer.cut)()
	end, err := s.uploads.TakeOver(r.Context(), turnKey(user.ID, id), answer.cut)
	if errors.Is(err, turns.ErrSuperseded) {
		// Otherwise the answer could wait for the rest of the chunk.
		answer.cut()
		s.refuseUpload(w, r, http.StatusConflict, 0, newProblem(r, "superseded"))
		return
	} else if err != nil {
		return // the browser is gone
	}
	defer end()

	upload, ok := s.claimedUpload(w, r, user) // it may have changed meanwhile
	if !ok {
		return
	}
	if offset != upload.Received {
		s.skipChunk(w, r)
		s.refuseUpload(w, r, http.StatusConflict, upload.Received, newProblem(r, "wrong-offset"))
		return
	}
	limit := min(s.cfg.ChunkSize, upload.Size-upload.Received)
	tooLarge := func() {
		s.refuseUpload(w, r, http.StatusRequestEntityTooLarge, upload.Received, newProblem(r, "chunk-too-large"))
	}
	if r.ContentLength > limit {
		tooLarge()
		return
	}

	chunk := &incoming{body: limitChunk(w, r, limit)}
	next, err := s.cfg.Store.WriteChunk(r.Context(), upload, chunk, sum)
	var exceeded *http.MaxBytesError
	if errors.As(chunk.err, &exceeded) {
		tooLarge()
		return
	} else if chunk.err != nil {
		s.refuseUpload(w, r, http.StatusBadRequest, upload.Received, newProblem(r, "chunk-incomplete"))
		return
	} else if errors.Is(err, store.ErrCorrupt) {
		s.cfg.Log.Warn("a chunk has arrived corrupt", "upload", id, "offset", offset)
		s.refuseUpload(w, r, http.StatusUnprocessableEntity, upload.Received, newProblem(r, "chunk-corrupt"))
		return
	} else if errors.Is(err, store.ErrNotFound) {
		s.answerChanged(w, r, user)
		return
	} else if errors.Is(err, store.ErrContentMissing) {
		// This Upload can never be finished. Without it, the User can start again.
		s.logFailure(r, err)
		if err := s.discardUpload(r.Context(), upload); err != nil {
			s.logFailure(r, err)
		}
		s.skipChunk(w, r)
		s.refuseUpload(w, r, http.StatusGone, 0, newProblem(r, "no-upload"))
		return
	} else if err != nil {
		s.skipChunk(w, r)
		s.failUpload(w, r, upload.Received, err)
		return
	}

	// The chunk has arrived, so it counts even if the browser is gone by now.
	ctx := context.WithoutCancel(r.Context())
	if next.Received < next.Size {
		next.LastChunkAt = s.cfg.Now()
		if err := s.cfg.Store.RecordChunk(ctx, upload, next); errors.Is(err, store.ErrNotFound) {
			s.answerChanged(w, r, user)
			return
		} else if err != nil {
			s.failUpload(w, r, upload.Received, err)
			return
		}
		s.answerUpload(w, r, http.StatusOK, s.unfinished(next))
		return
	}
	file, err := s.cfg.Store.FinishUpload(ctx, upload, next, s.cfg.NewFileID, s.cfg.Now)
	if errors.Is(err, store.ErrNotFound) {
		s.answerChanged(w, r, user)
		return
	} else if err != nil {
		s.failUpload(w, r, upload.Received, err)
		return
	}
	s.answerFinished(w, r, file)
}

// deleteUpload discards an Upload, even while a chunk is arriving. If that chunk
// completes the Upload first, it is a File, and the answer says so.
func (s *Server) deleteUpload(w http.ResponseWriter, r *http.Request, user store.User) {
	id := r.PathValue("id")
	// Even if the browser is gone, a discard must not stop halfway.
	ctx := context.WithoutCancel(r.Context())
	defer s.uploads.TakeAndPrevail(turnKey(user.ID, id))()

	// Only now is it certain what the last chunk has done.
	upload, err := s.cfg.Store.DiscardUploadOf(ctx, user, id)
	if errors.Is(err, store.ErrNotFound) {
		file, err := s.cfg.Store.FileOfUpload(ctx, user, id)
		var state uploadState
		if err == nil {
			state, err = s.finished(ctx, file)
		}
		if errors.Is(err, store.ErrNotFound) {
			s.refuseUpload(w, r, http.StatusNotFound, 0, newProblem(r, "no-upload"))
		} else if err != nil {
			s.failUpload(w, r, 0, err)
		} else {
			state.Error = newProblem(r, "discard-finished")
			s.answerUpload(w, r, http.StatusConflict, state)
		}
		return
	} else if errors.Is(err, store.ErrDiskFull) {
		s.logFailure(r, err)
		s.refuseUpload(w, r, http.StatusInsufficientStorage, upload.Received, newProblem(r, "discard-disk-full"))
		return
	} else if err != nil {
		s.failUpload(w, r, upload.Received, err)
		return
	}
	s.removeUploadContent(ctx)
	s.cfg.Log.Info("Upload discarded", "upload", id, "received", upload.Received, "size", upload.Size)
	s.answerUpload(w, r, http.StatusOK, uploadState{ID: id, Discarded: true})
}

// turnKey identifies an Upload in Server.uploads.
func turnKey(ownerID int64, uploadID string) string {
	return turnKeys(ownerID) + uploadID
}

// singleTurnKey is turnKey for a single request. It is a different one, so that nothing that is
// asked of an Upload with this ID can cut the request.
func singleTurnKey(ownerID int64, uploadID string) string {
	return turnKeys(ownerID) + "single/" + uploadID
}

// turnKeys is how the keys of all Uploads of a User begin.
func turnKeys(ownerID int64) string {
	return strconv.FormatInt(ownerID, 10) + "/"
}

// claimedUpload finds the Upload that a chunk is for. If it returns false, it has
// answered the request.
func (s *Server) claimedUpload(w http.ResponseWriter, r *http.Request, user store.User) (store.Upload, bool) {
	upload, err := s.cfg.Store.Upload(r.Context(), user, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		// The browser may have missed the answer to the last chunk.
		err := s.skipChunk(w, r)
		// After a pause, Go has cancelled the context, so nothing can be looked up. A cut does that
		// too, but failUpload knows it. The order is the same as there.
		isCancelled := err != nil && r.Context().Err() != nil
		if answer, ok := w.(*cuttableAnswer); isCancelled && !(ok && answer.wasCut()) {
			s.refuseUpload(w, r, http.StatusBadRequest, 0, newProblem(r, "chunk-incomplete"))
			return upload, false
		}
		s.answerEnded(w, r, user)
		return upload, false
	} else if err != nil {
		s.failUpload(w, r, 0, err)
		return upload, false
	}
	if r.URL.Query().Get("claim") != upload.Claim {
		s.skipChunk(w, r)
		s.refuseUpload(w, r, http.StatusLocked, upload.Received, newProblem(r, "taken-over"))
		return upload, false
	}
	return upload, true
}

// answerChanged answers a chunk that has arrived but could not be recorded,
// because its Upload has changed meanwhile: usually, another window claimed it. Or its
// User has been disabled or deleted.
func (s *Server) answerChanged(w http.ResponseWriter, r *http.Request, user store.User) {
	if upload, ok := s.claimedUpload(w, r, user); ok {
		s.refuseUpload(w, r, http.StatusConflict, upload.Received, newProblem(r, "wrong-offset"))
	}
}

// answerEnded answers a request for something that is not an Upload, but may
// have been one.
func (s *Server) answerEnded(w http.ResponseWriter, r *http.Request, user store.User) {
	file, err := s.cfg.Store.FileOfUpload(r.Context(), user, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		s.refuseUpload(w, r, http.StatusNotFound, 0, newProblem(r, "no-upload"))
		return
	} else if err != nil {
		s.failUpload(w, r, 0, err)
		return
	}
	s.answerFinished(w, r, file)
}

func (s *Server) answerFinished(w http.ResponseWriter, r *http.Request, file store.File) {
	state, err := s.finished(r.Context(), file)
	if errors.Is(err, store.ErrNotFound) { // it has just been deleted
		s.refuseUpload(w, r, http.StatusNotFound, 0, newProblem(r, "no-upload"))
		return
	} else if err != nil {
		s.failUpload(w, r, 0, err)
		return
	}
	s.answerUpload(w, r, http.StatusOK, state)
}

// finished describes an Upload that has become file. It fails like newFileInfo.
func (s *Server) finished(ctx context.Context, file store.File) (uploadState, error) {
	info, err := s.newFileInfo(ctx, file)
	return uploadState{ID: file.UploadID, Received: file.Size, File: &info}, err
}

// skipChunk reads a chunk that is not needed. Many browsers do not see an answer
// that comes while they are still sending. The error says why it has not arrived.
func (s *Server) skipChunk(w http.ResponseWriter, r *http.Request) error {
	_, err := io.Copy(io.Discard, limitChunk(w, r, s.cfg.ChunkSize))
	return err
}

// limitChunk limits how much is read of a request. If there is more, the connection
// is closed after the answer. Go does that only for its own ResponseWriter.
func limitChunk(w http.ResponseWriter, r *http.Request, limit int64) io.Reader {
	if answer, ok := w.(*cuttableAnswer); ok {
		w = answer.ResponseWriter
	}
	return http.MaxBytesReader(w, r.Body, limit)
}

// incoming is a request body that remembers why it could not be read.
type incoming struct {
	body io.Reader
	err  error
}

func (i *incoming) Read(p []byte) (int, error) {
	n, err := i.body.Read(p)
	if err != nil && err != io.EOF {
		i.err = err
	}
	return n, err
}

func (s *Server) refuseUpload(w http.ResponseWriter, r *http.Request, status int, received int64, p *problem) {
	s.answerUpload(w, r, status, uploadState{Received: received, Error: p})
}

// failUpload reports an error that is not the User's fault.
//
// If the request was cut, that can have cancelled what it was doing. Then nothing has
// failed: a newer request has taken over. Other errors are failures even so.
//
// It is no failure either if the User has been disabled or deleted, or their API Key revoked:
// that has signed them out.
func (s *Server) failUpload(w http.ResponseWriter, r *http.Request, received int64, err error) {
	if errors.Is(err, store.ErrNotAllowed) {
		status, p := s.signedOut(w, r)
		s.refuseUpload(w, r, status, 0, p)
		return
	}
	// In this order: a cut sets its flag before it cancels the context. The other way
	// round, a cut in between would look like a browser that is gone.
	isCancelled := r.Context().Err() != nil
	answer, ok := w.(*cuttableAnswer)
	wasCut := ok && answer.wasCut()
	if wasCut && errors.Is(err, context.Canceled) {
		s.refuseUpload(w, r, http.StatusConflict, 0, newProblem(r, "superseded"))
		return
	}
	if wasCut || !isCancelled {
		s.logFailure(r, err)
	}
	if errors.Is(err, store.ErrDiskFull) {
		s.refuseUpload(w, r, http.StatusInsufficientStorage, received, newProblem(r, "disk-full"))
		return
	}
	s.refuseUpload(w, r, http.StatusInternalServerError, received, newProblem(r, "error"))
}

func (s *Server) answerUpload(w http.ResponseWriter, r *http.Request, status int, state uploadState) {
	// An Upload uses the sign-in with every chunk, so it does not expire meanwhile.
	s.answer(w, r, status, state)
}

// RemoveAbandonedUploads removes the Uploads that have not received a chunk for
// too long, and single requests that have ended without a trace, because the server was
// killed or the disk was full. It must be called regularly.
func (s *Server) RemoveAbandonedUploads(ctx context.Context) {
	// This is a deliberate limit. A page that has slept for longer, while its User
	// has stayed signed in elsewhere, can bring a discarded Upload back.
	if err := s.cfg.Store.ForgetAttempts(ctx, s.cfg.Now().Add(-store.SignInLifetime)); err != nil && ctx.Err() == nil {
		s.cfg.Log.Error("cannot forget old attempts to start Uploads", "error", err)
	}
	// A single request is no exception: the File that it has become since the Snapshot would lose
	// its content.
	if s.mustKeep() {
		return
	}
	uploads, err := s.cfg.Store.UploadsIdleSince(ctx, s.cfg.Now().Add(-s.cfg.UploadTTL))
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Log.Error("cannot find abandoned Uploads", "error", err)
		}
		return
	}
	for _, upload := range uploads {
		key := turnKey(upload.OwnerID, upload.ID)
		if upload.IsSingle {
			key = singleTurnKey(upload.OwnerID, upload.ID)
		}
		end, ok := s.uploads.TakeIfIdle(key)
		if !ok {
			continue // a chunk or a single request is arriving
		}
		err := s.discardUpload(ctx, upload)
		end()
		if errors.Is(err, store.ErrNotFound) {
			continue // a chunk has just arrived, or the single request was just over
		} else if err != nil {
			s.cfg.Log.Error("cannot remove an abandoned Upload", "upload", upload.ID, "error", err)
			continue
		}
		s.cfg.Log.Info("abandoned Upload removed", "upload", upload.ID, "received", upload.Received, "size", upload.Size)
	}
}

// discardUpload removes an Upload and its content, whether its User is disabled or not. The
// caller must have the turn.
func (s *Server) discardUpload(ctx context.Context, upload store.Upload) error {
	ctx = context.WithoutCancel(ctx) // it must not stop halfway
	if upload.IsSingle {
		return s.cfg.Store.RemoveSingle(ctx, upload)
	}
	if err := s.cfg.Store.DiscardUpload(ctx, upload); err != nil {
		return err
	}
	s.removeUploadContent(ctx)
	return nil
}

// removeUploadContent removes the content of an Upload that has just been discarded.
func (s *Server) removeUploadContent(ctx context.Context) {
	if err := s.cfg.Store.RemoveContent(ctx); err != nil {
		// The Upload is gone in any case. The next call tries again.
		s.cfg.Log.Error("cannot remove the content of an Upload", "error", err)
	}
}
