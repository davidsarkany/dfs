package main

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/davidsarkany/dfs/internal/server"
)

// changeLimits sends the File Limits of a File. The expiry is "keep",
// "never" or a number of days, and an empty maximum means that there is none.
func (d *device) changeLimits(id, expiry, maxDownloads string) page {
	d.t.Helper()
	body := limitsBody{expiry, "", maxDownloads, nil}
	if expiry != "keep" && expiry != "never" {
		body = limitsBody{"days", expiry, maxDownloads, nil}
	}
	return d.api(http.MethodPut, "files/"+id+"/limits", body)
}

func (d *device) setLimits(id, expiry, maxDownloads string) {
	d.t.Helper()
	expectDone(d.t, d.changeLimits(id, expiry, maxDownloads))
}

// expectGone expects that a File looks to d like one that never existed.
func (d *device) expectGone(id, name string) {
	d.t.Helper()
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/%s/" + name}, {http.MethodGet, "/%s"}, {http.MethodGet, "/%s/wrong"},
		{http.MethodPost, "/%s/" + name}, {http.MethodPost, "/%s"},
		{http.MethodGet, "/d/%s/" + name}, {http.MethodGet, "/d/%s"}, {http.MethodHead, "/d/%s/" + name},
	} {
		got := d.send(c.method, fmt.Sprintf(c.path, id), nil)
		want := d.send(c.method, fmt.Sprintf(c.path, "neverWas"), nil)
		got.Header.Del("Date")
		want.Header.Del("Date")
		if want.StatusCode != http.StatusNotFound || got.StatusCode != want.StatusCode || got.body != want.body ||
			!maps.EqualFunc(got.Header, want.Header, func(a, b []string) bool { return strings.Join(a, "\n") == strings.Join(b, "\n") }) {
			d.t.Fatalf("%s %s: %s\n%v\n%s", c.method, c.path, got.Status, got.Header, got.body)
		}
	}
}

func TestExpiryIsExact(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	admin.expectRow("x", "None")
	s.wait(5 * time.Hour)
	admin.setLimits(file.ID, "3", "")
	expiry := s.now().Add(72 * time.Hour)
	admin.expectRow("x", "Expires: "+inList(expiry))

	s.wait(72*time.Hour - time.Second)
	expectPage(t, deviceAt(t, s, "192.0.2.1").pressButton(file.Link), http.StatusOK, "content")
	if row := admin.row("x"); strings.Contains(row, "Expired") {
		t.Errorf("it is marked as expired: %s", row)
	}
	s.wait(time.Second)
	deviceAt(t, s, "192.0.2.2").expectGone(file.ID, "x")
	admin.expectRow("x", "Expired: "+inList(expiry), "Removed for good after: "+inList(expiry.Add(7*24*time.Hour)))
	admin.expectDownloads("x", "1")

	// An expiry that is kept does not start again, so the File stays expired.
	admin.setLimits(file.ID, "keep", "5")
	admin.expectRow("x", "Expired: "+inList(expiry), "Downloads: at most 5")
	deviceAt(t, s, "192.0.2.2").expectGone(file.ID, "x")

	admin.setLimits(file.ID, "1", "")
	admin.expectRow("x", "Expires: "+inList(expiry.Add(24*time.Hour)))
	expectPage(t, deviceAt(t, s, "192.0.2.2").pressButton(file.Link), http.StatusOK, "content")
	admin.setLimits(file.ID, "never", "")
	s.wait(25 * 24 * time.Hour)
	admin.expectRow("x", "None")
	expectPage(t, deviceAt(t, s, "192.0.2.3").pressButton(file.Link), http.StatusOK, "content")
}

func TestMaximumCountsAllDownloads(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	next := 0
	expectNew := func(times int) {
		t.Helper()
		for range times {
			next++
			expectPage(t, deviceAt(t, s, fmt.Sprintf("192.0.2.%d", next)).get(path(t, file.DirectLink)), http.StatusOK, "content")
		}
	}
	expectNew(3)
	admin.setLimits(file.ID, "never", "5")
	admin.expectRow("x", "Downloads: at most 5")
	expectNew(1)
	s.wait(time.Hour)
	expectNew(1)
	admin.expectRow("x", "Expired: "+inList(s.now()))
	stranger := deviceAt(t, s, "192.0.2.100")
	stranger.expectGone(file.ID, "x")
	admin.expectDownloads("x", "5")

	s.wait(time.Hour)
	admin.setLimits(file.ID, "keep", "7")
	if row := admin.row("x"); strings.Contains(row, "Expired") {
		t.Errorf("it has not been revived: %s", row)
	}
	expectNew(1)
	s.wait(time.Hour)
	admin.setLimits(file.ID, "keep", "2")
	admin.expectRow("x", "Expired: "+inList(s.now()))
	stranger.expectGone(file.ID, "x")
}

// Whoever has started can go on until the end of their window, however the File has
// expired. Nobody else can.
func TestOpenWindowOutlastsExpiry(t *testing.T) {
	for name, c := range map[string]struct {
		before, expire func(s *service, admin *device, id string)
		count          string
	}{
		"the date has passed": {
			before: func(s *service, admin *device, id string) { admin.setLimits(id, "1", ""); s.wait(23 * time.Hour) },
			expire: func(s *service, admin *device, id string) { s.wait(time.Hour) },
			count:  "2",
		},
		"the maximum was lowered": {
			before: func(s *service, admin *device, id string) {},
			expire: func(s *service, admin *device, id string) { admin.setLimits(id, "never", "1") },
			count:  "2",
		},
		"the last Download has started": {
			before: func(s *service, admin *device, id string) { admin.setLimits(id, "never", "3") },
			expire: func(s *service, admin *device, id string) {
				expectPage(admin.t, deviceAt(admin.t, s, "192.0.2.5").get("/d/"+id+"/x"), http.StatusOK, "content")
			},
			count: "3",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := startBehindProxy(t)
			admin := signedInDevice(t, s.URL)
			file := admin.upload("x", "content").File
			c.before(s, admin, file.ID)
			start := s.now()
			byButton, byAddress := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.2")
			expectPage(t, byButton.pressButton(file.Link), http.StatusOK, "content")
			expectPage(t, byAddress.get(path(t, file.DirectLink)), http.StatusOK, "content")
			byButton.address = "192.0.2.4"
			c.expire(s, admin, file.ID)

			for range 2 {
				admin.expectRow("x", "Expired:")
				deviceAt(t, s, "192.0.2.3").expectGone(file.ID, "x")
				for _, d := range []*device{byButton, byAddress} {
					expectPage(t, d.get(path(t, file.DirectLink), "Range", "bytes=3-"), http.StatusPartialContent, "tent")
					expectPage(t, d.get(path(t, file.Link)), http.StatusOK, "Download")
					expectPage(t, d.get("/"+file.ID), http.StatusFound, "")
					expectPage(t, d.pressButton(file.Link), http.StatusOK, "content")
				}
				s.wait(start.Add(24*time.Hour - time.Second).Sub(s.now()))
			}
			admin.expectDownloads("x", c.count)
			s.wait(time.Second)
			byButton.expectGone(file.ID, "x")
			byAddress.expectGone(file.ID, "x")
		})
	}
}

func TestSimultaneousStartsAtTheMaximum(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	admin.setLimits(file.ID, "never", "3")
	var answers []<-chan page
	for i := range 30 { // two requests each
		d := deviceAt(t, s, fmt.Sprintf("192.0.2.%d", 1+i/2))
		answers = append(answers, d.sendInBackground(d.request(http.MethodGet, path(t, file.DirectLink), nil, "Range", "bytes=0-")))
	}
	count := map[int]int{}
	for _, answer := range answers {
		if p := <-answer; p.Response != nil {
			count[p.StatusCode]++
		}
	}
	if count[http.StatusPartialContent] != 6 || count[http.StatusNotFound] != 24 {
		t.Errorf("got %v", count)
	}
	admin.expectDownloads("x", "3")
}

// The request has found an available File, but another one starts the last Download
// first. It must get the same answer as if the File never existed.
func TestRefusedAtTheLastMoment(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 2 })
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	admin.setLimits(file.ID, "never", "1")
	h := newHold(t, "last moment")
	// The server looks for a window of an available File only when it is about to send it.
	s.damage(t, "ALTER TABLE download_windows RENAME TO all_windows")
	s.damage(t, `CREATE VIEW download_windows AS SELECT * FROM all_windows
		UNION ALL SELECT CASE WHEN test_hold('last moment') THEN x'00' END, CASE WHEN test_hold('last moment') THEN 0 END`)

	d := deviceAt(t, s, "192.0.2.1")
	answer := d.sendInBackground(d.request(http.MethodGet, path(t, file.DirectLink), nil))
	h.waitUntilReached(t)
	s.damage(t, "UPDATE files SET downloads = 1, last_download_at = ?1, expired_at = ?1", s.now().Unix())
	h.release()
	got, want := <-answer, d.get("/neverWas")
	if got.Response == nil {
		t.FailNow()
	}
	got.Header.Del("Date")
	want.Header.Del("Date")
	if got.StatusCode != http.StatusNotFound || got.body != want.body || fmt.Sprint(got.Header) != fmt.Sprint(want.Header) {
		t.Errorf("got %s %v\n%s", got.Status, got.Header, got.body)
	}
	expectWait(t, d.get("/neverWas"), 10*time.Minute, waitForLinks) // both have counted
}

// A request can wait for its transaction while time goes on. What counts is when it has
// its turn.
func TestDownloadThatHasToWait(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.ExpiredFileTTL = 0 })
	admin := signedInDevice(t, s.URL)
	id := admin.upload("x", "content").File.ID
	download := func(address string, meanwhile func()) page {
		t.Helper()
		d := deviceAt(t, s, address)
		var answer <-chan page
		s.whileWaiting(t, func() { answer = d.sendInBackground(d.request(http.MethodGet, "/d/"+id+"/x", nil)) }, meanwhile)
		p := <-answer
		if p.Response == nil {
			t.FailNow()
		}
		return p
	}
	admin.setLimits(id, "1", "")
	s.wait(24*time.Hour - time.Second)
	expectPage(t, download("192.0.2.1", func() { s.wait(time.Second) }), http.StatusNotFound, "Not available")
	admin.expectDownloads("x", "0")

	admin.setLimits(id, "never", "2")
	expectPage(t, download("192.0.2.1", func() { s.wait(time.Hour) }), http.StatusOK, "content")
	last := s.now()
	admin.expectRow("x", "Last: "+inList(last))

	// If the clock is set back, the window of the first one is still the last to end.
	s.wait(-time.Hour)
	expectPage(t, deviceAt(t, s, "192.0.2.2").get("/d/"+id+"/x"), http.StatusOK, "content")
	admin.expectRow("x", "Downloads: 2 Last: "+inList(last), "Removed for good after: "+inList(last.Add(24*time.Hour)))
	s.wait(25*time.Hour - time.Second)
	s.RemoveExpiredFiles()
	expectPage(t, deviceAt(t, s, "192.0.2.1").get("/d/"+id+"/x"), http.StatusOK, "content")
	s.wait(time.Second)
	s.RemoveExpiredFiles()
	admin.expectNoFiles()
}

// The days begin when the change or the end of the Upload is recorded.
func TestExpiryAfterAWait(t *testing.T) {
	s := startService(t)
	s.stopClock()
	d := signedInDevice(t, s.URL)
	d.userID()
	wait := func(r *http.Request) {
		t.Helper()
		var answer <-chan page
		s.whileWaiting(t, func() { answer = d.sendInBackground(r) }, func() { s.wait(time.Hour) })
		if p := <-answer; p.Response == nil || p.StatusCode >= 400 {
			t.Fatalf("got %+v", p)
		}
	}
	expires := func(days int) string { return "Expires: " + inList(s.now().Add(time.Duration(days)*24*time.Hour)) }

	upload := d.startWith("x", "expiry_days", "3")
	r := must(http.NewRequest(http.MethodPut, d.base+d.chunkPath(upload.ID, 0, "content"), strings.NewReader("content")))
	wait(r)
	d.expectRow("x", expires(3))
	wait(d.apiRequest(http.MethodPut, "files/"+d.fileID("x")+"/limits", limitsBody{"days", "5", "", nil}))
	d.expectRow("x", expires(5))
	wait(d.apiRequest(http.MethodPost, "uploads", startBody("x", "previous", upload.ID, "expiry_days", "7")))
	d.expectRow("x", expires(7))
}

func TestExpiredLinksCountAsMissing(t *testing.T) {
	s := startBehindProxy(t, func(cfg *server.Config) { cfg.LinkMaxMisses = 5 })
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	admin.setLimits(file.ID, "1", "")
	s.wait(24 * time.Hour)
	d := deviceAt(t, s, "192.0.2.1")
	for _, path := range []string{"/%s", "/%s/x", "/d/%s", "/d/%s/x"} {
		expectPage(t, d.get(fmt.Sprintf(path, file.ID)), http.StatusNotFound, "Not available")
	}
	expectPage(t, d.pressButton(file.Link), http.StatusNotFound, "Not available")
	expectWait(t, d.get(path(t, file.Link)), 10*time.Minute, waitForLinks)
}

func TestOwnerDownloadsWithoutBeingCounted(t *testing.T) {
	s := startService(t)
	admin, eve := signedInDevice(t, s.URL), s.secondUser(t)
	file := eve.upload("x", "content").File
	expectOwn := func() {
		t.Helper()
		expectPage(t, eve.get(path(t, file.Link)), http.StatusOK, "x")
		expectPage(t, eve.get(path(t, file.DirectLink)), http.StatusOK, "content")
		expectPage(t, eve.pressButton(file.Link), http.StatusOK, "content")
		eve.expectDownloads("x", "0")
	}
	eve.setLimits(file.ID, "1", "1")
	expectOwn()
	s.wait(24 * time.Hour)
	eve.expectRow("x", "Expired:")
	expectOwn()
	admin.expectGone(file.ID, "x") // Users have no rights to the Files of others
	eve.setLimits(file.ID, "1", "1")
	expectPage(t, admin.get(path(t, file.DirectLink)), http.StatusOK, "content")
	eve.expectDownloads("x", "1")
}

func TestChangingLimits(t *testing.T) {
	s := startService(t)
	s.stopClock()
	d := signedInDevice(t, s.URL)
	file := d.upload("a <b>.txt", "content").File
	endpoint := "files/" + file.ID
	expectLimits := func(expiresAt time.Time, maxDownloads int64) {
		t.Helper()
		p := d.ask(endpoint)
		var got listedFile
		decode(t, p, &got)
		if p.StatusCode != http.StatusOK || got.Name != "a <b>.txt" || got.ExpiresAt != rfc3339(expiresAt) || got.MaxDownloads != maxDownloads {
			t.Fatalf("got %s, want %v and %d in %s", p.Status, expiresAt, maxDownloads, p.body)
		}
	}
	expectLimits(time.Time{}, 0)
	d.setLimits(file.ID, "2", "7")
	expiresAt := s.now().Add(48 * time.Hour)
	expectLimits(expiresAt, 7)

	// What cannot be used is explained. Nothing changes.
	const days, daysNotChosen, maxDownloads = "bad-expiry-days", "days-not-chosen", "bad-max-downloads"
	for _, c := range []struct {
		expiry             string
		days, maxDownloads any
		code, text         string
	}{
		{"days", "", 7, days, "The number of days must be a whole number from 1 to 36500."},
		{"days", nil, 7, days, "The number of days"},
		{"days", "0", "7", days, "The number of days"},
		{"days", 0, 7, days, "The number of days"},
		{"days", "-1", "7", days, "The number of days"},
		{"days", "1.5", "7", days, "The number of days"},
		{"days", 1.5, 7, days, "The number of days"},
		{"days", "36501", "7", days, "The number of days"},
		{"days", "99999999999999999999", "7", days, "The number of days"},
		{"days", "tomorrow", "8", days, "The number of days"},
		{"keep", "3", "8", daysNotChosen, "You have entered a number of days"},
		{"never", "3", "8", daysNotChosen, "You have entered a number of days"},
		{"days", "3", "0", maxDownloads, "The maximum number of Downloads must be a whole number from 1 to 1000000000, or empty."},
		{"never", "", "-5", maxDownloads, "The maximum number of Downloads"},
		{"keep", "", "a lot", maxDownloads, "The maximum number of Downloads"},
		{"keep", "", "1000000001", maxDownloads, "The maximum number of Downloads"},
	} {
		p := d.api(http.MethodPut, endpoint+"/limits", limitsBody{c.expiry, c.days, c.maxDownloads, nil})
		got := expectProblem(t, p, http.StatusUnprocessableEntity, c.code)
		if most := map[string]int64{days: 36500, maxDownloads: 1_000_000_000}[c.code]; !strings.Contains(got.Message, c.text) || got.Maximum != most || (got.Minimum == 1) != (most > 0) {
			t.Errorf("%+v: %+v", c, got)
		}
	}
	expectLimits(expiresAt, 7)
	for _, body := range []any{limitsBody{Expiry: "sometimes"}, limitsBody{}, `{"expiry": "never", "expiry_days": true}`, `{"expiry": "never", "max_downloads": []}`} {
		expectProblem(t, d.api(http.MethodPut, endpoint+"/limits", body), http.StatusBadRequest, "bad-request")
	}
	expectDone(t, d.api(http.MethodPut, endpoint+"/limits", limitsBody{"keep", "", "9", nil}))
	expectLimits(expiresAt, 9) // exactly the same time
	expectDone(t, d.api(http.MethodPut, endpoint+"/limits", limitsBody{"days", " 3 ", " ", nil}))
	expectLimits(s.now().Add(72*time.Hour), 0)
	expectDone(t, d.api(http.MethodPut, endpoint+"/limits", limitsBody{"days", 4, 5, nil}))
	expectLimits(s.now().Add(96*time.Hour), 5)

	eve := s.secondUser(t)
	for _, p := range []page{eve.ask(endpoint), eve.changeLimits(file.ID, "never", ""), d.ask("files/neverWas"), d.changeLimits("neverWas", "never", "")} {
		expectPage(t, p, http.StatusNotFound, "not-available")
	}
	expectPage(t, newDevice(t, s.URL).changeLimits(file.ID, "never", ""), http.StatusUnauthorized, "signed-out")
	expectLimits(s.now().Add(96*time.Hour), 5)
}

// Whoever changes only the expiry keeps the maximum that the File has when it is their turn.
func TestKeepingMaxDownloads(t *testing.T) {
	s := startService(t)
	s.stopClock()
	admin, eve := signedInDevice(t, s.URL), s.secondUser(t)
	file := eve.upload("x", "content").File
	endpoint := "files/" + file.ID + "/limits"
	expect := func(expiresAt time.Time, maxDownloads int64) {
		t.Helper()
		if got := eve.managedFile(file.ID); got.ExpiresAt != rfc3339(expiresAt) || got.MaxDownloads != maxDownloads {
			t.Fatalf("want %q and %d: %+v", rfc3339(expiresAt), maxDownloads, got)
		}
	}
	in := func(days int) time.Time { return s.now().Add(time.Duration(days) * 24 * time.Hour) }

	for i, c := range []struct {
		who           *device
		before, after string
		want          int64
	}{
		{eve, "", "1", 1}, {eve, "5", "NULL", 0}, {admin, "", "1", 1}, {admin, "5", "NULL", 0},
	} {
		eve.setLimits(file.ID, "never", c.before)
		var answer <-chan page
		s.afterChange(t, 1, func() {
			body := fmt.Sprintf(`{"expiry": "days", "expiry_days": %d, "keep_max_downloads": true}`, i+1)
			answer = c.who.sendInBackground(c.who.apiRequest(http.MethodPut, endpoint, body))
		}, "UPDATE files SET max_downloads = "+c.after)
		expectDone(t, answered(t, answer))
		expect(in(i+1), c.want)
	}

	// Contradictions change nothing.
	eve.setLimits(file.ID, "3", "7")
	for _, body := range []string{
		`{"expiry": "never", "keep_max_downloads": true, "max_downloads": 9}`,
		`{"expiry": "never", "keep_max_downloads": true, "max_downloads": 7}`,
		`{"expiry": "never", "keep_max_downloads": true, "max_downloads": ""}`,
		`{"expiry": "never", "max_downloads": null, "keep_max_downloads": true}`,
		`{"expiry": "never", "keep_max_downloads": "yes"}`,
	} {
		expectProblem(t, eve.api(http.MethodPut, endpoint, body), http.StatusBadRequest, "bad-request")
		expect(in(3), 7)
	}
	expectDone(t, eve.api(http.MethodPut, endpoint, `{"expiry": "keep", "keep_max_downloads": true}`))
	expect(in(3), 7)

	// Without the flag, or with false, the maximum is replaced as ever.
	expectDone(t, eve.api(http.MethodPut, endpoint, `{"expiry": "keep", "keep_max_downloads": false, "max_downloads": 4}`))
	expect(in(3), 4)
	expectDone(t, eve.api(http.MethodPut, endpoint, `{"expiry": "keep", "keep_max_downloads": false}`))
	expect(in(3), 0)
	eve.setLimits(file.ID, "3", "4")
	expectDone(t, eve.api(http.MethodPut, endpoint, `{"expiry": "keep"}`))
	expect(in(3), 0)

	// A maximum that was kept and is reached does not let the File start afresh.
	eve.setLimits(file.ID, "never", "1")
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink)), http.StatusOK, "content")
	expired := eve.managedFile(file.ID).ExpiredAt
	s.wait(time.Hour)
	expectDone(t, eve.api(http.MethodPut, endpoint, `{"expiry": "days", "expiry_days": 5, "keep_max_downloads": true}`))
	expect(in(5), 1)
	if got := eve.managedFile(file.ID).ExpiredAt; expired == "" || got != expired {
		t.Errorf("expired at %q, before that %q", got, expired)
	}
}

// onDisk reports whether there is content for an Upload or the File it has become.
func (s *service) onDisk(uploadID string) bool {
	_, err := os.Stat(filepath.Join(s.dataDir, "content", uploadID))
	return err == nil
}

func TestExpiredFileIsRemoved(t *testing.T) {
	const hour = time.Hour
	for name, c := range map[string]struct {
		ttl    time.Duration
		expire func(s *service, admin, recipient *device, id string)
		after  time.Duration
	}{
		"date has passed": {7 * 24 * hour, func(s *service, admin, _ *device, id string) {
			admin.setLimits(id, "1", "")
			s.wait(24 * hour)
		}, 7 * 24 * hour},
		"date has passed long ago": {7 * 24 * hour, func(s *service, admin, _ *device, id string) {
			admin.setLimits(id, "1", "")
			s.wait(48 * hour) // nothing has happened at the moment of expiry
		}, 6 * 24 * hour},
		"last Download has started": {7 * 24 * hour, func(s *service, admin, recipient *device, id string) {
			admin.setLimits(id, "never", "1")
			s.wait(hour)
			expectPage(admin.t, recipient.get("/d/"+id+"/x"), http.StatusOK, "content")
		}, 7 * 24 * hour},
		"limits already reached": {7 * 24 * hour, func(s *service, admin, recipient *device, id string) {
			expectPage(admin.t, recipient.get("/d/"+id+"/x"), http.StatusOK, "content")
			s.wait(100 * hour)
			admin.setLimits(id, "never", "1")
		}, 7 * 24 * hour},
		"a change that has not revived it": {7 * 24 * hour, func(s *service, admin, recipient *device, id string) {
			admin.setLimits(id, "1", "1")
			expectPage(admin.t, recipient.get("/d/"+id+"/x"), http.StatusOK, "content")
			s.wait(100 * hour)
			admin.setLimits(id, "5", "1")
		}, 7*24*hour - 100*hour},
		"window is open for longer": {hour, func(s *service, admin, recipient *device, id string) {
			admin.setLimits(id, "1", "")
			s.wait(20 * hour)
			expectPage(admin.t, recipient.get("/d/"+id+"/x"), http.StatusOK, "content")
			s.wait(4 * hour)
		}, 20 * hour},
		"at once": {0, func(s *service, admin, _ *device, id string) {
			admin.setLimits(id, "1", "")
			s.wait(24*hour - time.Second)
		}, time.Second},
		"at once after the window": {0, func(s *service, admin, recipient *device, id string) {
			admin.setLimits(id, "never", "1")
			expectPage(admin.t, recipient.get("/d/"+id+"/x"), http.StatusOK, "content")
		}, 24 * hour},
	} {
		t.Run(name, func(t *testing.T) {
			s := startBehindProxy(t, func(cfg *server.Config) { cfg.ExpiredFileTTL = c.ttl })
			admin := signedInDevice(t, s.URL)
			kept := admin.upload("kept", "kept")
			state := admin.upload("x", "content")
			c.expire(s, admin, deviceAt(t, s, "192.0.2.1"), state.File.ID)
			if name != "at once" {
				admin.expectRow("x", "Removed for good after: "+inList(s.now().Add(c.after)))
			}

			s.wait(c.after - time.Second)
			s.RemoveExpiredFiles()
			expectPage(t, admin.get(path(t, state.File.DirectLink)), http.StatusOK, "content")
			s.wait(time.Second)
			s.RemoveExpiredFiles()
			deviceAt(t, s, "192.0.2.1").expectGone(state.File.ID, "x")
			admin.expectGone(state.File.ID, "x")
			if s.onDisk(state.ID) {
				t.Error("the content is still on disk")
			}
			expectPage(t, admin.changeLimits(state.File.ID, "never", ""), http.StatusNotFound, "not-available")
			admin.expectContent(kept, "kept")
			admin.expectRow("kept", "None")
		})
	}
}

// Whoever revives a File must not lose it to a cleanup that has already begun.
func TestRevivalPrevailsOverCleanup(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	revived, other := admin.upload("revived", "content"), admin.upload("other", "content")
	admin.setLimits(revived.File.ID, "1", "")
	admin.setLimits(other.File.ID, "1", "")
	s.wait(8 * 24 * time.Hour)

	h := newHold(t, "cleanup")
	s.damage(t, "ALTER TABLE files RENAME TO all_files")
	s.damage(t, "CREATE VIEW files AS SELECT * FROM all_files WHERE test_hold('cleanup')")
	s.damage(t, "CREATE TRIGGER deletion INSTEAD OF DELETE ON files BEGIN DELETE FROM all_files WHERE id = old.id; END")
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RemoveExpiredFiles()
	}()
	h.waitUntilReached(t)
	s.damage(t, "UPDATE all_files SET expires_at = NULL WHERE id = ?", revived.File.ID)
	h.release()
	<-done
	s.damage(t, "DROP VIEW files")
	s.damage(t, "ALTER TABLE all_files RENAME TO files")

	expectPage(t, deviceAt(t, s, "192.0.2.1").get(path(t, revived.File.DirectLink)), http.StatusOK, "content")
	deviceAt(t, s, "192.0.2.1").expectGone(other.File.ID, "other")
	if s.onDisk(other.ID) {
		t.Error("the other File is still on disk, so this has tested nothing")
	}
}

// What could not be removed from the disk must not stay there until another File expires.
func TestContentIsRemovedByALaterCleanup(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	state := d.upload("x", "content")
	d.setLimits(state.File.ID, "1", "")
	s.wait(9 * 24 * time.Hour)
	content := filepath.Join(s.dataDir, "content", state.ID)
	// A directory that is not empty cannot be removed.
	for _, err := range []error{os.Remove(content), os.MkdirAll(filepath.Join(content, "x"), 0o700)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	s.RemoveExpiredFiles()
	d.expectNoFiles()
	if !s.onDisk(state.ID) {
		t.Fatal("the removal has not failed")
	}
	if err := os.Remove(filepath.Join(content, "x")); err != nil {
		t.Fatal(err)
	}
	s.RemoveExpiredFiles()
	if s.onDisk(state.ID) {
		t.Error("the content is still on disk")
	}
}

func TestCleanupDoesNotCutDownloads(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	state := admin.upload("x", testContent(maxFileSize))
	admin.setLimits(state.File.ID, "1", "")
	running := slowDownload(t, s.URL+path(t, state.File.DirectLink))
	s.wait(20 * 24 * time.Hour)
	s.RemoveExpiredFiles()
	admin.expectRow("x", "Expired:")
	newDevice(t, s.URL).expectGone(state.File.ID, "x") // the window is over
	if rest, err := io.ReadAll(running.Body); err != nil || string(rest) != testContent(maxFileSize)[1000:] {
		t.Errorf("got %d bytes, %v", len(rest), err)
	}
	waitFor(t, "the removal", func() bool {
		s.RemoveExpiredFiles()
		return !s.onDisk(state.ID)
	})
	admin.expectNoFiles()
}

func TestServerRemovesExpiredFilesAtStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir)
	admin := signedInDevice(t, "http://"+env["DFS_LISTEN"])
	due, waiting := admin.upload("due", "content"), admin.upload("waiting", "content")
	for _, state := range []uploadState{due, waiting} {
		expectPage(t, newDevice(t, admin.base).get(path(t, state.File.DirectLink)), http.StatusOK, "content")
		admin.setLimits(state.File.ID, "1", "")
	}
	stop()
	const back = "UPDATE files SET expires_at = expires_at - 3600 * ?1, last_download_at = last_download_at - 3600 * ?1 WHERE id = ?2"
	damageIn(t, dir, back, 24+49, due.File.ID)
	damageIn(t, dir, back, 24+47, waiting.File.ID)
	damageIn(t, dir, "UPDATE download_windows SET started_at = started_at - 48 * 3600")

	_, stop = startServer(t, dir, "DFS_EXPIRED_FILE_TTL", "48h")
	defer stop()
	s := &service{dataDir: dir}
	waitFor(t, "the removal", func() bool { return !s.onDisk(due.ID) && s.count(t, "download_windows") == 0 })
	if !s.onDisk(waiting.ID) || s.count(t, "files") != 1 {
		t.Error("the other File is gone too")
	}
}
