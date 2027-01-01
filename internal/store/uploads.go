package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// maxNameLength is in characters. No common filesystem allows longer names.
const maxNameLength = 255

var (
	// ErrInvalidName means that a name cannot be the name of a file.
	ErrInvalidName = errors.New("not a filename")
	// ErrCorrupt means that a chunk, or the whole content, is not what its sender has sent.
	ErrCorrupt = errors.New("the content does not match its SHA-256")
	// ErrDiskFull means that there was no room on the disk for a change. What has
	// been recorded before is not affected.
	ErrDiskFull = errors.New("the disk is full")
)

// NoSpaceError means that an Upload was refused because it could fill the disk.
type NoSpaceError struct {
	Available int64 // the size of the largest Upload that would not be refused
}

func (e *NoSpaceError) Error() string {
	return fmt.Sprintf("only %d bytes are available", e.Available)
}

// SourceFile describes a file on a User's computer. If all of it is the same,
// it is taken for the same file.
type SourceFile struct {
	Name       string
	Size       int64
	ModifiedAt int64 // Unix milliseconds
}

// Upload is a File in the making.
type Upload struct {
	ID          string
	OwnerID     int64
	Claim       string // known to whoever started or continued it last
	Name        string
	Size        int64 // of the whole content
	Received    int64 // how much of it is safely on disk
	LastChunkAt time.Time
	Limits      ChosenLimits // as they were chosen; see FileLimits for what applies
	IsSingle    bool         // it is one request, see StartSingle

	PasswordHash string // of the Download Password that the File will have, or empty

	hashState     []byte // of the SHA-256 of the received content
	maxExpiryDays int64  // that its User is allowed, when this was read; 0 if it is not limited
	keyID         int64  // of the API Key that whoever has read this uses, or 0
}

// FileLimits returns the File Limits that the File would get if the Upload ended now. The
// expiry is shortened to what its User is allowed. That can have changed since it was chosen.
func (u Upload) FileLimits() ChosenLimits {
	return UserLimits{MaxExpiryDays: u.maxExpiryDays}.Shorten(u.Limits)
}

// UploadChoice is what a User has chosen for the File that an Upload will be.
type UploadChoice struct {
	Limits     ChosenLimits
	KeepLimits bool // they are only for a new Upload: one that exists keeps its own
	IsDefault  bool // nobody has chosen them, so they can be shortened to what is allowed

	// PasswordHash is that of the Download Password. If it is empty, an Upload that exists
	// keeps what it has.
	//
	// KeepPassword means that the caller has been told that there is a password, and nobody
	// has chosen another one. So one that exists is kept, and PasswordHash is only used if
	// there is none any more.
	PasswordHash string
	KeepPassword bool
}

// passwordFor returns the hash for an Upload or a File that has the hash present, which is
// empty if it has none or does not exist yet. If the caller relies on a password that is
// not there and cannot be set, the error is ErrNotFound.
func (c UploadChoice) passwordFor(present string) (string, error) {
	if present == "" && c.KeepPassword && c.PasswordHash == "" {
		return "", ErrNotFound
	}
	if c.PasswordHash == "" || c.KeepPassword && present != "" {
		return present, nil
	}
	return c.PasswordHash, nil
}

// Capacity is what the server has room for, whoever uploads.
type Capacity struct {
	MaxFileSize int64
	MinFree     int64 // how much of the disk Uploads must leave free
}

// StartUpload starts an Upload of the file src, or continues the one that owner
// has already started. Either way, it has a new claim. The name is kept as it is,
// unless no file can have it: then the error is ErrInvalidName.
//
// The choice is for the File that it will be. Rather than a File without the Download
// Password that the caller relies on, there is none: then nothing changes and the error is
// ErrNotFound.
//
// A new Upload is refused with a TooLargeError or a NoStorageError if the User Limits of
// owner or the server do not allow it. If it would leave less than MinFree bytes free on the
// disk once this and all other Uploads have arrived, the error is a NoSpaceError. An Upload
// that goes on needs nothing that it did not have before, so none of this stops it.
//
// If the User Limits do not allow the expiry that was chosen, the error is an
// ExpiryDaysError.
//
// Whoever wants to go on with an Upload they have had before gives its ID as
// previous. If it has become a File meanwhile, nothing starts and that File is
// returned instead. What was chosen anew then applies to it, but some time has passed since
// the end of the Upload, so the expiry is shortened to the latest that is allowed. If even
// that is over, the expiry stays as it is. And if it has no Download Password and the
// caller relies on one that cannot be set, nothing about the File changes.
//
// Whoever may repeat this, because an answer can get lost, gives the same random
// attempt each time. If its Upload has become a File, that is returned. If neither
// of them exists any more, nothing starts and the error is ErrNotFound, unless the
// attempt has been forgotten, see ForgetAttempts. An empty attempt means that this
// is not repeated.
//
// If owner has been disabled or deleted, or their API Key revoked, the error is ErrNotAllowed.
//
// The clock is read when it is the turn of this call to write.
func (s *Store) StartUpload(ctx context.Context, owner User, src SourceFile, choice UploadChoice, previous, attempt string, capacity Capacity, clock func() time.Time) (Upload, *File, error) {
	u, err := newUpload(owner, NewUploadID(), src.Name, src.Size)
	if err != nil {
		return Upload{}, nil, err
	}
	var finished *File
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := mayAct(ctx, tx, owner); err != nil {
			return err
		}
		allowed, err := limitsInForce(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		now := clock()
		isRepeated := false // then the first time has set everything, and it can have changed since
		if attempt != "" {
			var startedBefore string
			err := tx.QueryRowContext(ctx, "SELECT upload_id FROM upload_attempts WHERE owner_id = ? AND attempt = ?",
				owner.ID, attempt).Scan(&startedBefore)
			if err == nil {
				isRepeated = true
				previous = startedBefore
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if previous != "" {
			f, err := scanFile(tx.QueryRowContext(ctx, selectFile+"WHERE upload_id = ? AND owner_id = ?", previous, owner.ID))
			if err == nil {
				// Without the password that the caller relies on, the File stays exactly as it is.
				// Other limits could bring an Expired File back, and it would not be protected.
				hash, missing := choice.passwordFor(f.PasswordHash)
				if !isRepeated && missing == nil {
					if !choice.KeepLimits {
						limits, err := allowed.chosenFor(choice)
						if err != nil {
							return err
						}
						expiresAt := limits.expiry(now)
						if latest, isLimited := allowed.latestExpiry(f); isLimited && !now.Before(latest) {
							expiresAt = f.ExpiresAt
						} else if isLimited && expiresAt.After(latest) {
							expiresAt = latest
						}
						if f, err = changeLimits(ctx, tx, f, limits.MaxDownloads, expiresAt, now); err != nil {
							return err
						}
					}
					if hash != f.PasswordHash {
						f.PasswordHash = hash
						if _, err := tx.ExecContext(ctx, "UPDATE files SET password_hash = ? WHERE id = ?", hash, f.ID); err != nil {
							return err
						}
					}
				}
				finished = &f
				return recordAttempt(ctx, tx, owner, attempt, previous, now)
			} else if !errors.Is(err, ErrNotFound) {
				return err
			}
		}
		if isRepeated {
			if _, err := scanUpload(tx.QueryRowContext(ctx, selectUpload+"WHERE id = ? AND owner_id = ?", previous, owner.ID)); err != nil {
				return err
			}
		}
		same, err := scanUpload(tx.QueryRowContext(ctx, selectUpload+"WHERE owner_id = ? AND name = ? AND size = ? AND modified_at = ?",
			u.OwnerID, u.Name, u.Size, src.ModifiedAt))
		isNew := errors.Is(err, ErrNotFound)
		if err != nil && !isNew {
			return err
		}
		if isNew {
			modifiedAt := sql.NullInt64{Int64: src.ModifiedAt, Valid: true}
			if u, err = s.insertUpload(ctx, tx, u, modifiedAt, choice, allowed, capacity, now); err != nil {
				return err
			}
			return recordAttempt(ctx, tx, owner, attempt, u.ID, now)
		}
		same.Claim = u.Claim
		if !isRepeated {
			if !choice.KeepLimits {
				if same.Limits, err = allowed.chosenFor(choice); err != nil {
					return err
				}
			}
			if same.PasswordHash, err = choice.passwordFor(same.PasswordHash); err != nil {
				return err
			}
		}
		u = same
		if _, err := tx.ExecContext(ctx, "UPDATE uploads SET claim = ?, expiry_days = ?, max_downloads = ?, password_hash = ? WHERE id = ?",
			u.Claim, numberOrNull(u.Limits.ExpiryDays), numberOrNull(u.Limits.MaxDownloads), textOrNull(u.PasswordHash), u.ID); err != nil {
			return err
		}
		return recordAttempt(ctx, tx, owner, attempt, u.ID, now)
	})
	return u, finished, nameDiskFull(err)
}

// NewUploadID returns an ID that no Upload has or ever had.
func NewUploadID() string { return rand.Text() }

// StartSingle starts an Upload whose whole content comes in the request that is running. It
// is refused like a new one in StartUpload, for the same reasons. Everything else is as with
// other Uploads, but only the caller knows of it: nobody can see, continue or discard it. The
// caller must end it with the last chunk or RemoveSingle.
//
// The caller chooses the ID, so that it can be known as running before it exists.
func (s *Store) StartSingle(ctx context.Context, owner User, id, name string, size int64, choice UploadChoice, capacity Capacity, clock func() time.Time) (Upload, error) {
	u, err := newUpload(owner, id, name, size)
	if err != nil {
		return Upload{}, err
	}
	u.IsSingle = true
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := mayAct(ctx, tx, owner); err != nil {
			return err
		}
		allowed, err := limitsInForce(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		u, err = s.insertUpload(ctx, tx, u, sql.NullInt64{}, choice, allowed, capacity, clock())
		return err
	})
	return u, nameDiskFull(err)
}

// RemoveSingle removes a single request that has not become a File. If there is no such
// Upload any more, the error is ErrNotFound. The caller makes sure that nothing is being
// written.
//
// The content goes first: on a full disk, the database needs that room. If the rest fails,
// this can be called again.
func (s *Store) RemoveSingle(ctx context.Context, u Upload) error {
	if err := s.expectUpload(ctx, u); err != nil {
		return err
	}
	if err := os.Remove(s.contentPath(u.ID)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := syncDir(s.contentDir); err != nil {
		return err
	}
	return nameDiskFull(expectRow(ErrNotFound)(s.db.ExecContext(ctx, "DELETE FROM uploads WHERE id = ? AND modified_at IS NULL", u.ID)))
}

// newUpload returns an Upload that is not recorded yet, or ErrInvalidName.
func newUpload(owner User, id, name string, size int64) (Upload, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") ||
		!utf8.ValidString(name) || utf8.RuneCountInString(name) > maxNameLength {
		return Upload{}, ErrInvalidName
	}
	state, err := sha256.New().(encoding.BinaryMarshaler).MarshalBinary()
	return Upload{ID: id, OwnerID: owner.ID, Claim: rand.Text(), Name: name, Size: size, hashState: state, keyID: owner.KeyID}, err
}

// insertUpload records a new Upload and so reserves its size, or says why it is refused. It
// returns what u has become.
//
// Transactions that write run one after another. So no two Uploads can be promised the same
// space, on the disk or in the User's storage.
func (s *Store) insertUpload(ctx context.Context, tx *sql.Tx, u Upload, modifiedAt sql.NullInt64, choice UploadChoice, allowed UserLimits, capacity Capacity, now time.Time) (Upload, error) {
	if tooLarge := allowed.TooLarge(capacity.MaxFileSize); u.Size > tooLarge.Max {
		return u, tooLarge
	}
	var err error
	if u.Limits, err = allowed.chosenFor(choice); err != nil {
		return u, err
	}
	if u.PasswordHash, err = choice.passwordFor(""); err != nil {
		return u, err
	}
	if err := allowed.checkStorage(ctx, tx, u.OwnerID, u.Size); err != nil {
		return u, err
	}
	available, err := s.availableSpace(ctx, tx, capacity.MinFree)
	if err != nil {
		return u, err
	}
	// Not even an empty file is welcome if the reserve is already in use.
	if available < 0 || u.Size > available {
		return u, &NoSpaceError{Available: max(available, 0)}
	}
	u.LastChunkAt, u.maxExpiryDays = time.Unix(now.Unix(), 0), allowed.MaxExpiryDays
	_, err = tx.ExecContext(ctx, `
		INSERT INTO uploads (id, owner_id, name, size, modified_at, claim, hash_state, last_chunk_at, expiry_days, max_downloads, password_hash)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.OwnerID, u.Name, u.Size, modifiedAt, u.Claim, u.hashState, u.LastChunkAt.Unix(),
		numberOrNull(u.Limits.ExpiryDays), numberOrNull(u.Limits.MaxDownloads), textOrNull(u.PasswordHash))
	return u, err
}

// mayAct fails with ErrNotAllowed if a User has been disabled or deleted, or the API Key
// that they use has been revoked.
func mayAct(ctx context.Context, db querier, user User) error {
	var isAllowed bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND is_disabled = 0) AND "+keyIsValid, user.ID, user.KeyID).Scan(&isAllowed)
	if err == nil && !isAllowed {
		return ErrNotAllowed
	}
	return err
}

// recordAttempt remembers which Upload an attempt has led to, even if it is a File
// by now.
func recordAttempt(ctx context.Context, tx *sql.Tx, owner User, attempt, uploadID string, now time.Time) error {
	if attempt == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx,
		"INSERT INTO upload_attempts (owner_id, attempt, upload_id, started_at) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING",
		owner.ID, attempt, uploadID, now.Unix())
	return err
}

// ForgetAttempts forgets the attempts to start an Upload from before t. If one of
// them is repeated after that, it counts as a new one.
func (s *Store) ForgetAttempts(ctx context.Context, t time.Time) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM upload_attempts WHERE started_at < ?", t.Unix())
	return err
}

// availableSpace is how much more can be uploaded if minFree bytes must be free
// once all Uploads have arrived completely. If they already will not be, it is
// negative.
//
// It counts everything as still to come that is not recorded, even if a part of
// it is already on disk, from a chunk that is arriving or has failed. Such bytes
// are neither free nor recorded, so they count twice. That is at most one chunk
// per Upload, and on the safe side. The size of the content on disk would be no
// better: what counts as arrived could be cut off before the free space is read.
func (s *Store) availableSpace(ctx context.Context, tx *sql.Tx, minFree int64) (int64, error) {
	free, err := s.FreeSpace()
	if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT size - received FROM uploads")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	available := free - minFree
	for available >= 0 && rows.Next() { // no further, or it could overflow
		var toCome int64
		if err := rows.Scan(&toCome); err != nil {
			return 0, err
		}
		available -= toCome
	}
	return available, rows.Err()
}

const (
	uploadColumns = "id, owner_id, claim, name, size, received, hash_state, last_chunk_at, expiry_days, max_downloads, password_hash, modified_at IS NULL, " + maxExpiryDaysInForce
	selectUpload  = "SELECT " + uploadColumns + " FROM uploads "

	// uploadsOfOwner finds what a User knows as their Uploads: all but single requests.
	uploadsOfOwner = "WHERE owner_id = ? AND modified_at IS NOT NULL "

	// unchangedUpload finds an Upload by its ID, how much of it has been received and its
	// claim, unless its User has been disabled or the API Key that they use revoked.
	unchangedUpload = `WHERE id = ? AND received = ? AND claim = ?
		AND EXISTS (SELECT 1 FROM users WHERE users.id = owner_id AND is_disabled = 0) AND ` + keyIsValid
)

// Upload returns an Upload of owner, or ErrNotFound. A finished one is no longer
// an Upload, see FileOfUpload. If owner has been disabled or deleted, or their API Key
// revoked, the error is ErrNotAllowed.
func (s *Store) Upload(ctx context.Context, owner User, id string) (Upload, error) {
	if err := mayAct(ctx, s.db, owner); err != nil {
		return Upload{}, err
	}
	u, err := scanUpload(s.db.QueryRowContext(ctx, selectUpload+uploadsOfOwner+"AND id = ?", owner.ID, id))
	u.keyID = owner.KeyID
	return u, err
}

// UploadsOf returns all Uploads of owner.
func (s *Store) UploadsOf(ctx context.Context, owner User) ([]Upload, error) {
	return queryUploads(ctx, s.db, selectUpload+uploadsOfOwner+"ORDER BY name, id", owner.ID)
}

// UploadsIdleSince returns the Uploads of all Users whose last chunk was
// received before t, and all single requests: only the caller knows which of them are still
// running.
func (s *Store) UploadsIdleSince(ctx context.Context, t time.Time) ([]Upload, error) {
	return queryUploads(ctx, s.db, selectUpload+"WHERE last_chunk_at < ? OR modified_at IS NULL", t.Unix())
}

func queryUploads(ctx context.Context, db querier, query string, args ...any) ([]Upload, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var uploads []Upload
	for rows.Next() {
		u, err := scanUpload(rows)
		if err != nil {
			return nil, err
		}
		uploads = append(uploads, u)
	}
	return uploads, rows.Err()
}

func scanUpload(row interface{ Scan(...any) error }) (Upload, error) {
	var u Upload
	var lastChunkAt int64
	var expiryDays, maxDownloads, maxExpiryDays sql.NullInt64
	var passwordHash sql.NullString
	err := row.Scan(&u.ID, &u.OwnerID, &u.Claim, &u.Name, &u.Size, &u.Received, &u.hashState, &lastChunkAt, &expiryDays, &maxDownloads, &passwordHash, &u.IsSingle, &maxExpiryDays)
	if errors.Is(err, sql.ErrNoRows) {
		return Upload{}, ErrNotFound
	}
	u.LastChunkAt = time.Unix(lastChunkAt, 0)
	u.Limits = ChosenLimits{ExpiryDays: expiryDays.Int64, MaxDownloads: maxDownloads.Int64}
	u.PasswordHash, u.maxExpiryDays = passwordHash.String, maxExpiryDays.Int64
	return u, err
}

// Chunk is the next part of the content of an Upload.
type Chunk struct {
	Content     io.Reader
	SHA256      []byte // of this chunk; if it is nil, nothing is compared
	WholeSHA256 []byte // of the whole content, compared once all of it is there; can be nil too
}

// ReceiveChunk streams the next chunk of u to disk and records it. It returns what u has
// become. The chunk that completes the content turns u into a File, which is returned too; for
// an empty file, that is one empty chunk.
//
// A chunk counts completely or not at all: if there is an error, u is as before, and the next
// chunk overwrites this one. The end of the context does not stop this, because a chunk that has
// arrived counts even if its sender is gone. Only an error of Content does.
//
// The caller makes sure that u is up to date, that chunks of one Upload are not received at the
// same time, and that they do not exceed its size.
//
// If the content does not have an SHA-256 that it should have, the error is ErrCorrupt. If
// content that was already received is no longer on disk, it is ErrContentMissing: the File
// would have a hole in it. If u is no longer as it was read, somebody else has claimed it, its
// User has been disabled or deleted, or the API Key with which it was read has been revoked, it
// is ErrNotFound. If Content cannot be read, it is the error of that.
//
// The clock is read after the content has arrived; for the File, when it is the turn of this
// call to write.
func (s *Store) ReceiveChunk(ctx context.Context, u Upload, chunk Chunk, newID func() string, clock func() time.Time) (next Upload, finished *File, err error) {
	ctx = context.WithoutCancel(ctx)
	next, err = s.writeChunk(ctx, u, chunk.Content, chunk.SHA256)
	if err != nil {
		return u, nil, err
	}
	if next.Received < next.Size {
		next.LastChunkAt = clock()
		if err := s.recordChunk(ctx, u, next); err != nil {
			return u, nil, err
		}
		return next, nil, nil
	}
	whole, err := next.hash()
	if err != nil {
		return u, nil, err
	}
	sum := whole.Sum(nil)
	if chunk.WholeSHA256 != nil && !bytes.Equal(sum, chunk.WholeSHA256) {
		return u, nil, ErrCorrupt
	}
	f, err := s.finishUpload(ctx, u, sum, newID, clock)
	if err != nil {
		return u, nil, err
	}
	return next, &f, nil
}

// writeChunk streams the next chunk of u to disk and returns what u has become.
// It counts only once recordChunk or finishUpload has recorded it. See ReceiveChunk for the
// errors. If u has been deleted together with its User, nothing stays on disk.
func (s *Store) writeChunk(ctx context.Context, u Upload, chunk io.Reader, sum []byte) (Upload, error) {
	whole, err := u.hash()
	if err != nil {
		return u, err
	}
	flags := os.O_WRONLY
	if u.Received == 0 {
		flags |= os.O_CREATE
	}
	f, err := os.OpenFile(s.contentPath(u.ID), flags, 0o600)
	isMissing := errors.Is(err, fs.ErrNotExist)
	if err != nil && !isMissing {
		return u, nameDiskFull(err)
	}
	defer f.Close() // does nothing if there is none
	// From here on, RemoveContent finds the file. But if the Upload was deleted before that,
	// nobody else would ever remove it.
	if err := s.expectUpload(ctx, u); err != nil {
		if u.Received == 0 {
			os.Remove(s.contentPath(u.ID)) // there is nothing in it that counts
		}
		return u, err
	}
	if isMissing {
		return u, ErrContentMissing
	}
	if info, err := f.Stat(); err != nil {
		return u, err
	} else if info.Size() < u.Received {
		return u, fmt.Errorf("%w: %d of %d received bytes are on disk", ErrContentMissing, info.Size(), u.Received)
	}

	content := io.MultiWriter(io.NewOffsetWriter(f, u.Received), whole)
	only := sha256.New()
	if sum != nil {
		content = io.MultiWriter(content, only)
	}
	n, err := io.Copy(content, chunk)
	if err == nil && sum != nil && !bytes.Equal(only.Sum(nil), sum) {
		return u, ErrCorrupt
	}
	if err == nil {
		err = f.Sync()
	}
	if err = nameDiskFull(err); errors.Is(err, ErrDiskFull) {
		// Leave the room to the database: even deleting a File needs some.
		return u, errors.Join(err, f.Truncate(u.Received))
	} else if err != nil {
		return u, err
	}
	if u.Received == 0 {
		if err := syncDir(s.contentDir); err != nil {
			return u, nameDiskFull(err)
		}
	}
	next := u
	next.Received += n
	next.hashState, err = whole.(encoding.BinaryMarshaler).MarshalBinary()
	return next, err
}

// expectUpload fails with ErrNotFound if there is no longer an Upload with the ID of u.
func (s *Store) expectUpload(ctx context.Context, u Upload) error {
	var exists bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM uploads WHERE id = ?)", u.ID).Scan(&exists)
	if err == nil && !exists {
		return ErrNotFound
	}
	return err
}

// hash returns the SHA-256 computation over the received content.
func (u Upload) hash() (hash.Hash, error) {
	h := sha256.New()
	if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(u.hashState); err != nil {
		return nil, fmt.Errorf("continue the SHA-256 of an Upload: %w", err)
	}
	return h, nil
}

// recordChunk records that u has become next, whose content is safely on disk.
func (s *Store) recordChunk(ctx context.Context, u, next Upload) error {
	return nameDiskFull(expectRow(ErrNotFound)(s.db.ExecContext(ctx,
		"UPDATE uploads SET received = ?, hash_state = ?, last_chunk_at = ? "+unchangedUpload,
		next.Received, next.hashState, next.LastChunkAt.Unix(), u.ID, u.Received, u.Claim, u.keyID)))
}

// finishUpload turns u, whose whole content is safely on disk and has the SHA-256 sum, into a
// File. This one transaction decides whether there is a File and working links. The clock is
// read when it is the turn of this call to write, and so are the User Limits that shorten the
// expiry.
func (s *Store) finishUpload(ctx context.Context, u Upload, sum []byte, newID func() string, clock func() time.Time) (File, error) {
	f := File{UploadID: u.ID, OwnerID: u.OwnerID, Name: u.Name, Size: u.Size, SHA256: sum,
		MaxDownloads: u.Limits.MaxDownloads, PasswordHash: u.PasswordHash}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		allowed, err := limitsInForce(ctx, tx, u.OwnerID)
		if err != nil {
			return err
		}
		now := clock()
		f.UploadedAt, f.ExpiresAt = time.Unix(now.Unix(), 0), allowed.Shorten(u.Limits).expiry(now)
		if err := expectRow(ErrNotFound)(tx.ExecContext(ctx,
			"DELETE FROM uploads "+unchangedUpload, u.ID, u.Received, u.Claim, u.keyID)); err != nil {
			return err
		}
		if f.ID, err = reserveID(ctx, tx, newID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO files (id, upload_id, owner_id, name, size, sha256, uploaded_at, expires_at, max_downloads, password_hash)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			f.ID, f.UploadID, f.OwnerID, f.Name, f.Size, f.SHA256, f.UploadedAt.Unix(),
			unixOrNull(f.ExpiresAt), numberOrNull(f.MaxDownloads), textOrNull(f.PasswordHash))
		return err
	})
	return f, nameDiskFull(err)
}

// DiscardUpload ends u, if it is still as it was read. Its content stays on disk
// until RemoveContent. The caller makes sure that no chunk is being written.
// If the disk is too full even for that, the error is ErrDiskFull.
//
// This is for the server's own reasons. If a User asks for it, see DiscardUploadOf.
func (s *Store) DiscardUpload(ctx context.Context, u Upload) error {
	return nameDiskFull(s.inTx(ctx, func(tx *sql.Tx) error { return discardUpload(ctx, tx, u) }))
}

// DiscardUploadOf is DiscardUpload for an Upload of owner, who has asked for it, however
// much has been received. It returns the Upload as it was, or ErrNotFound if there is none.
// If owner has been disabled or deleted, or their API Key revoked, the error is ErrNotAllowed.
func (s *Store) DiscardUploadOf(ctx context.Context, owner User, id string) (u Upload, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := mayAct(ctx, tx, owner); err != nil {
			return err
		}
		var err error
		if u, err = scanUpload(tx.QueryRowContext(ctx, selectUpload+uploadsOfOwner+"AND id = ?", owner.ID, id)); err != nil {
			return err
		}
		return discardUpload(ctx, tx, u)
	})
	return u, nameDiskFull(err)
}

func discardUpload(ctx context.Context, tx *sql.Tx, u Upload) error {
	if err := expectRow(ErrNotFound)(tx.ExecContext(ctx,
		"DELETE FROM uploads WHERE id = ? AND received = ? AND last_chunk_at = ?",
		u.ID, u.Received, u.LastChunkAt.Unix())); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO removals (upload_id) VALUES (?)", u.ID)
	return err
}

// nameDiskFull adds ErrDiskFull to errors that mean it.
func nameDiskFull(err error) error {
	var failure *sqlite.Error
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) || errors.As(err, &failure) &&
		(failure.Code()&0xff == sqlite3.SQLITE_FULL || failure.Code() == sqlite3.SQLITE_IOERR_SHMSIZE) {
		return fmt.Errorf("%w: %w", ErrDiskFull, err)
	}
	return err
}

// reserveID returns a proposal of newID that no File has or ever had.
func reserveID(ctx context.Context, tx *sql.Tx, newID func() string) (string, error) {
	used := errors.New("used")
	for range 100 {
		id := newID()
		err := expectRow(used)(tx.ExecContext(ctx, "INSERT INTO used_ids (id) VALUES (?) ON CONFLICT DO NOTHING", id))
		if !errors.Is(err, used) {
			return id, err
		}
	}
	return "", errors.New("almost all IDs of this length have been used")
}

// NewFileID returns random letters and digits, each equally likely.
func NewFileID(length int) string {
	const characters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	const fair = 256 / len(characters) * len(characters)
	id := make([]byte, 0, length)
	for random := make([]byte, length); len(id) < length; {
		rand.Read(random)
		for _, b := range random {
			if int(b) < fair && len(id) < length {
				id = append(id, characters[int(b)%len(characters)])
			}
		}
	}
	return string(id)
}
