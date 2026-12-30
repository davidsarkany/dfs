package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/davidsarkany/dfs/internal/store"
)

// limitsInfo describes File Limits that have been chosen. What is not there is not limited.
type limitsInfo struct {
	ExpiryDays   int64 `json:"expiry_days,omitempty"`
	MaxDownloads int64 `json:"max_downloads,omitempty"`
}

func newLimitsInfo(l store.ChosenLimits) limitsInfo {
	return limitsInfo{ExpiryDays: l.ExpiryDays, MaxDownloads: l.MaxDownloads}
}

// enteredLimits is what somebody has entered as File Limits, whether it can be used or not.
type enteredLimits struct {
	ExpiryDays   entered `json:"expiry_days"`
	MaxDownloads entered `json:"max_downloads"`
}

// chosen returns the File Limits, or the code of what is wrong with them.
func (e enteredLimits) chosen() (limits store.ChosenLimits, code string) {
	var ok bool
	if limits.ExpiryDays, ok = parseLimit(e.ExpiryDays, store.MaxExpiryDays); !ok {
		return limits, "bad-expiry-days"
	}
	if limits.MaxDownloads, ok = parseLimit(e.MaxDownloads, store.MaxMaxDownloads); !ok {
		return limits, "bad-max-downloads"
	}
	return limits, ""
}

// parseLimit reads a number from 1 to most. An empty value stands for no limit.
func parseLimit(value entered, most int64) (int64, bool) {
	if value == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(string(value), 10, 64)
	return n, err == nil && n >= 1 && n <= most
}

// limitsProblem describes what is wrong with File Limits.
func limitsProblem(r *http.Request, code string) *problem {
	switch code {
	case "bad-expiry-days":
		return newProblem(r, code, store.MaxExpiryDays).between(1, store.MaxExpiryDays)
	case "bad-max-downloads":
		return newProblem(r, code).between(1, store.MaxMaxDownloads)
	}
	return newProblem(r, code)
}

// changeLimits replaces both File Limits, unless whoever asks wants to keep one. The "expiry" is
// "never", or "days" if there are "expiry_days" from now, or "keep" for the time that the File
// already has. If the User Limits of whoever asks limit the expiry, it can also be "longest" for
// the latest time that they allow, but not "never". Then "latest" must be that time, as
// GET files/{id} says it.
//
// With "keep_max_downloads", the File keeps the maximum number of Downloads that it has when it
// is changed, or none. Then there must be no "max_downloads", not even an empty one.
func (s *Server) changeLimits(w http.ResponseWriter, r *http.Request, user store.User) {
	var given struct {
		Expiry           string        `json:"expiry"`
		Latest           time.Time     `json:"latest"`
		ExpiryDays       entered       `json:"expiry_days"`
		MaxDownloads     optionalEntry `json:"max_downloads"`
		KeepMaxDownloads bool          `json:"keep_max_downloads"`
	}
	if readJSON(w, r, &given) != bodyIsGood || given.Expiry != "longest" && !given.Latest.IsZero() ||
		given.KeepMaxDownloads && given.MaxDownloads.isGiven {
		s.badRequest(w, r)
		return
	}
	file, ok := s.managedFile(w, r, user)
	if !ok {
		return
	}
	limits, code := enteredLimits{ExpiryDays: given.ExpiryDays, MaxDownloads: given.MaxDownloads.entered}.chosen()
	switch given.Expiry {
	case "days":
		if given.ExpiryDays == "" {
			code = "bad-expiry-days"
		}
	case "keep", "never", "longest":
		if given.ExpiryDays != "" {
			code = "days-not-chosen" // whoever has entered them expects an expiry
		}
	default:
		s.badRequest(w, r)
		return
	}
	if code != "" {
		s.refuse(w, r, http.StatusUnprocessableEntity, limitsProblem(r, code))
		return
	}
	change := map[string]store.ExpiryChange{"keep": store.KeepExpiry, "longest": store.LatestExpiry}[given.Expiry] // else NewExpiry
	err := s.cfg.Store.ChangeLimits(context.WithoutCancel(r.Context()), user, file.ID, limits, given.KeepMaxDownloads, change, given.Latest, s.cfg.Now)
	var tooLate *store.LatestExpiryError
	if errors.As(err, &tooLate) {
		code := "expiry-too-late"
		if tooLate.IsOver {
			code = "expiry-over"
		} else if tooLate.HasChanged {
			code = "longest-expiry-changed"
		}
		latest := formatTime(tooLate.Latest)
		p := newProblem(r, code, latest)
		p.Latest = latest
		s.refuse(w, r, http.StatusUnprocessableEntity, p)
		return
	} else if errors.Is(err, store.ErrNoLatestExpiry) {
		s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "no-longest-expiry"))
		return
	} else if err != nil {
		s.failChange(w, r, err, "limits-disk-full")
		return
	}
	s.answer(w, r, http.StatusNoContent, nil)
}

// RemoveExpiredFiles removes the Expired Files whose time is over for good. It must be
// called regularly.
//
// A File that is being downloaded has to wait for the next call. If that download has
// just begun, it can finish anyway: open content stays readable after its removal.
func (s *Server) RemoveExpiredFiles(ctx context.Context) {
	if !s.mustKeep() {
		s.deleteExpiredFiles(ctx)
	}
	if ctx.Err() != nil {
		return
	}
	// Always, because an earlier call or the deletion of a File can have failed here.
	if err := s.cfg.Store.RemoveContent(context.WithoutCancel(ctx)); err != nil {
		// Nobody can reach it any more. The next call tries again.
		s.cfg.Log.Error("cannot remove the content of deleted Files and Uploads", "error", err)
	}
}

// deleteExpiredFiles leaves their content on the disk.
func (s *Server) deleteExpiredFiles(ctx context.Context) {
	files, err := s.cfg.Store.RemovableFiles(ctx, s.cfg.ExpiredFileTTL, s.cfg.Now())
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Log.Error("cannot find Expired Files", "error", err)
		}
		return
	}
	for _, file := range files {
		if ctx.Err() != nil {
			break
		}
		if s.downloads.isRunning(file.ID) {
			continue
		}
		err := s.cfg.Store.RemoveExpiredFile(context.WithoutCancel(ctx), file.ID, s.cfg.ExpiredFileTTL, s.cfg.Now)
		if errors.Is(err, store.ErrNotFound) {
			continue // it has just been revived or deleted
		} else if err != nil {
			s.cfg.Log.Error("cannot remove an Expired File", "file", file.ID, "error", err)
			continue
		}
		s.cfg.Log.Info("Expired File removed", "file", file.ID, "size", file.Size)
	}
}
