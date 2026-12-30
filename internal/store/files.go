package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// ErrContentMissing means that the content of a File is not on disk, or not all
// of it.
var ErrContentMissing = errors.New("the content is missing")

// File is a completely uploaded item that can be shared.
type File struct {
	ID         string // identifies it in links
	UploadID   string // the Upload it was; never changes and is never used again
	OwnerID    int64
	Name       string // any characters except "/" and NUL; never use it as a path
	Size       int64
	SHA256     []byte // nil if it was uploaded before the server computed it
	UploadedAt time.Time

	// The File Limits. See ExpiredSince for whether they have been reached.
	ExpiresAt    time.Time // zero if there is no expiry
	MaxDownloads int64     // 0 if there is no maximum

	PasswordHash string // of the Download Password; empty if there is none

	Downloads      int64
	LastDownloadAt time.Time // the start of the last Download; zero if there was none

	// Since when it has been an Expired File. Zero if it is not one, or only because
	// ExpiresAt has passed.
	expiredAt time.Time
}

// FileOrder is how to sort a list of Files.
type FileOrder string

const (
	NewestFirst   FileOrder = "uploaded_at DESC, rowid DESC"
	OldestFirst   FileOrder = "uploaded_at, rowid"
	LargestFirst  FileOrder = "size DESC, rowid DESC"
	SmallestFirst FileOrder = "size, rowid"
)

const selectFile = `SELECT id, upload_id, owner_id, name, size, sha256, uploaded_at,
	expires_at, max_downloads, password_hash, downloads, last_download_at, expired_at FROM files `

// File returns the File with an ID, or ErrNotFound.
func (s *Store) File(ctx context.Context, id string) (File, error) {
	return scanFile(s.db.QueryRowContext(ctx, selectFile+"WHERE id = ?", id))
}

// FileOfUpload returns the File that an Upload of owner has become, or
// ErrNotFound.
func (s *Store) FileOfUpload(ctx context.Context, owner User, uploadID string) (File, error) {
	return scanFile(s.db.QueryRowContext(ctx, selectFile+"WHERE upload_id = ? AND owner_id = ?", uploadID, owner.ID))
}

// FilesOf returns all Files of owner.
func (s *Store) FilesOf(ctx context.Context, owner User, order FileOrder) ([]File, error) {
	return queryFiles(ctx, s.db, func(File) bool { return true }, selectFile+"WHERE owner_id = ? ORDER BY "+string(order), owner.ID)
}

func queryFiles(ctx context.Context, db *sql.DB, isWanted func(File) bool, query string, args ...any) ([]File, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var files []File
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		if isWanted(f) {
			files = append(files, f)
		}
	}
	return files, rows.Err()
}

func scanFile(row interface{ Scan(...any) error }) (File, error) {
	var f File
	var uploadedAt int64
	var expiresAt, maxDownloads, lastDownloadAt, expiredAt sql.NullInt64
	var passwordHash sql.NullString
	err := row.Scan(&f.ID, &f.UploadID, &f.OwnerID, &f.Name, &f.Size, &f.SHA256, &uploadedAt,
		&expiresAt, &maxDownloads, &passwordHash, &f.Downloads, &lastDownloadAt, &expiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return File{}, ErrNotFound
	}
	f.UploadedAt = time.Unix(uploadedAt, 0)
	f.ExpiresAt, f.MaxDownloads = timeOrZero(expiresAt), maxDownloads.Int64
	f.PasswordHash = passwordHash.String
	f.LastDownloadAt, f.expiredAt = timeOrZero(lastDownloadAt), timeOrZero(expiredAt)
	return f, err
}

// OpenContent opens the content of f for reading. It fails with
// ErrContentMissing rather than return incomplete content.
func (s *Store) OpenContent(f File) (*os.File, error) {
	content, err := os.Open(s.contentPath(f.UploadID))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrContentMissing
	} else if err != nil {
		return nil, err
	}
	info, err := content.Stat()
	if err == nil && info.Size() != f.Size {
		err = fmt.Errorf("%w: %d of %d bytes are on disk", ErrContentMissing, info.Size(), f.Size)
	}
	if err != nil {
		content.Close()
		return nil, err
	}
	return content, nil
}

// managedFile returns a File that user may manage, because they are its Owner or an Admin, or
// else ErrNotFound. This is also the answer if they have been disabled meanwhile. But if they
// use an API Key, the error is ErrNotAllowed then, or if the key has been revoked.
func managedFile(ctx context.Context, tx *sql.Tx, user User, id string) (File, error) {
	if user.KeyID != 0 {
		if err := mayAct(ctx, tx, user); err != nil {
			return File{}, err
		}
	}
	return scanFile(tx.QueryRowContext(ctx, selectFile+`WHERE id = ? AND EXISTS
		(SELECT 1 FROM users WHERE users.id = ? AND is_disabled = 0 AND (is_admin = 1 OR users.id = owner_id))`, id, user.ID))
}

// SetPassword gives a File the Download Password with this hash, or removes it if the hash
// is empty. If user may not manage the File, it fails like managedFile.
func (s *Store) SetPassword(ctx context.Context, user User, id, hash string) error {
	return nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error {
		f, err := managedFile(ctx, tx, user, id)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE files SET password_hash = ? WHERE id = ?", textOrNull(hash), f.ID)
		return err
	}))
}

func textOrNull(text string) sql.NullString {
	return sql.NullString{String: text, Valid: text != ""}
}

// DeleteFile deletes a File that user may manage, or fails like managedFile. From then on
// its links do not work. Its content stays on disk until RemoveContent. If the disk
// is too full even for that, the error is ErrDiskFull.
func (s *Store) DeleteFile(ctx context.Context, user User, id string) error {
	return nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error {
		f, err := managedFile(ctx, tx, user, id)
		if err != nil {
			return err
		}
		return deleteFile(ctx, tx, f)
	}))
}

func deleteFile(ctx context.Context, tx *sql.Tx, f File) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO removals (upload_id) VALUES (?)", f.UploadID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM files WHERE id = ?", f.ID)
	return err
}

// RemoveContent removes the content of all deleted Files and discarded Uploads
// from the disk. What fails, or is interrupted by a crash, is done by the next
// call.
func (s *Store) RemoveContent(ctx context.Context) error {
	pending, err := s.pendingRemovals(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	var failed error
	var removed []string
	for _, uploadID := range pending {
		if err := os.Remove(s.contentPath(uploadID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = errors.Join(failed, err)
			continue
		}
		removed = append(removed, uploadID)
	}
	if err := syncDir(s.contentDir); err != nil {
		return errors.Join(failed, err)
	}
	for _, uploadID := range removed {
		_, err := s.db.ExecContext(ctx, "DELETE FROM removals WHERE upload_id = ?", uploadID)
		failed = errors.Join(failed, err)
	}
	return failed
}

func (s *Store) pendingRemovals(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT upload_id FROM removals")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []string
	for rows.Next() {
		var uploadID string
		if err := rows.Scan(&uploadID); err != nil {
			return nil, err
		}
		pending = append(pending, uploadID)
	}
	return pending, rows.Err()
}

// FreeSpace is how many bytes can still be written to the disk.
func (s *Store) FreeSpace() (int64, error) {
	var disk syscall.Statfs_t
	if err := syscall.Statfs(s.contentDir, &disk); err != nil {
		return 0, fmt.Errorf("read free space: %w", err)
	}
	return int64(disk.Bavail) * int64(disk.Bsize), nil
}

func (s *Store) contentPath(uploadID string) string {
	return filepath.Join(s.contentDir, uploadID)
}

func contentDirIn(dataDir string) string { return filepath.Join(dataDir, "content") }

// makeContentDir creates the directory for content, if there is none.
func makeContentDir(dataDir string) (string, error) {
	dir := contentDirIn(dataDir)
	if err := os.Mkdir(dir, 0o700); errors.Is(err, fs.ErrExist) {
		return dir, nil
	} else if err != nil {
		return "", err
	}
	return dir, syncDir(dataDir)
}

// syncDir makes sure that new and removed names in dir survive a power failure.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
