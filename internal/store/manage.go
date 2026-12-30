package store

import (
	"context"
	"database/sql"
	"errors"
)

var (
	// ErrUsernameTaken means that somebody already has a username, perhaps in other case.
	ErrUsernameTaken = errors.New("the username is taken")
	// ErrOneself means that Admins cannot do something to themselves.
	ErrOneself = errors.New("another Admin has to do this")
	// ErrFilesChanged means that a User does not have as many Files as the caller has seen.
	ErrFilesChanged = errors.New("the number of Files has changed in the meantime")
)

// UserSummary is a User and what they have stored.
type UserSummary struct {
	User
	Files        int64
	FilesSize    int64
	Uploads      int64 // the unfinished ones
	ReservedSize int64 // the whole size of those Uploads, however much has arrived

	Limits UserLimits // also those of an Admin, to whom they do not apply
}

const selectSummary = `SELECT id, username, password_hash, is_admin, is_disabled,
	(SELECT count(*) FROM files WHERE owner_id = users.id), ` + filesSize + `,
	(SELECT count(*) FROM uploads WHERE owner_id = users.id), ` + reservedSize + `,
	max_storage, max_file_size, max_expiry_days FROM users `

// Users returns everybody, by username.
func (s *Store) Users(ctx context.Context) ([]UserSummary, error) {
	rows, err := s.db.QueryContext(ctx, selectSummary+"ORDER BY username")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var users []UserSummary
	for rows.Next() {
		u, err := scanSummary(rows)
		if err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// UserByID returns the User with an ID, or ErrNotFound.
func (s *Store) UserByID(ctx context.Context, id int64) (UserSummary, error) {
	return scanSummary(s.db.QueryRowContext(ctx, selectSummary+"WHERE id = ?", id))
}

func scanSummary(row interface{ Scan(...any) error }) (UserSummary, error) {
	var u UserSummary
	var err error
	u.Limits, err = scanLimits(row, &u.ID, &u.Username, &u.PasswordHash, &u.IsAdmin, &u.IsDisabled, &u.Files, &u.FilesSize, &u.Uploads, &u.ReservedSize)
	if errors.Is(err, sql.ErrNoRows) {
		return UserSummary{}, ErrNotFound
	}
	return u, err
}

// CreateUser creates a User or an Admin on behalf of admin, and returns their ID. An Admin
// gets the User Limits too, in case that they become an ordinary User. It fails with
// ErrInvalidUsername or ErrUsernameTaken, or like changeUser.
func (s *Store) CreateUser(ctx context.Context, admin User, username, passwordHash string, isAdmin bool, limits UserLimits) (id int64, err error) {
	if !validUsername.MatchString(username) {
		return 0, ErrInvalidUsername
	}
	err = nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error {
		if err := expectAdmin(ctx, tx, admin); err != nil {
			return err
		}
		_, err := scanUser(tx.QueryRowContext(ctx, selectUser+"WHERE username = ?", username))
		if err == nil {
			return ErrUsernameTaken
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		id, err = insertUser(ctx, tx, username, passwordHash, isAdmin, limits)
		return err
	}))
	return id, err
}

// SetUserPassword does the same as ResetPassword for another User, on behalf of admin. It
// fails like changeUser.
func (s *Store) SetUserPassword(ctx context.Context, admin User, id int64, passwordHash string) error {
	return s.changeUser(ctx, admin, id, func(tx *sql.Tx, user User) error {
		return setPassword(ctx, tx, user, passwordHash)
	})
}

// SetDisabled disables another User on behalf of admin, which ends all their sign-ins, or
// enables them. It fails like changeUser.
func (s *Store) SetDisabled(ctx context.Context, admin User, id int64, isDisabled bool) error {
	return s.changeUser(ctx, admin, id, func(tx *sql.Tx, _ User) error {
		if _, err := tx.ExecContext(ctx, "UPDATE users SET is_disabled = ? WHERE id = ?", isDisabled, id); err != nil || !isDisabled {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM sign_ins WHERE user_id = ?", id)
		return err
	})
}

// SetAdmin makes another User an Admin on behalf of admin, or the reverse. It fails like
// changeUser.
func (s *Store) SetAdmin(ctx context.Context, admin User, id int64, isAdmin bool) error {
	return s.changeUser(ctx, admin, id, func(tx *sql.Tx, _ User) error {
		_, err := tx.ExecContext(ctx, "UPDATE users SET is_admin = ? WHERE id = ?", isAdmin, id)
		return err
	})
}

// DeleteUser deletes another User on behalf of admin, with all their Files and Uploads. It
// returns the IDs of those Files. Their content stays on disk until RemoveContent.
//
// If the User does not have exactly as many Files as expected, it deletes nothing and fails
// with ErrFilesChanged. Otherwise it fails like changeUser.
func (s *Store) DeleteUser(ctx context.Context, admin User, id, expectedFiles int64) (files []string, err error) {
	err = s.changeUser(ctx, admin, id, func(tx *sql.Tx, _ User) error {
		files = nil
		rows, err := tx.QueryContext(ctx, "SELECT id FROM files WHERE owner_id = ?", id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var file string
			if err := rows.Scan(&file); err != nil {
				return err
			}
			files = append(files, file)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if int64(len(files)) != expectedFiles {
			return ErrFilesChanged
		}
		for _, statement := range []string{
			"INSERT INTO removals (upload_id) SELECT upload_id FROM files WHERE owner_id = ?",
			"DELETE FROM files WHERE owner_id = ?",
			"INSERT INTO removals (upload_id) SELECT id FROM uploads WHERE owner_id = ?",
			"DELETE FROM uploads WHERE owner_id = ?",
			"DELETE FROM upload_attempts WHERE owner_id = ?",
			"UPDATE last_deleted_user SET id = max(id, ?)",
			"DELETE FROM users WHERE id = ?", // and with it, the sign-ins and API Keys
		} {
			if _, err := tx.ExecContext(ctx, statement, id); err != nil {
				return err
			}
		}
		return nil
	})
	return files, err
}

// changeUser runs do in a transaction, for the User with an ID. That must be somebody else
// than admin, or the error is ErrOneself. So there is always an Admin left who is not
// disabled: admin. If they no longer are one, or there is no such User, the error is
// ErrNotFound. If the disk is too full, it is ErrDiskFull.
func (s *Store) changeUser(ctx context.Context, admin User, id int64, do func(tx *sql.Tx, user User) error) error {
	if id == admin.ID {
		return ErrOneself
	}
	return nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error {
		if err := expectAdmin(ctx, tx, admin); err != nil {
			return err
		}
		user, err := scanUser(tx.QueryRowContext(ctx, selectUser+"WHERE id = ?", id))
		if err != nil {
			return err
		}
		return do(tx, user)
	}))
}

// expectAdmin fails with ErrNotFound if user is no longer an Admin, or has been disabled or
// deleted: for everybody else, there is nothing to manage.
func expectAdmin(ctx context.Context, tx *sql.Tx, user User) error {
	var isAdmin bool
	err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND is_admin = 1 AND is_disabled = 0)", user.ID).Scan(&isAdmin)
	if err == nil && !isAdmin {
		return ErrNotFound
	}
	return err
}
