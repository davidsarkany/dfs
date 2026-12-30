package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

// IsMissing reports whether f is a Missing File: its content is not on disk, or not all of it.
// Nobody records that, so it is always the present state. If f has been deleted since it was
// read, the error is ErrNotFound: then the content is gone too, but nothing is wrong.
func (s *Store) IsMissing(ctx context.Context, f File) (bool, error) {
	if s.hasContent(f) {
		return false, nil
	}
	_, err := s.File(ctx, f.ID)
	return err == nil, err
}

func (s *Store) hasContent(f File) bool {
	info, err := os.Stat(s.contentPath(f.UploadID))
	return err == nil && info.Mode().IsRegular() && info.Size() == f.Size
}

// ContentCheck says where database and disk differ.
type ContentCheck struct {
	Missing       []File // the first Missing Files, at most as many as was asked for
	MissingNumber int    // of all of them
	MissingSize   int64
	Uploads       int // that cannot go on, because not all that has been received is there
	Unrecorded    UnrecordedContent
}

// CheckContent compares the existence and the size of all content with the database. It changes
// nothing. No File may be deleted meanwhile, or it could look like a Missing File.
//
// If the disk with the content is not there, all Files are missing. So it does not keep them all.
func (s *Store) CheckContent(ctx context.Context, maxMissing int) (check ContentCheck, err error) {
	if check.Unrecorded, err = s.FindUnrecorded(ctx); err != nil {
		return check, err
	}
	check.Missing, err = queryFiles(ctx, s.db, func(f File) bool {
		if s.hasContent(f) {
			return false
		}
		check.MissingNumber++
		check.MissingSize += f.Size
		return check.MissingNumber <= maxMissing
	}, selectFile+"ORDER BY rowid")
	if err != nil {
		return check, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, received FROM uploads WHERE received > 0")
	if err != nil {
		return check, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var received int64
		if err := rows.Scan(&id, &received); err != nil {
			return check, err
		}
		if info, err := os.Stat(s.contentPath(id)); err != nil || info.Size() < received {
			check.Uploads++
		}
	}
	return check, rows.Err()
}

// UnrecordedContent is content that belongs to nothing in the database, typically after a
// restore.
type UnrecordedContent struct {
	Size   int64 // of all of it
	Others int   // how many other things are in the directory, which are not from DFS

	names []string
}

// Number is how many Files or Uploads it was.
func (u UnrecordedContent) Number() int { return len(u.names) }

// contentName matches the names that content has, see NewUploadID.
var contentName = regexp.MustCompile("^[A-Z2-7]{26}$")

// isContent reports whether something in the directory for content is from DFS.
func isContent(entry fs.DirEntry) bool {
	return entry.Type().IsRegular() && contentName.MatchString(entry.Name())
}

// FindUnrecorded looks for content without a record, also while a server is running.
//
// The order is important. Content comes into being only after its Upload has been recorded, and
// an Upload becomes a File, or something to be removed, in one transaction. So if content that
// was in the directory has no record afterwards, it has lost it for good: an ID is never used
// again, and nobody restores a Snapshot while this Store is open.
func (s *Store) FindUnrecorded(ctx context.Context) (UnrecordedContent, error) {
	var found UnrecordedContent
	entries, err := os.ReadDir(s.contentDir)
	if err != nil {
		return found, err
	}
	unrecorded := map[string]bool{}
	for _, entry := range entries {
		if isContent(entry) {
			unrecorded[entry.Name()] = true
		} else {
			found.Others++
		}
	}
	// One statement, so that nothing can move from one table to another meanwhile.
	rows, err := s.db.QueryContext(ctx, "SELECT upload_id FROM files UNION ALL SELECT id FROM uploads UNION ALL SELECT upload_id FROM removals")
	if err != nil {
		return found, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return found, err
		}
		delete(unrecorded, id)
	}
	if err := rows.Err(); err != nil {
		return found, err
	}
	for name := range unrecorded {
		info, err := os.Lstat(s.contentPath(name))
		if errors.Is(err, fs.ErrNotExist) { // the server has just removed it
			continue
		} else if err != nil {
			return found, err
		}
		found.names = append(found.names, name)
		found.Size += info.Size()
	}
	return found, nil
}

// DeleteUnrecorded deletes what FindUnrecorded has found, and returns how much that was. What
// fails does not keep it from deleting the rest.
func (s *Store) DeleteUnrecorded(found UnrecordedContent) (deleted UnrecordedContent, err error) {
	for _, name := range found.names {
		path := filepath.Join(s.contentDir, name)
		info, failure := os.Lstat(path)
		if failure == nil {
			failure = os.Remove(path)
		}
		if errors.Is(failure, fs.ErrNotExist) {
			continue
		} else if failure != nil {
			err = errors.Join(err, failure)
			continue
		}
		deleted.names = append(deleted.names, name)
		deleted.Size += info.Size()
	}
	return deleted, errors.Join(err, syncDir(s.contentDir))
}
