package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// SnapshotKind says why a Snapshot was taken.
type SnapshotKind string

const (
	Daily           SnapshotKind = "daily"
	OnDemand        SnapshotKind = "on-demand"
	BeforeMigration SnapshotKind = "before-migration"
	BeforeRestore   SnapshotKind = "before-restore"
)

const (
	// keptSnapshots is how many there are of each kind. So no kind pushes out another.
	keptSnapshots = 7
	// snapshotInterval is how old the last daily one can become.
	snapshotInterval = 24 * time.Hour
)

// Snapshot is a consistent copy of the database, without the Download Windows and sign-ins. The
// content of Files is not in it.
type Snapshot struct {
	Name    string
	Kind    SnapshotKind
	TakenAt time.Time
	Size    int64

	// number tells those apart that were taken in the same second. It begins with 1.
	number int
}

const snapshotTime = "20060102-150405" // UTC

var snapshotName = regexp.MustCompile(`^(daily|on-demand|before-migration|before-restore)-([0-9]{8}-[0-9]{6})(-[1-9][0-9]{0,5})?\.db$`)

// parseSnapshot reads the name of a Snapshot. Every other name is none of our business.
func parseSnapshot(name string) (Snapshot, bool) {
	parts := snapshotName.FindStringSubmatch(name)
	if parts == nil {
		return Snapshot{}, false
	}
	at, err := time.Parse(snapshotTime, parts[2])
	number := 1
	if parts[3] != "" {
		number, _ = strconv.Atoi(parts[3][1:])
	}
	s := newSnapshot(SnapshotKind(parts[1]), at, number)
	return s, err == nil && s.Name == name
}

func newSnapshot(kind SnapshotKind, at time.Time, number int) Snapshot {
	at = at.UTC().Truncate(time.Second)
	name := string(kind) + "-" + at.Format(snapshotTime)
	if number > 1 {
		name += "-" + strconv.Itoa(number)
	}
	return Snapshot{Name: name + ".db", Kind: kind, TakenAt: at, number: number}
}

func snapshotDir(dataDir string) string { return filepath.Join(dataDir, "snapshots") }

func snapshotPath(dataDir string, s Snapshot) string {
	return filepath.Join(snapshotDir(dataDir), s.Name)
}

// Snapshots returns those in dataDir, the newest one first.
func Snapshots(dataDir string) ([]Snapshot, error) {
	entries, err := os.ReadDir(snapshotDir(dataDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var snapshots []Snapshot
	for _, entry := range entries {
		s, ok := parseSnapshot(entry.Name())
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) { // a newer one has just taken its place
			continue
		} else if err != nil {
			return nil, err
		}
		s.Size = info.Size()
		snapshots = append(snapshots, s)
	}
	slices.SortFunc(snapshots, func(a, b Snapshot) int {
		if c := b.TakenAt.Compare(a.TakenAt); c != 0 {
			return c
		} else if a.number != b.number {
			return b.number - a.number
		}
		return strings.Compare(a.Name, b.Name)
	})
	return snapshots, nil
}

// IsUsable returns nil if this program can restore a Snapshot, as far as that can be told
// without reading all of it. Otherwise it is a NewerError or ErrDamaged.
func (s Snapshot) IsUsable(ctx context.Context, dataDir string) error {
	version, err := schemaVersion(ctx, snapshotPath(dataDir, s))
	if err == nil && version == 0 {
		return ErrDamaged
	} else if err == nil && version > latestVersion {
		return &NewerError{version, latestVersion}
	}
	return err
}

// These files are there while a Snapshot is being written, or after a crash until the next one or
// the next start of the server. The first copy still has what is not in Snapshots, so it is in
// the data directory: people copy the one with the Snapshots, whole and at any time.
const (
	scratchName       = databaseName + ".scratch"
	newSnapshotName   = ".snapshot-new.tmp" // in the directory of the Snapshots, which can be another disk
	scratchNameSuffix = "-journal"          // SQLite may put it behind a name
)

func scratchPaths(dataDir string) (paths []string) {
	for _, path := range []string{filepath.Join(dataDir, scratchName), filepath.Join(snapshotDir(dataDir), newSnapshotName)} {
		paths = append(paths, path, path+scratchNameSuffix)
	}
	return paths
}

// removeScratch removes what a crash has left, unless somebody is taking a Snapshot. Then it is
// in use, or that one has already removed it.
func removeScratch(dataDir string) error {
	isThere := func(path string) bool {
		_, err := os.Lstat(path)
		return !errors.Is(err, fs.ErrNotExist)
	}
	if !slices.ContainsFunc(scratchPaths(dataDir), isThere) {
		return nil
	}
	unlock, err := tryLockSnapshots(dataDir)
	if err != nil || unlock == nil {
		return err
	}
	defer unlock()
	return removeAll(scratchPaths(dataDir))
}

func removeAll(paths []string) (failed error) {
	for _, path := range paths {
		failed = errors.Join(failed, removeIfThere(path))
	}
	return failed
}

// pendingSuffix is behind the name of a Snapshot before migrations until they have succeeded. If
// they do not, it must not push out one that is of use. Then the next one from the same database
// takes its place, see takePending.
const pendingSuffix = ".pending"

// keptSuffix is for those about which a restore could not decide. Nobody but a person does
// anything with them, see settleForRestore.
const keptSuffix = ".kept"

// lockSnapshots makes sure that nobody else changes the Snapshots until unlock. Several processes
// can want to at once. It removes what a crash has left, and creates the directory if there is
// none.
func lockSnapshots(ctx context.Context, dataDir string) (unlock func(), err error) {
	l, err := openSnapshots(dataDir)
	if err != nil {
		return nil, err
	}
	if err := l.wait(ctx, syscall.LOCK_EX, time.Minute, errors.New("another Snapshot is still being taken")); err != nil {
		l.release()
		return nil, err
	}
	if err := removeAll(scratchPaths(dataDir)); err != nil {
		l.release()
		return nil, err
	}
	return l.release, nil
}

// tryLockSnapshots is lockSnapshots without waiting, and removes nothing. If somebody else has the
// lock, unlock is nil.
func tryLockSnapshots(dataDir string) (unlock func(), err error) {
	l, err := openSnapshots(dataDir)
	if err != nil {
		return nil, err
	}
	if isFree, err := l.try(syscall.LOCK_EX); err != nil || !isFree {
		l.release()
		return nil, err
	}
	return l.release, nil
}

// openSnapshots opens the directory, which is the lock too.
func openSnapshots(dataDir string) (lock, error) {
	dir := snapshotDir(dataDir)
	if err := os.Mkdir(dir, 0o700); err == nil {
		if err := syncDir(dataDir); err != nil {
			return lock{}, err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return lock{}, err
	} else if err := os.Chmod(dir, 0o700); err != nil { // as after a careless copy
		return lock{}, err
	}
	return openLock(dir, os.O_RDONLY)
}

// addSnapshot lets write put a Snapshot at a path, and then gives it its name with the suffix. If
// write fails, nothing stays. The caller has called lockSnapshots.
func addSnapshot(dataDir string, kind SnapshotKind, now time.Time, suffix string, write func(scratch, path string) error) (Snapshot, error) {
	dir := snapshotDir(dataDir)
	scratch, path := filepath.Join(dataDir, scratchName), filepath.Join(dir, newSnapshotName)
	defer os.Remove(scratch)
	defer os.Remove(path) // there is none if it has succeeded
	if err := write(scratch, path); err != nil {
		return Snapshot{}, err
	}
	s, err := nextSnapshot(dataDir, kind, now)
	if err != nil {
		return Snapshot{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Snapshot{}, err
	}
	s.Size = info.Size()
	if err := os.Rename(path, snapshotPath(dataDir, s)+suffix); err != nil {
		return Snapshot{}, err
	}
	return s, syncDir(dir)
}

// nextSnapshot returns one with a name that neither a Snapshot nor a pending one has.
func nextSnapshot(dataDir string, kind SnapshotKind, at time.Time) (Snapshot, error) {
	s := newSnapshot(kind, at, 1)
	present, err := Snapshots(dataDir)
	if err != nil {
		return Snapshot{}, err
	}
	pending, err := pendingSnapshots(dataDir)
	if err != nil {
		return Snapshot{}, err
	}
	for _, other := range slices.Concat(present, pending) {
		if other.Kind == kind && other.TakenAt.Equal(s.TakenAt) && other.number >= s.number {
			s = newSnapshot(kind, at, other.number+1)
		}
	}
	return s, nil
}

// rotateSnapshots removes the oldest Snapshots of a kind, if there are too many. The caller has
// called lockSnapshots.
//
// If the clock was in the future and is right again, those from that time are not the newest
// ones, although their names say so. They go first, or every new one would.
func rotateSnapshots(dataDir string, kind SnapshotKind, now time.Time) error {
	snapshots, err := Snapshots(dataDir)
	if err != nil {
		return err
	}
	snapshots = slices.DeleteFunc(snapshots, func(s Snapshot) bool { return s.Kind != kind })
	slices.SortStableFunc(snapshots, func(a, b Snapshot) int {
		switch isLate := a.TakenAt.After(now); {
		case isLate == b.TakenAt.After(now):
			return 0
		case isLate:
			return 1
		}
		return -1
	})
	var failed error
	for i := keptSnapshots; i < len(snapshots); i++ {
		failed = errors.Join(failed, removeIfThere(snapshotPath(dataDir, snapshots[i])))
	}
	if len(snapshots) > keptSnapshots {
		failed = errors.Join(failed, syncDir(snapshotDir(dataDir)))
	}
	return failed
}

// rotateAll calls rotateSnapshots for every kind: a restore that was interrupted after its
// decision has not done it. If somebody is taking a Snapshot, it does nothing, and the next start
// of the server tries again.
func rotateAll(dataDir string) error {
	snapshots, err := Snapshots(dataDir)
	if err != nil {
		return err
	}
	count := map[SnapshotKind]int{}
	for _, s := range snapshots {
		count[s.Kind]++
	}
	var failed error
	for kind, n := range count {
		if n <= keptSnapshots {
			continue
		}
		unlock, err := tryLockSnapshots(dataDir)
		if err != nil || unlock == nil {
			return errors.Join(failed, err)
		}
		failed = errors.Join(failed, rotateSnapshots(dataDir, kind, time.Now()))
		unlock()
	}
	return failed
}

// TakeSnapshot takes a Snapshot while everything goes on. If it fails, no older one is removed.
//
// It asks the clock only after lockSnapshots, which can wait for another Snapshot: with a time from
// before, that one would be from the future, and rotateSnapshots would remove it.
func (s *Store) TakeSnapshot(ctx context.Context, kind SnapshotKind, clock func() time.Time) (Snapshot, error) {
	unlock, err := lockSnapshots(ctx, s.dataDir)
	if err != nil {
		return Snapshot{}, nameDiskFull(err)
	}
	defer unlock()
	return s.takeSnapshot(ctx, kind, clock())
}

func (s *Store) takeSnapshot(ctx context.Context, kind SnapshotKind, now time.Time) (Snapshot, error) {
	taken, err := addSnapshot(s.dataDir, kind, now, "", func(scratch, path string) error {
		return writeSnapshot(ctx, s.db, scratch, path)
	})
	if err != nil {
		return Snapshot{}, nameDiskFull(err)
	}
	if err := rotateSnapshots(s.dataDir, kind, now); err != nil {
		return taken, fmt.Errorf("the Snapshot %s has been taken, but an older one cannot be removed: %w", taken.Name, err)
	}
	return taken, nil
}

// TakeDailySnapshot takes a daily Snapshot if the last one is old enough. Otherwise it returns
// nil. One from the future does not count: its time was wrong. It asks the clock again when
// TakeSnapshot would.
func (s *Store) TakeDailySnapshot(ctx context.Context, clock func() time.Time) (*Snapshot, error) {
	if isDue, err := isDailyDue(s.dataDir, clock()); err != nil || !isDue {
		return nil, err
	}
	unlock, err := lockSnapshots(ctx, s.dataDir)
	if err != nil {
		return nil, nameDiskFull(err)
	}
	defer unlock()
	taken, err := s.takeSnapshot(ctx, Daily, clock())
	if err != nil {
		return nil, err
	}
	return &taken, nil
}

func isDailyDue(dataDir string, now time.Time) (bool, error) {
	snapshots, err := Snapshots(dataDir)
	return !slices.ContainsFunc(snapshots, func(s Snapshot) bool {
		return s.Kind == Daily && !s.TakenAt.After(now) && now.Sub(s.TakenAt) < snapshotInterval
	}), err
}

// takePending takes the Snapshot before migrations. It counts only after settlePending.
//
// Since it is whole, the database is too. So those from earlier attempts with the same version are
// of no use any more and are removed. A server that is killed again and again while it migrates
// has only one.
func takePending(ctx context.Context, dataDir string, db *sql.DB, version int, now time.Time) (Snapshot, error) {
	unlock, err := lockSnapshots(ctx, dataDir)
	if err != nil {
		return Snapshot{}, err
	}
	defer unlock()
	earlier, err := pendingSnapshots(dataDir)
	if err != nil {
		return Snapshot{}, err
	}
	taken, err := addSnapshot(dataDir, BeforeMigration, now, pendingSuffix, func(scratch, path string) error {
		return writeSnapshot(ctx, db, scratch, path)
	})
	if err != nil {
		return Snapshot{}, err
	}
	for _, s := range earlier {
		path := snapshotPath(dataDir, s) + pendingSuffix
		if before, err := schemaVersion(ctx, path); err != nil || before != version {
			continue // settlePending says what is wrong with it
		} else if err := removeIfThere(path); err != nil {
			return Snapshot{}, err
		}
	}
	return taken, syncDir(snapshotDir(dataDir))
}

// pendingSnapshots returns those that settlePending has to decide about. Only their names are
// known.
func pendingSnapshots(dataDir string) (pending []Snapshot, err error) {
	entries, err := os.ReadDir(snapshotDir(dataDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, entry := range entries {
		name, isPending := strings.CutSuffix(entry.Name(), pendingSuffix)
		if s, ok := parseSnapshot(name); isPending && ok && s.Kind == BeforeMigration {
			pending = append(pending, s)
		}
	}
	return pending, nil
}

// settlePending decides about the Snapshots before migrations that are older than the database,
// whose version it gets: the migrations have succeeded. Each is checked, and then it is one like
// the others. It can be the only way back, so if it is damaged or cannot be read, it stays as it
// is and pushes out nothing. The error says so.
//
// The same version does not say that one is of no use: the rest of the database can be damaged.
// That is for takePending to decide.
//
// The caller owns the database or is the server.
func settlePending(ctx context.Context, dataDir string, version int) error {
	if pending, err := pendingSnapshots(dataDir); err != nil || len(pending) == 0 {
		return err
	}
	unlock, err := lockSnapshots(ctx, dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	pending, err := pendingSnapshots(dataDir)
	if err != nil {
		return err
	}
	var failed error
	hasNew := false
	for _, s := range pending {
		path := snapshotPath(dataDir, s) + pendingSuffix
		before, err := schemaVersion(ctx, path)
		if err == nil && before >= version {
			continue
		}
		if err == nil {
			_, err = checkDatabase(ctx, path) // also if there is no version in it
		}
		if err == nil {
			err = publishPending(dataDir, s)
			hasNew = hasNew || err == nil
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("the Snapshot from before an upgrade stays as %s: %w", s.Name+pendingSuffix, err))
		}
	}
	failed = errors.Join(failed, syncDir(snapshotDir(dataDir)))
	if hasNew {
		failed = errors.Join(failed, rotateSnapshots(dataDir, BeforeMigration, time.Now()))
	}
	return failed
}

// settleForRestore leaves no Snapshot pending: after a restore, the version of the database says
// nothing about migrations before it. Those that are whole are like the others from then on. The
// rest gets another name, and doubts say which and why. It removes nothing, and the caller has to
// call rotateSnapshots at the end.
func settleForRestore(ctx context.Context, dataDir string) (doubts, err error) {
	if pending, err := pendingSnapshots(dataDir); err != nil || len(pending) == 0 {
		return nil, err
	}
	unlock, err := lockSnapshots(ctx, dataDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	pending, err := pendingSnapshots(dataDir)
	if err != nil {
		return nil, err
	}
	for _, s := range pending {
		path := snapshotPath(dataDir, s)
		_, why := checkDatabase(ctx, path+pendingSuffix)
		if ctx.Err() != nil { // that says nothing about it
			return doubts, ctx.Err()
		} else if why == nil {
			if err := publishPending(dataDir, s); err != nil {
				return doubts, err
			}
			continue
		}
		name := s.Name + keptSuffix
		for n := 2; ; n++ {
			if _, err := os.Lstat(filepath.Join(snapshotDir(dataDir), name)); errors.Is(err, fs.ErrNotExist) {
				break
			} else if err != nil {
				return doubts, err
			}
			name = fmt.Sprintf("%s%s-%d", s.Name, keptSuffix, n)
		}
		if err := os.Rename(path+pendingSuffix, filepath.Join(snapshotDir(dataDir), name)); err != nil {
			return doubts, err
		}
		doubts = errors.Join(doubts, fmt.Errorf("a Snapshot from before an upgrade cannot be used and is now %s, which DFS never touches again: %w", name, why))
	}
	return doubts, syncDir(snapshotDir(dataDir))
}

// publishPending gives a pending Snapshot its name. The caller has checked it.
func publishPending(dataDir string, s Snapshot) error {
	published := s
	if _, err := os.Lstat(snapshotPath(dataDir, s)); err == nil { // only if somebody has put it there
		if published, err = nextSnapshot(dataDir, s.Kind, s.TakenAt); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Rename(snapshotPath(dataDir, s)+pendingSuffix, snapshotPath(dataDir, published))
}

// removePending removes a Snapshot before migrations that have failed.
func removePending(ctx context.Context, dataDir string, s Snapshot) error {
	unlock, err := lockSnapshots(ctx, dataDir)
	if err != nil {
		return err
	}
	defer unlock()
	return errors.Join(removeIfThere(snapshotPath(dataDir, s)+pendingSuffix), syncDir(snapshotDir(dataDir)))
}

func removeIfThere(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
