package store

import (
	"database/sql"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"
)

const day = 24 * time.Hour

// noon is when the tests take place. The records have whole seconds.
var noon = time.Unix(1_800_000_000, 0)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func testStore(t *testing.T) *Store {
	t.Helper()
	s := must(Open(t.Context(), t.TempDir(), slog.New(slog.DiscardHandler)))
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func (s *Store) addTestUser(t *testing.T, username string, isAdmin bool, limits UserLimits) User {
	t.Helper()
	err := s.inTx(t.Context(), func(tx *sql.Tx) error {
		_, err := insertUser(t.Context(), tx, username, "hash", isAdmin, limits)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return must(s.UserByUsername(t.Context(), username))
}

// addTestFile records f without any content. Its ID is that of its Upload too.
func (s *Store) addTestFile(t *testing.T, owner User, f File) {
	t.Helper()
	err := s.inTx(t.Context(), func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO used_ids (id) VALUES (?)", f.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(t.Context(), `
			INSERT INTO files (id, upload_id, owner_id, name, size, uploaded_at, expires_at, max_downloads, downloads, last_download_at, expired_at)
			VALUES (?1, ?1, ?2, ?1, ?3, ?4, ?5, ?6, ?7, ?8, ?9)`,
			f.ID, owner.ID, f.Size, f.UploadedAt.Unix(), unixOrNull(f.ExpiresAt), numberOrNull(f.MaxDownloads), f.Downloads,
			unixOrNull(f.LastDownloadAt), unixOrNull(f.expiredAt))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestExpiryOfChosenLimits(t *testing.T) {
	// The part of a second does not count, because the database does not keep it.
	now := noon.Add(999 * time.Millisecond)
	for days, want := range map[int64]time.Time{
		0:             {},
		1:             noon.Add(day),
		MaxExpiryDays: noon.Add(MaxExpiryDays * day),
	} {
		if got := (ChosenLimits{ExpiryDays: days}).expiry(now); !got.Equal(want) {
			t.Errorf("%d days: %v, want %v", days, got, want)
		}
	}
}

func TestExpiredSince(t *testing.T) {
	earlier, later := noon.Add(-time.Hour), noon.Add(time.Hour)
	for name, c := range map[string]struct {
		file File
		want time.Time // zero if it is not an Expired File
	}{
		"no File Limits":                   {File{Downloads: 5}, time.Time{}},
		"both limits are not reached":      {File{ExpiresAt: later, MaxDownloads: 2, Downloads: 1}, time.Time{}},
		"a nanosecond before the expiry":   {File{ExpiresAt: noon.Add(1)}, time.Time{}},
		"at the expiry":                    {File{ExpiresAt: noon}, noon},
		"after the expiry":                 {File{ExpiresAt: earlier}, earlier},
		"the last Download":                {File{MaxDownloads: 2, Downloads: 2, expiredAt: earlier}, earlier},
		"more Downloads than a new limit":  {File{MaxDownloads: 2, Downloads: 3, expiredAt: earlier}, earlier},
		"the last Download, then the date": {File{ExpiresAt: noon, MaxDownloads: 1, Downloads: 1, expiredAt: earlier}, earlier},
		"the date, then a lower maximum":   {File{ExpiresAt: earlier, MaxDownloads: 1, Downloads: 1, expiredAt: noon}, earlier},
		"the last Download, before a date": {File{ExpiresAt: later, MaxDownloads: 1, Downloads: 1, expiredAt: earlier}, earlier},
	} {
		t.Run(name, func(t *testing.T) {
			got, isExpired := c.file.ExpiredSince(noon)
			if !got.Equal(c.want) || isExpired == c.want.IsZero() {
				t.Errorf("got %v, %v, want %v", got, isExpired, c.want)
			}
		})
	}
}

func TestRemovableFrom(t *testing.T) {
	const ttl = 7 * day
	expiredAt := noon.Add(-time.Hour)
	for name, c := range map[string]struct {
		ttl  time.Duration
		file File
		want time.Time // zero if it is not an Expired File
	}{
		"not expired":                     {0, File{ExpiresAt: noon.Add(1), LastDownloadAt: expiredAt}, time.Time{}},
		"without any Download":            {ttl, File{ExpiresAt: expiredAt}, expiredAt.Add(ttl)},
		"at once":                         {0, File{ExpiresAt: expiredAt}, expiredAt},
		"a window that ends before":       {ttl, File{ExpiresAt: expiredAt, LastDownloadAt: expiredAt}, expiredAt.Add(ttl)},
		"a window that ends after":        {time.Hour, File{ExpiresAt: expiredAt, LastDownloadAt: expiredAt}, expiredAt.Add(DownloadWindow)},
		"a window that ends with it":      {DownloadWindow, File{ExpiresAt: expiredAt, LastDownloadAt: expiredAt}, expiredAt.Add(DownloadWindow)},
		"a window from before the expiry": {0, File{ExpiresAt: expiredAt, LastDownloadAt: expiredAt.Add(-6 * time.Hour)}, expiredAt.Add(18 * time.Hour)},
		"a window since the last of two":  {0, File{MaxDownloads: 2, Downloads: 2, LastDownloadAt: noon, expiredAt: noon}, noon.Add(DownloadWindow)},
	} {
		t.Run(name, func(t *testing.T) {
			got, isExpired := c.file.RemovableFrom(c.ttl, noon)
			if !got.Equal(c.want) || isExpired == c.want.IsZero() {
				t.Errorf("got %v, %v, want %v", got, isExpired, c.want)
			}
		})
	}
}

// The query for RemovableFiles only finds candidates. It must miss none.
func TestRemovableFiles(t *testing.T) {
	const ttl = 7 * day
	s := testStore(t)
	admin := s.addTestUser(t, "admin", true, UserLimits{})
	long := noon.Add(-ttl)
	for _, f := range []File{
		{ID: "without-limits", Downloads: 5, LastDownloadAt: long},
		{ID: "not-expired", ExpiresAt: noon.Add(time.Second)},
		{ID: "date", ExpiresAt: long},
		{ID: "date-too-recent", ExpiresAt: long.Add(time.Second)},
		{ID: "maximum", MaxDownloads: 1, Downloads: 1, LastDownloadAt: long, expiredAt: long},
		{ID: "maximum-too-recent", MaxDownloads: 1, Downloads: 1, LastDownloadAt: long, expiredAt: long.Add(time.Second)},
		{ID: "maximum-before-a-date", ExpiresAt: noon.Add(day), MaxDownloads: 1, Downloads: 1, LastDownloadAt: long, expiredAt: long},
		{ID: "window-is-open", ExpiresAt: long, LastDownloadAt: noon.Add(time.Second - DownloadWindow)},
	} {
		f.UploadedAt = long.Add(-day)
		s.addTestFile(t, admin, f)
	}
	got := map[string]bool{}
	for _, f := range must(s.RemovableFiles(t.Context(), ttl, noon)) {
		got[f.ID] = true
	}
	if want := map[string]bool{"date": true, "maximum": true, "maximum-before-a-date": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}

	// Without a TTL, one is removable from the second when it expires.
	s.addTestFile(t, admin, File{ID: "now", UploadedAt: long, ExpiresAt: noon})
	isFound := slices.ContainsFunc(must(s.RemovableFiles(t.Context(), 0, noon)), func(f File) bool { return f.ID == "now" })
	if !isFound {
		t.Error("a File that has just expired is missing")
	}
}

func TestChangeLimits(t *testing.T) {
	uploadedAt := noon.Add(-10 * day)
	before := File{ID: "x", UploadedAt: uploadedAt, ExpiresAt: noon.Add(time.Hour), MaxDownloads: 8, Downloads: 3}
	latest := uploadedAt.Add(30 * day) // for who has 30 days
	type change struct {
		limits  ChosenLimits
		keepMax bool
		expiry  ExpiryChange
		shown   time.Time
	}
	for name, c := range map[string]struct {
		maxDays     int64 // of the User; 0 if they are not limited
		isAdmin     bool
		change      change
		wantErr     error
		wantExpiry  time.Time
		wantMaximum int64
	}{
		"days":                    {0, false, change{limits: ChosenLimits{ExpiryDays: 5, MaxDownloads: 9}}, nil, noon.Add(5 * day), 9},
		"no File Limits":          {0, false, change{}, nil, time.Time{}, 0},
		"only another expiry":     {0, false, change{limits: ChosenLimits{ExpiryDays: 5, MaxDownloads: 9}, keepMax: true}, nil, noon.Add(5 * day), 8},
		"only another maximum":    {0, false, change{limits: ChosenLimits{ExpiryDays: 5, MaxDownloads: 9}, expiry: KeepExpiry}, nil, before.ExpiresAt, 9},
		"longest without a limit": {0, false, change{expiry: LatestExpiry, shown: latest}, ErrNoLatestExpiry, time.Time{}, 0},

		"exactly the latest time":  {30, false, change{limits: ChosenLimits{ExpiryDays: 20}}, nil, latest, 0},
		"a day too long":           {30, false, change{limits: ChosenLimits{ExpiryDays: 21}}, &LatestExpiryError{Latest: latest}, time.Time{}, 0},
		"never":                    {30, false, change{}, &LatestExpiryError{Latest: latest}, time.Time{}, 0},
		"longest":                  {30, false, change{expiry: LatestExpiry, shown: latest}, nil, latest, 0},
		"longest, but another one": {30, false, change{expiry: LatestExpiry, shown: latest.Add(day)}, &LatestExpiryError{Latest: latest, HasChanged: true}, time.Time{}, 0},

		"a day after the latest time":        {9, false, change{limits: ChosenLimits{ExpiryDays: 1}}, &LatestExpiryError{Latest: noon.Add(-day), IsOver: true}, time.Time{}, 0},
		"at the latest time":                 {10, false, change{limits: ChosenLimits{ExpiryDays: 1}}, &LatestExpiryError{Latest: noon, IsOver: true}, time.Time{}, 0},
		"longest at the latest time":         {10, false, change{expiry: LatestExpiry, shown: noon}, &LatestExpiryError{Latest: noon, IsOver: true}, time.Time{}, 0},
		"keeping it at the latest time":      {10, false, change{limits: ChosenLimits{MaxDownloads: 9}, expiry: KeepExpiry}, nil, before.ExpiresAt, 9},
		"an Admin whose limits do not count": {10, true, change{}, nil, time.Time{}, 0},
		"longest for such an Admin":          {10, true, change{expiry: LatestExpiry, shown: noon}, ErrNoLatestExpiry, time.Time{}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			user := s.addTestUser(t, "eve", c.isAdmin, UserLimits{MaxExpiryDays: c.maxDays})
			s.addTestFile(t, user, before)
			err := s.ChangeLimits(t.Context(), user, before.ID, c.change.limits, c.change.keepMax, c.change.expiry, c.change.shown, func() time.Time { return noon })
			if !reflect.DeepEqual(err, c.wantErr) {
				t.Fatalf("the error is %#v, want %#v", err, c.wantErr)
			}
			if c.wantErr != nil { // then nothing has changed
				c.wantExpiry, c.wantMaximum = before.ExpiresAt, before.MaxDownloads
			}
			got := must(s.File(t.Context(), before.ID))
			if !got.ExpiresAt.Equal(c.wantExpiry) || got.MaxDownloads != c.wantMaximum {
				t.Errorf("got %v and %d, want %v and %d", got.ExpiresAt, got.MaxDownloads, c.wantExpiry, c.wantMaximum)
			}
		})
	}
}

// Since when a File has been an Expired File decides when it is removed for good. So only one
// that is revived may start afresh.
func TestExpiredSinceAfterAChange(t *testing.T) {
	earlier := noon.Add(-time.Hour)
	for name, c := range map[string]struct {
		file   File
		limits ChosenLimits
		want   time.Time // zero if it is not an Expired File afterwards
	}{
		"limits that are not reached": {File{Downloads: 3}, ChosenLimits{ExpiryDays: 1, MaxDownloads: 4}, time.Time{}},
		"a maximum already reached":   {File{Downloads: 3}, ChosenLimits{MaxDownloads: 3}, noon},
		"revived after the date":      {File{ExpiresAt: earlier}, ChosenLimits{ExpiryDays: 1}, time.Time{}},
		"revived by a higher maximum": {File{MaxDownloads: 3, Downloads: 3, expiredAt: earlier}, ChosenLimits{ExpiryDays: 1, MaxDownloads: 4}, time.Time{}},
		"expired in another way":      {File{ExpiresAt: earlier, Downloads: 3}, ChosenLimits{MaxDownloads: 3}, earlier},
		"still at the maximum":        {File{MaxDownloads: 3, Downloads: 3, expiredAt: earlier}, ChosenLimits{ExpiryDays: 5, MaxDownloads: 2}, earlier},
	} {
		t.Run(name, func(t *testing.T) {
			s := testStore(t)
			admin := s.addTestUser(t, "admin", true, UserLimits{})
			c.file.ID, c.file.UploadedAt = "x", noon.Add(-day)
			s.addTestFile(t, admin, c.file)
			if err := s.ChangeLimits(t.Context(), admin, "x", c.limits, false, NewExpiry, time.Time{}, func() time.Time { return noon }); err != nil {
				t.Fatal(err)
			}
			f := must(s.File(t.Context(), "x"))
			if got, isExpired := f.ExpiredSince(noon); !got.Equal(c.want) || isExpired == c.want.IsZero() {
				t.Errorf("got %v, %v, want %v", got, isExpired, c.want)
			}
			// What was before must not count when a revived File expires again.
			if c.want.IsZero() && !f.ExpiresAt.IsZero() {
				if again, _ := f.ExpiredSince(f.ExpiresAt.Add(day)); !again.Equal(f.ExpiresAt) {
					t.Errorf("it expires again at %v, want %v", again, f.ExpiresAt)
				}
			}
		})
	}
}

// Somebody can revive a File between RemovableFiles and its removal.
func TestRemoveExpiredFileChecksAgain(t *testing.T) {
	s := testStore(t)
	admin := s.addTestUser(t, "admin", true, UserLimits{})
	s.addTestFile(t, admin, File{ID: "x", UploadedAt: noon.Add(-day), ExpiresAt: noon})
	remove := func(now time.Time) error {
		return s.RemoveExpiredFile(t.Context(), "x", time.Hour, func() time.Time { return now })
	}
	if err := remove(noon.Add(time.Hour - 1)); err != ErrNotFound {
		t.Errorf("too early: %v", err)
	}
	if err := remove(noon.Add(time.Hour)); err != nil {
		t.Error(err)
	}
	if _, err := s.File(t.Context(), "x"); err != ErrNotFound {
		t.Errorf("it is still there: %v", err)
	}
}
