package server

import (
	"context"
	"net/http"

	"github.com/davidsarkany/dfs/internal/size"
	"github.com/davidsarkany/dfs/internal/store"
)

// userLimitsInfo describes User Limits. What is not there is not limited.
type userLimitsInfo struct {
	MaxStorage    int64 `json:"max_storage,omitempty"`   // in bytes
	MaxFileSize   int64 `json:"max_file_size,omitempty"` // in bytes
	MaxExpiryDays int64 `json:"max_expiry_days,omitempty"`
}

func newUserLimitsInfo(l store.UserLimits) userLimitsInfo {
	return userLimitsInfo{MaxStorage: l.MaxStorage, MaxFileSize: l.MaxFileSize, MaxExpiryDays: l.MaxExpiryDays}
}

// allowance is what applies to whoever asks, and what they have used of it. For an Admin,
// there are no User Limits.
type allowance struct {
	userLimitsInfo            // the largest file is always there: the server has a limit too
	Used           int64      `json:"used"`           // by all their Files and unfinished Uploads
	ReservedSize   int64      `json:"reserved_size"`  // the part of it for those Uploads, however much has arrived
	DefaultLimits  limitsInfo `json:"default_limits"` // of an Upload if nobody chooses any
	ChunkSize      int64      `json:"chunk_size"`     // the largest chunk, in bytes; as in the session, which a script cannot ask for
}

func (s *Server) getAllowance(w http.ResponseWriter, r *http.Request, user store.User) {
	a, err := s.cfg.Store.Allowance(r.Context(), user)
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	info := allowance{userLimitsInfo: newUserLimitsInfo(a.UserLimits), Used: a.Used, ReservedSize: a.Reserved,
		DefaultLimits: newLimitsInfo(a.Shorten(s.cfg.DefaultLimits)), ChunkSize: s.cfg.ChunkSize}
	info.MaxFileSize = a.TooLarge(s.cfg.MaxFileSize).Max
	s.answer(w, r, http.StatusOK, info)
}

// setUserLimits replaces all three User Limits. A size is a text with a unit, for example
// 20GB, or a number of bytes. What is empty or missing is not limited.
func (s *Server) setUserLimits(w http.ResponseWriter, r *http.Request, admin store.User) {
	user, ok := s.otherUser(w, r, admin)
	if !ok {
		return
	}
	var given struct {
		MaxStorage    enteredSize `json:"max_storage"`
		MaxFileSize   enteredSize `json:"max_file_size"`
		MaxExpiryDays entered     `json:"max_expiry_days"`
	}
	if readJSON(w, r, &given) != bodyIsGood {
		s.badRequest(w, r)
		return
	}
	refuse := func(p *problem) { s.refuse(w, r, http.StatusUnprocessableEntity, p) }
	var limits store.UserLimits
	if limits.MaxStorage, ok = parseUserSize(given.MaxStorage); !ok {
		refuse(newProblem(r, "bad-max-storage", size.Exact(store.MaxUserSize)).between(1, store.MaxUserSize))
		return
	}
	largest := min(s.cfg.MaxFileSize, store.MaxUserSize)
	if limits.MaxFileSize, ok = parseUserSize(given.MaxFileSize); !ok || limits.MaxFileSize > largest {
		refuse(newProblem(r, "bad-max-file-size", size.Exact(largest)).between(1, largest))
		return
	}
	if limits.MaxExpiryDays, ok = parseLimit(given.MaxExpiryDays, store.MaxExpiryDays); !ok {
		refuse(newProblem(r, "bad-max-expiry-days").between(1, store.MaxExpiryDays))
		return
	}
	if err := s.cfg.Store.SetUserLimits(context.WithoutCancel(r.Context()), admin, user.ID, limits); err != nil {
		s.failUser(w, r, err)
		return
	}
	s.answer(w, r, http.StatusNoContent, nil)
}

// parseUserSize reads one of the sizes in User Limits. An empty value stands for no limit.
func parseUserSize(value enteredSize) (int64, bool) {
	if value == "" {
		return 0, true
	}
	n, err := size.ParsePositive(string(value))
	return n, err == nil && n <= store.MaxUserSize
}
