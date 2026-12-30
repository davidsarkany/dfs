package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// DownloadWindow is how long a Recipient can continue a Download after its start.
const DownloadWindow = 24 * time.Hour

// Recipient stands for somebody who downloads one certain File. It must not say who
// that is to anybody who only has the database.
type Recipient [sha256.Size]byte

// StartDownload is called before content of the File f is sent to a Recipient. If their
// Download Window is open, nothing changes. Otherwise it counts a new Download and opens
// a window, unless f is an Expired File. All that is one step, so simultaneous calls
// cannot exceed the maximum number of Downloads.
//
// A Recipient can be known in several ways, the best one first. A new Download is for
// that one. If there can be none, a window of any of them will do.
//
// The clock now is read when it is the turn of this call to write, which can take a while.
// So a Download never starts after the expiry.
//
// It reports whether it has opened a window. If the Recipient must not have the content,
// the error is ErrNotFound.
func (s *Store) StartDownload(ctx context.Context, f File, known []Recipient, now func() time.Time) (isNew bool, err error) {
	// Most requests continue a Download, and need not wait for others that write.
	if isOpen, err := s.HasDownloadWindow(ctx, known[:1], now()); err != nil || isOpen {
		return false, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := now()
		isOpen, err := hasDownloadWindow(ctx, tx, known[:1], now)
		if err != nil || isOpen {
			return err
		}
		// The clock can be set back, but no window may be forgotten by that, see RemovableFrom.
		err = expectRow(ErrNotFound)(tx.ExecContext(ctx, `
			UPDATE files SET downloads = downloads + 1, last_download_at = max(?1, ifnull(last_download_at, 0)),
				expired_at = CASE WHEN downloads + 1 >= max_downloads THEN ?1 END
			WHERE id = ?2 AND (expires_at IS NULL OR expires_at > ?1) AND (max_downloads IS NULL OR downloads < max_downloads)`,
			now.Unix(), f.ID))
		if errors.Is(err, ErrNotFound) {
			if isOpen, err := hasDownloadWindow(ctx, tx, known, now); err != nil || isOpen {
				return err
			}
		}
		if err != nil {
			return err
		}
		isNew = true
		// There can be an old one that has ended.
		_, err = tx.ExecContext(ctx, `
			INSERT INTO download_windows (recipient, started_at) VALUES (?, ?)
			ON CONFLICT (recipient) DO UPDATE SET started_at = excluded.started_at`,
			known[0][:], now.Unix())
		return err
	})
	return isNew && err == nil, err
}

// HasDownloadWindow reports whether the Download Window of a Recipient is open, who can
// be known in several ways.
func (s *Store) HasDownloadWindow(ctx context.Context, known []Recipient, now time.Time) (bool, error) {
	return hasDownloadWindow(ctx, s.db, known, now)
}

func hasDownloadWindow(ctx context.Context, db querier, known []Recipient, now time.Time) (isOpen bool, err error) {
	for _, recipient := range known {
		err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM download_windows WHERE recipient = ? AND started_at > ?)",
			recipient[:], now.Add(-DownloadWindow).Unix()).Scan(&isOpen)
		if err != nil || isOpen {
			return isOpen, err
		}
	}
	return false, nil
}

// ForgetRecipients deletes the Download Windows that have ended.
func (s *Store) ForgetRecipients(ctx context.Context, now time.Time) error {
	// In small steps, because everybody else who writes has to wait meanwhile.
	const step = 1000
	for {
		result, err := s.db.ExecContext(ctx, `DELETE FROM download_windows WHERE recipient IN
			(SELECT recipient FROM download_windows WHERE started_at <= ? LIMIT ?)`,
			now.Add(-DownloadWindow).Unix(), step)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n < step {
			return err
		}
	}
}

const fingerprintKeySize = 32

// FingerprintKey returns the secret with which Recipients are made from IP addresses. It
// is in a file of its own, because there are so few addresses that whoever has it can
// try them all: a copy of the database alone must not be enough for that. Only the
// server may call this, because it creates the key if there is none.
func (s *Store) FingerprintKey() ([]byte, error) {
	path := filepath.Join(s.dataDir, "fingerprint.key")
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != fingerprintKeySize {
			return nil, fmt.Errorf("%s is damaged; without it, the server makes a new one and forgets which Recipients can continue a Download", path)
		}
		return key, os.Chmod(path, 0o600)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, fingerprintKeySize)
	rand.Read(key)
	// Under another name first, so that a crash leaves no incomplete key.
	f, err := os.OpenFile(path+".new", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = f.Write(key)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return nil, err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return nil, err
	}
	return key, syncDir(s.dataDir)
}
