package store

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestTooLarge(t *testing.T) {
	const serverMax = 100
	for ofUser, want := range map[int64]TooLargeError{
		0:   {Max: serverMax},
		99:  {Max: 99, IsOfUser: true},
		100: {Max: serverMax}, // if both are the same, it is not because of the User
		101: {Max: serverMax},
	} {
		if got := (UserLimits{MaxFileSize: ofUser}).TooLarge(serverMax); *got != want {
			t.Errorf("%d: got %+v, want %+v", ofUser, *got, want)
		}
	}
}

// Only what nobody has chosen is shortened in silence.
func TestChosenFor(t *testing.T) {
	for name, c := range map[string]struct {
		maxDays, chosen int64
		want            int64 // after shortening
	}{
		"nothing is limited": {0, 400, 400},
		"never, not limited": {0, 0, 0},
		"shorter":            {30, 29, 29},
		"the longest":        {30, 30, 30},
		"longer":             {30, 31, 30},
		"never":              {30, 0, 30},
	} {
		t.Run(name, func(t *testing.T) {
			allowed := UserLimits{MaxExpiryDays: c.maxDays}
			chosen := ChosenLimits{ExpiryDays: c.chosen, MaxDownloads: 7}
			shortened := ChosenLimits{ExpiryDays: c.want, MaxDownloads: 7}
			if got := allowed.Shorten(chosen); got != shortened {
				t.Errorf("shortened to %+v", got)
			}
			if got := (Upload{Limits: chosen, maxExpiryDays: c.maxDays}).FileLimits(); got != shortened {
				t.Errorf("the File would get %+v", got)
			}
			if got, err := allowed.chosenFor(UploadChoice{Limits: chosen, IsDefault: true}); got != shortened || err != nil {
				t.Errorf("as a default: %+v, %v", got, err)
			}
			got, err := allowed.chosenFor(UploadChoice{Limits: chosen})
			var refused *ExpiryDaysError
			if isAllowed := c.want == c.chosen; isAllowed && err != nil || !isAllowed && (!errors.As(err, &refused) || refused.Max != c.maxDays) {
				t.Errorf("as a choice: %v", err)
			}
			if got != chosen {
				t.Errorf("the choice has become %+v", got)
			}
		})
	}
}

func TestLongestExpiry(t *testing.T) {
	s := testStore(t)
	eve := s.addTestUser(t, "eve", false, UserLimits{MaxExpiryDays: 30})
	f := File{UploadedAt: noon}
	latest := noon.Add(30 * day)
	for name, c := range map[string]struct {
		now  time.Time
		want LongestExpiry
	}{
		"at the end of the Upload": {noon, LongestExpiry{At: latest, Days: 30}},
		"within the same second":   {noon.Add(time.Second - 1), LongestExpiry{At: latest, Days: 30}},
		"a second later":           {noon.Add(time.Second), LongestExpiry{At: latest, Days: 29}},
		"exactly a day is left":    {latest.Add(-day), LongestExpiry{At: latest, Days: 1}},
		"less than a day is left":  {latest.Add(-time.Second), LongestExpiry{At: latest}},
		"at the latest time":       {latest, LongestExpiry{At: latest, IsOver: true}},
		"long after":               {latest.Add(5 * day), LongestExpiry{At: latest, IsOver: true}},
	} {
		if got, err := s.LongestExpiry(t.Context(), eve, f, c.now); err != nil || !reflect.DeepEqual(got, &c.want) {
			t.Errorf("%s: got %+v, %v, want %+v", name, got, err, c.want)
		}
	}

	admin := s.addTestUser(t, "admin", true, UserLimits{MaxExpiryDays: 30})
	unlimited := s.addTestUser(t, "unlimited", false, UserLimits{MaxStorage: 1, MaxFileSize: 1})
	for _, user := range []User{admin, unlimited} {
		if got, err := s.LongestExpiry(t.Context(), user, f, noon); got != nil || err != nil {
			t.Errorf("%s: got %+v, %v", user.Username, got, err)
		}
	}
	if got, err := s.LongestExpiry(t.Context(), User{ID: 99}, f, noon); got != nil || err != ErrNotAllowed {
		t.Errorf("a deleted User: got %+v, %v", got, err)
	}
}

func TestAllowance(t *testing.T) {
	s := testStore(t)
	admin := s.addTestUser(t, "admin", true, UserLimits{MaxStorage: 1, MaxFileSize: 2, MaxExpiryDays: 3})
	eve := s.addTestUser(t, "eve", false, UserLimits{MaxStorage: 4, MaxFileSize: 5, MaxExpiryDays: 6})
	expect := func(user User, want UserLimits) {
		t.Helper()
		if got, err := s.Allowance(t.Context(), user); err != nil || got != (Allowance{UserLimits: want}) {
			t.Errorf("%s: got %+v, %v, want %+v", user.Username, got, err, want)
		}
	}
	expect(admin, UserLimits{}) // they do not apply to Admins
	expect(eve, UserLimits{MaxStorage: 4, MaxFileSize: 5, MaxExpiryDays: 6})
	for _, limits := range []UserLimits{{MaxStorage: 7, MaxFileSize: 8, MaxExpiryDays: 9}, {}} {
		if err := s.SetUserLimits(t.Context(), admin, eve.ID, limits); err != nil {
			t.Fatal(err)
		}
		expect(eve, limits)
	}
	if got, err := s.Allowance(t.Context(), User{ID: 99}); err != ErrNotAllowed {
		t.Errorf("a deleted User: got %+v, %v", got, err)
	}
}

func TestCheckStorage(t *testing.T) {
	s := testStore(t)
	eve := s.addTestUser(t, "eve", false, UserLimits{})
	other := s.addTestUser(t, "other", false, UserLimits{})
	s.addTestFile(t, eve, File{ID: "x", Size: 30, UploadedAt: noon})
	s.addTestFile(t, other, File{ID: "y", Size: 1000, UploadedAt: noon})
	// An Upload counts with its full size from the start.
	for _, u := range []struct {
		owner User
		size  int64
	}{{eve, 20}, {other, 500}} {
		if _, err := s.StartSingle(t.Context(), u.owner, NewUploadID(), "z", u.size, UploadChoice{}, Capacity{MaxFileSize: 1000}, func() time.Time { return noon }); err != nil {
			t.Fatal(err)
		}
	}
	if got := must(s.Allowance(t.Context(), eve)); got != (Allowance{Used: 50, Reserved: 20}) {
		t.Fatalf("used: %+v", got)
	}
	for name, c := range map[string]struct {
		maximum, size int64
		want          error
	}{
		"not limited":                     {0, 1000, nil},
		"it fits exactly":                 {60, 10, nil},
		"a byte too much":                 {60, 11, &NoStorageError{Available: 10}},
		"an empty file, nothing left":     {50, 0, nil},
		"nothing left":                    {50, 1, &NoStorageError{}},
		"an empty file above the maximum": {49, 0, &NoStorageError{}},
	} {
		err := s.inTx(t.Context(), func(tx *sql.Tx) error {
			return UserLimits{MaxStorage: c.maximum}.checkStorage(t.Context(), tx, eve.ID, c.size)
		})
		if !reflect.DeepEqual(err, c.want) {
			t.Errorf("%s: got %#v, want %#v", name, err, c.want)
		}
	}
}
