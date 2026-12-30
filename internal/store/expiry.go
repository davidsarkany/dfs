package store

import (
	"context"
	"database/sql"
	"time"
)

// What File Limits can be, at least 1 and at most this.
const (
	MaxExpiryDays   = 36_500
	MaxMaxDownloads = 1_000_000_000
)

// ChosenLimits are File Limits as Users choose them. 0 means that there is none.
type ChosenLimits struct {
	ExpiryDays   int64 // from the moment when the File Limits begin to apply
	MaxDownloads int64
}

// expiry returns when a File expires whose ChosenLimits apply from now on, or zero.
func (l ChosenLimits) expiry(now time.Time) time.Time {
	if l.ExpiryDays == 0 {
		return time.Time{}
	}
	return time.Unix(now.Unix(), 0).Add(days(l.ExpiryDays))
}

// ExpiredSince returns since when f has been an Expired File, or false if it is not one.
func (f File) ExpiredSince(now time.Time) (since time.Time, isExpired bool) {
	hasPassed := !f.ExpiresAt.IsZero() && !now.Before(f.ExpiresAt)
	if !hasPassed && !f.isExhausted() {
		return time.Time{}, false
	}
	if hasPassed && (f.expiredAt.IsZero() || f.ExpiresAt.Before(f.expiredAt)) {
		return f.ExpiresAt, true
	}
	return f.expiredAt, true
}

// RemovableFrom returns when f may be removed for good, if it is an Expired File: once
// it has been one for ttl and no Download Window can be open any more.
func (f File) RemovableFrom(ttl time.Duration, now time.Time) (from time.Time, isExpired bool) {
	since, isExpired := f.ExpiredSince(now)
	if !isExpired {
		return time.Time{}, false
	}
	from = since.Add(ttl)
	// Every window starts with a Download, so the last one is over by then.
	if end := f.LastDownloadAt.Add(DownloadWindow); !f.LastDownloadAt.IsZero() && end.After(from) {
		from = end
	}
	return from, true
}

// RemovableFiles returns the Expired Files that may be removed for good, see
// RemovableFrom.
func (s *Store) RemovableFiles(ctx context.Context, ttl time.Duration, now time.Time) ([]File, error) {
	return queryFiles(ctx, s.db, func(f File) bool { return f.isRemovable(ttl, now) },
		selectFile+"WHERE expires_at <= ? OR expired_at IS NOT NULL", now.Unix())
}

func (f File) isRemovable(ttl time.Duration, now time.Time) bool {
	from, isExpired := f.RemovableFrom(ttl, now)
	return isExpired && !now.Before(from)
}

// RemoveExpiredFile is like DeleteFile, but only for a File that may still be removed for
// good. If it has been revived or deleted meanwhile, the error is ErrNotFound.
func (s *Store) RemoveExpiredFile(ctx context.Context, id string, ttl time.Duration, now func() time.Time) error {
	return nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error {
		f, err := scanFile(tx.QueryRowContext(ctx, selectFile+"WHERE id = ?", id))
		if err != nil {
			return err
		}
		if !f.isRemovable(ttl, now()) {
			return ErrNotFound
		}
		return deleteFile(ctx, tx, f)
	}))
}

func (f File) isExhausted() bool {
	return f.MaxDownloads > 0 && f.Downloads >= f.MaxDownloads
}

// ExpiryChange says what happens to the expiry of a File.
type ExpiryChange int

const (
	NewExpiry    ExpiryChange = iota // the ExpiryDays from now, or never
	KeepExpiry                       // it still expires when it would have before
	LatestExpiry                     // as late as whoever changes it can choose
)

// ChangeLimits gives new File Limits to a File that user may manage, or fails like
// managedFile. If the new limits are already reached, it is an Expired File from now on. If
// it has been one before, that counts from then: only a File that is revived starts afresh.
//
// If the User Limits of user do not allow the new expiry, the error is a LatestExpiryError.
// They count from the end of the Upload. Keeping the expiry is always possible. If user has
// no such limit, they cannot choose the longest one: then the error is ErrNoLatestExpiry.
//
// For LatestExpiry, shown is the time that user has seen and chosen. If the User Limits have
// changed since, so that it is another one now, that is a LatestExpiryError too: nobody gets
// an expiry that they do not know.
//
// With keepMaxDownloads, the File keeps the maximum number of Downloads that it has when it is
// the turn of this call to write, or none, and the one in limits does not count.
//
// The clock is read when it is the turn of this call to write.
func (s *Store) ChangeLimits(ctx context.Context, user User, id string, limits ChosenLimits, keepMaxDownloads bool, change ExpiryChange, shown time.Time, clock func() time.Time) error {
	return nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error {
		f, err := managedFile(ctx, tx, user, id)
		if err != nil {
			return err
		}
		inForce, err := limitsInForce(ctx, tx, user.ID)
		if err != nil {
			return err
		}
		now, expiresAt := clock(), f.ExpiresAt
		latest, isLimited := inForce.latestExpiry(f)
		switch {
		case change == KeepExpiry:
		case change == LatestExpiry && !isLimited:
			return ErrNoLatestExpiry
		case isLimited && !now.Before(latest):
			return &LatestExpiryError{Latest: latest, IsOver: true}
		case change == LatestExpiry && !shown.Equal(latest):
			return &LatestExpiryError{Latest: latest, HasChanged: true}
		case change == LatestExpiry:
			expiresAt = latest
		default:
			expiresAt = limits.expiry(now)
			if isLimited && (expiresAt.IsZero() || expiresAt.After(latest)) {
				return &LatestExpiryError{Latest: latest}
			}
		}
		maxDownloads := limits.MaxDownloads
		if keepMaxDownloads {
			maxDownloads = f.MaxDownloads
		}
		_, err = changeLimits(ctx, tx, f, maxDownloads, expiresAt, now)
		return err
	}))
}

// changeLimits returns what f has become.
func changeLimits(ctx context.Context, tx *sql.Tx, f File, maxDownloads int64, expiresAt, now time.Time) (File, error) {
	since, wasExpired := f.ExpiredSince(now)
	if !wasExpired {
		since = now
	}
	f.MaxDownloads, f.ExpiresAt = maxDownloads, expiresAt
	f.expiredAt = since
	if _, isExpired := f.ExpiredSince(now); !isExpired {
		f.expiredAt = time.Time{}
	}
	_, err := tx.ExecContext(ctx, "UPDATE files SET expires_at = ?, max_downloads = ?, expired_at = ? WHERE id = ?",
		unixOrNull(f.ExpiresAt), numberOrNull(f.MaxDownloads), unixOrNull(f.expiredAt), f.ID)
	return f, err
}

func timeOrZero(unix sql.NullInt64) time.Time {
	if !unix.Valid {
		return time.Time{}
	}
	return time.Unix(unix.Int64, 0)
}

func unixOrNull(t time.Time) sql.NullInt64 {
	return sql.NullInt64{Int64: t.Unix(), Valid: !t.IsZero()}
}

func numberOrNull(n int64) sql.NullInt64 {
	return sql.NullInt64{Int64: n, Valid: n != 0}
}
