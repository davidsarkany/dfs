package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"regexp"
	"time"
)

// A sign-in lasts at least 30 days after its last use. Its use is recorded only
// once per renewalInterval, so that much is added to its lifetime.
const (
	renewalInterval = time.Hour
	SignInLifetime  = 30*24*time.Hour + renewalInterval
)

var (
	// ErrInvalidUsername means that a new username is not acceptable.
	ErrInvalidUsername = errors.New("a username has 1 to 64 characters: English letters, digits, '.', '_', '-' and '@'")
	// ErrAdminExists means that the first Admin has already been created.
	ErrAdminExists = errors.New("an Admin already exists")
	// ErrPasswordChanged means that the password is no longer the one the caller
	// has seen.
	ErrPasswordChanged = errors.New("the password was changed in the meantime")
	// ErrDisabled means that somebody is a Disabled User.
	ErrDisabled = errors.New("the User is disabled")
	// ErrNotAllowed means that somebody has been disabled or deleted, or that the API Key
	// that they use has been revoked, so they must not go on.
	ErrNotAllowed = errors.New("the User was disabled or deleted, or their API Key revoked, in the meantime")
)

var validUsername = regexp.MustCompile(`^[A-Za-z0-9._@-]{1,64}$`)

// User is a person with an account.
type User struct {
	ID           int64
	Username     string
	PasswordHash string
	IsAdmin      bool
	IsDisabled   bool

	KeyID int64 // of the API Key that they use for this request, or 0; see UserOfKey
}

const selectUser = "SELECT users.id, username, password_hash, is_admin, is_disabled FROM users "

// CreateFirstAdmin fails with ErrAdminExists if there is already an Admin. The User Limits
// are kept in case that they become an ordinary User.
func (s *Store) CreateFirstAdmin(ctx context.Context, username, passwordHash string, limits UserLimits) error {
	if !validUsername.MatchString(username) {
		return ErrInvalidUsername
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE is_admin = 1)").Scan(&exists); err != nil {
			return err
		} else if exists {
			return ErrAdminExists
		}
		_, err := insertUser(ctx, tx, username, passwordHash, true, limits)
		return err
	})
}

// insertUser gives a new User an ID that nobody has or ever had, and returns it.
func insertUser(ctx context.Context, tx *sql.Tx, username, passwordHash string, isAdmin bool, limits UserLimits) (int64, error) {
	result, err := tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, is_admin, max_storage, max_file_size, max_expiry_days)
		SELECT 1 + max(id, (SELECT ifnull(max(id), 0) FROM users)), ?, ?, ?, ?, ?, ? FROM last_deleted_user`,
		username, passwordHash, isAdmin, numberOrNull(limits.MaxStorage), numberOrNull(limits.MaxFileSize), numberOrNull(limits.MaxExpiryDays))
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// UserByUsername ignores the difference between upper and lower case.
func (s *Store) UserByUsername(ctx context.Context, username string) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, selectUser+"WHERE username = ?", username))
}

// ResetPassword replaces the password hash of user and ends all their sign-ins.
// It fails with ErrPasswordChanged if that happened since user was read.
func (s *Store) ResetPassword(ctx context.Context, user User, passwordHash string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		return setPassword(ctx, tx, user, passwordHash)
	})
}

// ChangePassword does the same as ResetPassword for the User signed in with
// token, and replaces that sign-in with a new one, whose token it returns. It
// fails with ErrNotFound if the sign-in has ended or expired: a sign-out must
// not be undone by a password change that was already running. Either all of it
// happens or nothing.
func (s *Store) ChangePassword(ctx context.Context, user User, token, passwordHash string, now time.Time) (newToken string, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := expectRow(ErrNotFound)(tx.ExecContext(ctx,
			"DELETE FROM sign_ins WHERE token_hash = ? AND user_id = ? AND last_used_at > ?",
			hashToken(token), user.ID, expiredBy(now))); err != nil {
			return err
		}
		if err := setPassword(ctx, tx, user, passwordHash); err != nil {
			return err
		}
		user.PasswordHash = passwordHash
		newToken, err = signIn(ctx, tx, user, now)
		return err
	})
	return newToken, err
}

// SignIn starts a sign-in and returns its secret token. It fails with
// ErrPasswordChanged if that happened since user was read, so that a sign-in
// with the old password cannot slip in during a password change. If the User is
// disabled, or has just been, it fails with ErrDisabled.
func (s *Store) SignIn(ctx context.Context, user User, now time.Time) (token string, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		// Tidy up here, so that no background job is needed.
		if _, err := tx.ExecContext(ctx, "DELETE FROM sign_ins WHERE last_used_at <= ?", expiredBy(now)); err != nil {
			return err
		}
		token, err = signIn(ctx, tx, user, now)
		return err
	})
	return token, err
}

func (s *Store) inTx(ctx context.Context, do func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func setPassword(ctx context.Context, tx *sql.Tx, user User, passwordHash string) error {
	if err := expectRow(ErrPasswordChanged)(tx.ExecContext(ctx,
		"UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?",
		passwordHash, user.ID, user.PasswordHash)); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM sign_ins WHERE user_id = ?", user.ID)
	return err
}

func signIn(ctx context.Context, tx *sql.Tx, user User, now time.Time) (token string, err error) {
	var isDisabled bool
	err = tx.QueryRowContext(ctx, "SELECT is_disabled FROM users WHERE id = ? AND password_hash = ?", user.ID, user.PasswordHash).Scan(&isDisabled)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	} else if isDisabled {
		return "", ErrDisabled
	}
	token = rand.Text()
	return token, expectRow(ErrPasswordChanged)(tx.ExecContext(ctx, `
		INSERT INTO sign_ins (token_hash, user_id, last_used_at)
		SELECT ?, id, ? FROM users WHERE id = ? AND password_hash = ?`,
		hashToken(token), now.Unix(), user.ID, user.PasswordHash))
}

// SignedInUser returns the User a token belongs to, or ErrNotFound if the
// sign-in has ended or expired.
func (s *Store) SignedInUser(ctx context.Context, token string, now time.Time) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx,
		selectUser+"JOIN sign_ins ON users.id = user_id WHERE token_hash = ? AND last_used_at > ?",
		hashToken(token), expiredBy(now)))
}

// RenewSignIn records that a sign-in is in use. It reports false if that is not
// due yet, or if the sign-in has ended in the meantime.
func (s *Store) RenewSignIn(ctx context.Context, token string, now time.Time) (renewed bool, err error) {
	result, err := s.db.ExecContext(ctx, "UPDATE sign_ins SET last_used_at = ? WHERE token_hash = ? AND last_used_at <= ?",
		now.Unix(), hashToken(token), now.Add(-renewalInterval).Unix())
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

// SignOut ends a sign-in. Ending one that does not exist is not an error.
func (s *Store) SignOut(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM sign_ins WHERE token_hash = ?", hashToken(token))
	return err
}

func expiredBy(now time.Time) int64 {
	return now.Add(-SignInLifetime).Unix()
}

// hashToken needs no salt or slow hash: a token is random and long.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

func scanUser(row *sql.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.IsAdmin, &u.IsDisabled)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// expectRow turns "no row was changed" into the error none.
func expectRow(none error) func(sql.Result, error) error {
	return func(result sql.Result, err error) error {
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return none
		}
		return nil
	}
}
