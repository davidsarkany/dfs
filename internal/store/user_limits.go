package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"time"
)

// MaxUserSize is the most that the two sizes in UserLimits can be, 8192 TB. JavaScript
// knows whole numbers exactly up to this one.
const MaxUserSize = 1 << 53

// UserLimits are what an Admin allows a User. 0 means that there is no such limit.
type UserLimits struct {
	MaxStorage    int64 // of all their Files and the full size of their Uploads
	MaxFileSize   int64
	MaxExpiryDays int64 // from the end of the Upload
}

// TooLargeError means that an Upload was refused because of the size of its file.
type TooLargeError struct {
	Max      int64
	IsOfUser bool // whether it is one of the User Limits, and not that of the server
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("at most %d bytes are allowed", e.Max)
}

// NoStorageError means that an Upload was refused because its User must not store more.
type NoStorageError struct {
	Available int64 // the size of the largest Upload that would not be refused
}

func (e *NoStorageError) Error() string {
	return fmt.Sprintf("only %d bytes of the User's storage are left", e.Available)
}

// ExpiryDaysError means that somebody has chosen more days for an Upload than their User
// Limits allow, or no expiry at all.
type ExpiryDaysError struct {
	Max int64
}

func (e *ExpiryDaysError) Error() string {
	return fmt.Sprintf("the expiry must be at most %d days", e.Max)
}

// LatestExpiryError means that a User cannot give a File an expiry that is later than
// Latest, or none.
type LatestExpiryError struct {
	Latest     time.Time
	IsOver     bool // so they cannot change the expiry at all
	HasChanged bool // they have chosen the latest time, but one that is not the latest any more
}

func (e *LatestExpiryError) Error() string {
	return fmt.Sprintf("the expiry must not be after %v", e.Latest)
}

// ErrNoLatestExpiry means that somebody wants the longest expiry that they can choose, but
// nothing limits it.
var ErrNoLatestExpiry = errors.New("there is no longest expiry")

// maxExpiryDaysInForce is the limit for the User that a row of uploads belongs to.
const maxExpiryDaysInForce = "(SELECT iif(is_admin = 1, NULL, max_expiry_days) FROM users WHERE users.id = owner_id)"

// limitsInForce returns the User Limits that apply to user now. For an Admin, there are
// none. Whoever relies on them must ask in the same transaction: an Admin can change them
// and the role at any time. If user has been deleted, the error is ErrNotFound.
func limitsInForce(ctx context.Context, db querier, userID int64) (UserLimits, error) {
	var isAdmin bool
	limits, err := scanLimits(db.QueryRowContext(ctx, "SELECT is_admin, max_storage, max_file_size, max_expiry_days FROM users WHERE id = ?", userID), &isAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return UserLimits{}, ErrNotFound
	} else if err != nil || isAdmin {
		return UserLimits{}, err
	}
	return limits, nil
}

// scanLimits reads a row whose last columns are the User Limits, and the others into before.
func scanLimits(row interface{ Scan(...any) error }, before ...any) (UserLimits, error) {
	var storage, fileSize, expiryDays sql.NullInt64
	err := row.Scan(append(before, &storage, &fileSize, &expiryDays)...)
	return UserLimits{MaxStorage: storage.Int64, MaxFileSize: fileSize.Int64, MaxExpiryDays: expiryDays.Int64}, err
}

// Allowance is what a User may do now and what they have used of it.
type Allowance struct {
	UserLimits       // that apply; for an Admin, there are none
	Used       int64 // by all Files and Uploads, as it counts for MaxStorage
	Reserved   int64 // the part of Used that is for Uploads, however much of them has arrived
}

// Allowance returns what applies to user now. If they have been deleted, the error is
// ErrNotAllowed.
func (s *Store) Allowance(ctx context.Context, user User) (Allowance, error) {
	limits, err := limitsInForce(ctx, s.db, user.ID)
	if errors.Is(err, ErrNotFound) {
		return Allowance{}, ErrNotAllowed
	} else if err != nil {
		return Allowance{}, err
	}
	used, reserved, err := storageUsed(ctx, s.db, user.ID)
	return Allowance{UserLimits: limits, Used: used, Reserved: reserved}, err
}

// The size of all Files, or of all Uploads, of a row of users. Unlike sum(), total() does not
// fail if no number can hold the result, and cast() then makes it the largest number. It is
// exact up to MaxUserSize, the most that anybody can be allowed.
const (
	filesSize    = "(SELECT cast(total(size) AS INTEGER) FROM files WHERE owner_id = users.id)"
	reservedSize = "(SELECT cast(total(size) AS INTEGER) FROM uploads WHERE owner_id = users.id)"
)

// storageUsed returns how much of their storage a User has used, and how much of that is for
// Uploads.
func storageUsed(ctx context.Context, db querier, userID int64) (used, reserved int64, err error) {
	var files int64
	err = db.QueryRowContext(ctx, "SELECT "+filesSize+", "+reservedSize+" FROM (SELECT ? AS id) AS users", userID).Scan(&files, &reserved)
	return files + min(reserved, math.MaxInt64-files), reserved, err
}

// TooLarge is the error for a file that is larger than the User Limits or the server allow.
// The smaller one of the two applies.
func (l UserLimits) TooLarge(serverMax int64) *TooLargeError {
	if l.MaxFileSize > 0 && l.MaxFileSize < serverMax {
		return &TooLargeError{Max: l.MaxFileSize, IsOfUser: true}
	}
	return &TooLargeError{Max: serverMax}
}

// checkStorage fails with a NoStorageError if there is no room for another Upload.
func (l UserLimits) checkStorage(ctx context.Context, tx *sql.Tx, userID, size int64) error {
	if l.MaxStorage == 0 {
		return nil
	}
	used, _, err := storageUsed(ctx, tx, userID)
	if err != nil {
		return err
	}
	// Whoever is above the limit cannot start even an empty file. That can be, because it may
	// have been lowered.
	if available := l.MaxStorage - used; size > available {
		return &NoStorageError{Available: max(available, 0)}
	}
	return nil
}

// Shorten returns File Limits with an expiry that the User Limits allow: the longest one, if
// the chosen one is longer or never.
func (l UserLimits) Shorten(chosen ChosenLimits) ChosenLimits {
	if l.MaxExpiryDays > 0 && (chosen.ExpiryDays == 0 || chosen.ExpiryDays > l.MaxExpiryDays) {
		chosen.ExpiryDays = l.MaxExpiryDays
	}
	return chosen
}

// chosenFor returns the File Limits for an Upload. What somebody has chosen is never changed
// without telling them: if it is not allowed, the error is an ExpiryDaysError.
func (l UserLimits) chosenFor(choice UploadChoice) (ChosenLimits, error) {
	allowed := l.Shorten(choice.Limits)
	if allowed != choice.Limits && !choice.IsDefault {
		return choice.Limits, &ExpiryDaysError{Max: l.MaxExpiryDays}
	}
	return allowed, nil
}

// latestExpiry returns the latest time at which f can expire, or false if nothing limits it.
func (l UserLimits) latestExpiry(f File) (latest time.Time, isLimited bool) {
	return f.UploadedAt.Add(days(l.MaxExpiryDays)), l.MaxExpiryDays > 0
}

// LongestExpiry is the longest expiry that somebody can choose for a File.
type LongestExpiry struct {
	At     time.Time
	Days   int64 // the largest number of whole days from now; can be 0
	IsOver bool  // it has passed, so they cannot change the expiry
}

// LongestExpiry returns what user can choose for f, or nil if nothing limits them. If they
// have been deleted, the error is ErrNotAllowed.
func (s *Store) LongestExpiry(ctx context.Context, user User, f File, now time.Time) (*LongestExpiry, error) {
	limits, err := limitsInForce(ctx, s.db, user.ID)
	if errors.Is(err, ErrNotFound) {
		return nil, ErrNotAllowed
	}
	latest, isLimited := limits.latestExpiry(f)
	if err != nil || !isLimited {
		return nil, err
	}
	left := latest.Sub(time.Unix(now.Unix(), 0))
	return &LongestExpiry{At: latest, Days: int64(max(left, 0) / days(1)), IsOver: left <= 0}, nil
}

func days(n int64) time.Duration {
	return time.Duration(n) * 24 * time.Hour
}

// SetUserLimits gives another User new User Limits on behalf of admin. It fails like
// changeUser.
func (s *Store) SetUserLimits(ctx context.Context, admin User, id int64, limits UserLimits) error {
	return s.changeUser(ctx, admin, id, func(tx *sql.Tx, _ User) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET max_storage = ?, max_file_size = ?, max_expiry_days = ? WHERE id = ?",
			numberOrNull(limits.MaxStorage), numberOrNull(limits.MaxFileSize), numberOrNull(limits.MaxExpiryDays), id)
		return err
	})
}
