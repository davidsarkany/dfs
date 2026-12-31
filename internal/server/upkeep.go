package server

import (
	"context"
	"time"
)

// snapshotRetry is how long to wait after a daily Snapshot has failed.
const snapshotRetry = time.Hour

// TakeDailySnapshot takes a Snapshot if the last daily one is old enough. It must be called
// regularly, and not by several at the same time.
func (s *Server) TakeDailySnapshot(ctx context.Context) {
	now := s.cfg.Now()
	if since := now.Sub(s.snapshotFailedAt); !s.snapshotFailedAt.IsZero() && since >= 0 && since < snapshotRetry {
		return
	}
	s.snapshotFailedAt = time.Time{}
	snapshot, err := s.cfg.Store.TakeDailySnapshot(ctx, s.cfg.Now)
	if err != nil && ctx.Err() == nil {
		s.snapshotFailedAt = now
		s.cfg.Log.Error("the daily Snapshot has failed; the next attempt is in an hour", "error", err)
	} else if snapshot != nil {
		s.cfg.Log.Info("daily Snapshot taken", "name", snapshot.Name, "size", snapshot.Size)
	}
}

// maxLoggedFiles is how many Missing Files get a line of their own in the log. If the disk with
// the content is not there, it can be all of them.
const maxLoggedFiles = 20

// CheckContent says in the log where database and disk differ. It changes nothing. It must be
// called before the server answers requests.
func (s *Server) CheckContent(ctx context.Context) {
	check, err := s.cfg.Store.CheckContent(ctx, maxLoggedFiles)
	if err != nil {
		if ctx.Err() == nil {
			s.cfg.Log.Error("cannot compare the content with the database", "error", err)
		}
		return
	}
	for _, file := range check.Missing {
		s.cfg.Log.Warn("the content of a File is missing", "file", file.ID, "size", file.Size)
	}
	if check.MissingNumber > 0 {
		s.cfg.Log.Warn("Files without their content", "number", check.MissingNumber, "size", check.MissingSize)
	}
	if check.Uploads > 0 {
		s.cfg.Log.Warn("unfinished Uploads that cannot go on, because content is missing", "number", check.Uploads)
	}
	if n := check.Unrecorded.Number(); n > 0 {
		s.cfg.Log.Warn("content without a record, see `dfs clean-content`", "number", n, "size", check.Unrecorded.Size)
	}
}
