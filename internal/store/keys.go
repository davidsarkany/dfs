package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// What a User can have. Nobody needs more, and a script that goes wrong cannot fill the
// database.
const (
	MaxKeys          = 50
	MaxKeyNameLength = 100 // in characters
)

// keyUseInterval is how exact the last use of an API Key is: it is recorded at most this often.
const keyUseInterval = 5 * time.Minute

var (
	// ErrInvalidKeyName means that an API Key cannot have a name.
	ErrInvalidKeyName = errors.New("not a name for an API Key")
	// ErrTooManyKeys means that a User already has MaxKeys.
	ErrTooManyKeys = errors.New("too many API Keys")
)

// APIKey is what is known about an API Key. Nobody can find out the key itself.
type APIKey struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt time.Time // zero if it was never used
}

// keyIsValid is a condition with the KeyID of a User. It is true for 0, which means that they
// do not use an API Key.
const keyIsValid = "? IN (SELECT 0 UNION ALL SELECT id FROM api_keys)"

// CreateKey gives user a new API Key and also returns the key itself, which is not stored.
// Spaces around the name do not belong to it. It fails with ErrInvalidKeyName or
// ErrTooManyKeys, or with ErrNotAllowed if user has been disabled or deleted.
func (s *Store) CreateKey(ctx context.Context, user User, name string, now time.Time) (k APIKey, key string, err error) {
	name = strings.TrimSpace(name)
	if n := utf8.RuneCountInString(name); n < 1 || n > MaxKeyNameLength || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return APIKey{}, "", ErrInvalidKeyName
	}
	k = APIKey{Name: name, CreatedAt: time.Unix(now.Unix(), 0)}
	key = "dfs_" + rand.Text()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := mayAct(ctx, tx, user); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM api_keys WHERE user_id = ?", user.ID).Scan(&n); err != nil {
			return err
		} else if n >= MaxKeys {
			return ErrTooManyKeys
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO api_keys (user_id, name, key_hash, created_at) VALUES (?, ?, ?, ?)",
			user.ID, k.Name, hashToken(key), k.CreatedAt.Unix())
		if err != nil {
			return err
		}
		k.ID, err = result.LastInsertId()
		return err
	})
	return k, key, nameDiskFull(err)
}

// KeysOf returns all API Keys of user, the oldest first.
func (s *Store) KeysOf(ctx context.Context, user User) ([]APIKey, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id, name, created_at, last_used_at FROM api_keys WHERE user_id = ? ORDER BY id", user.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []APIKey
	for rows.Next() {
		var k APIKey
		var createdAt int64
		var lastUsedAt sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &createdAt, &lastUsedAt); err != nil {
			return nil, err
		}
		k.CreatedAt, k.LastUsedAt = time.Unix(createdAt, 0), timeOrZero(lastUsedAt)
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

// RevokeKey ends an API Key of user for good, or fails with ErrNotFound.
func (s *Store) RevokeKey(ctx context.Context, user User, id int64) error {
	return nameDiskFull(expectRow(ErrNotFound)(s.db.ExecContext(ctx, "DELETE FROM api_keys WHERE id = ? AND user_id = ?", id, user.ID)))
}

// UserOfKey returns the User whom an API Key belongs to, or ErrNotFound. If they are
// disabled, the error is ErrDisabled.
//
// With a key, nobody is an Admin: it acts only on the User's own Files. The User Limits still
// do not apply to an Admin, see limitsInForce.
//
// If isUseDue, the caller should call RecordKeyUse.
func (s *Store) UserOfKey(ctx context.Context, key string, now time.Time) (user User, isUseDue bool, err error) {
	var lastUsedAt int64
	err = s.db.QueryRowContext(ctx, `
		SELECT users.id, username, is_disabled, api_keys.id, ifnull(last_used_at, 0)
		FROM api_keys JOIN users ON users.id = user_id WHERE key_hash = ?`, hashToken(key)).
		Scan(&user.ID, &user.Username, &user.IsDisabled, &user.KeyID, &lastUsedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, false, ErrNotFound
	} else if err == nil && user.IsDisabled {
		return User{}, false, ErrDisabled
	}
	return user, now.Sub(time.Unix(lastUsedAt, 0)) >= keyUseInterval, err
}

// RecordKeyUse records that the API Key of user is in use.
func (s *Store) RecordKeyUse(ctx context.Context, user User, now time.Time) error {
	_, err := s.db.ExecContext(ctx, "UPDATE api_keys SET last_used_at = ? WHERE id = ?", now.Unix(), user.KeyID)
	return err
}
