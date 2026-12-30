package main

import (
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func plainText(markup string) string {
	return strings.Join(strings.Fields(html.UnescapeString(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(markup, " "))), " ")
}

func (d *device) expectRow(name string, wants ...string) {
	d.t.Helper()
	row := d.row(name)
	for _, want := range wants {
		if !strings.Contains(row, want) {
			d.t.Fatalf("the list does not say %q: %s", want, row)
		}
	}
}

// expectDownloads expects the list to say how many Downloads the File name has had.
func (d *device) expectDownloads(name string, count string) {
	d.t.Helper()
	if got := regexp.MustCompile(`Downloads: (\d+)`).FindStringSubmatch(d.row(name)); got == nil || got[1] != count {
		d.t.Fatalf("want %s Downloads: %s", count, d.row(name))
	}
}

// inList is how row writes a time.
func inList(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

// pressButton does what the button on the Download Page of f does, and returns what
// the browser gets in the end.
func (d *device) pressButton(link string) page {
	d.t.Helper()
	p := d.send(http.MethodPost, path(d.t, link), nil)
	if p.StatusCode != http.StatusSeeOther {
		return p
	}
	return d.get(p.Header.Get("Location"))
}

func TestDownloadIsCountedOnceWithinItsWindow(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	admin.expectDownloads("x", "0")

	first := deviceAt(t, s, "192.0.2.1")
	direct := path(t, file.DirectLink)
	expectPage(t, first.get(direct), http.StatusOK, "content")
	admin.expectDownloads("x", "1")
	admin.expectRow("x", "Last: "+inList(s.now()))
	begun := inList(s.now())

	s.wait(24*time.Hour - time.Second)
	for _, headers := range [][]string{nil, {"Range", "bytes=3-"}, {"Range", "bytes=0-1,3-4"}} {
		if p := first.get(direct, headers...); p.StatusCode/100 != 2 {
			t.Errorf("%v: %s", headers, p.Status)
		}
	}
	admin.expectDownloads("x", "1")
	admin.expectRow("x", "Last: "+begun)

	// Neither has made the window longer.
	s.wait(time.Second)
	expectPage(t, first.get(direct), http.StatusOK, "content")
	admin.expectDownloads("x", "2")
	expectPage(t, deviceAt(t, s, "192.0.2.2").get(direct, "Range", "bytes=3-"), http.StatusPartialContent, "tent")
	admin.expectDownloads("x", "3")

	// IPv6 addresses count by network.
	for address, count := range map[string]string{"2001:db8:0:1::1": "4", "2001:db8:0:1:ffff::2": "4"} {
		expectPage(t, deviceAt(t, s, address).get(direct), http.StatusOK, "content")
		admin.expectDownloads("x", count)
	}
	expectPage(t, deviceAt(t, s, "2001:db8:0:2::1").get(direct), http.StatusOK, "content")
	admin.expectDownloads("x", "5")
}

func TestEmptyFileIsCounted(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	newDevice(t, s.URL).expectContent(admin.upload("empty", ""), "")
	admin.expectDownloads("empty", "1")
}

func TestWhatDoesNotCountAsDownload(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	state := admin.upload("x", "content")
	page, direct := path(t, state.File.Link), path(t, state.File.DirectLink)
	d := newDevice(t, s.URL)

	etag := admin.get(direct).Header.Get("ETag") // the Owner's own download
	expectPage(t, d.get(page), http.StatusOK, "x")
	if p := d.send(http.MethodPost, page, nil); p.StatusCode != http.StatusSeeOther {
		t.Errorf("the button: %s", p.Status) // and the browser does not follow
	}
	for _, c := range []struct {
		method, path string
		status       int
		headers      []string
	}{
		{http.MethodHead, direct, http.StatusOK, nil},
		{http.MethodGet, direct, http.StatusNotModified, []string{"If-None-Match", etag}},
		{http.MethodGet, direct, http.StatusRequestedRangeNotSatisfiable, []string{"Range", "bytes=100-"}},
		{http.MethodGet, direct, http.StatusPreconditionFailed, []string{"If-Match", `"other"`}},
		{http.MethodGet, "/d/" + state.File.ID, http.StatusFound, nil},
		{http.MethodGet, "/d/" + state.File.ID + "/wrong", http.StatusFound, nil},
	} {
		if p := d.send(c.method, c.path, nil, c.headers...); p.StatusCode != c.status {
			t.Errorf("%s %s %v: %s", c.method, c.path, c.headers, p.Status)
		}
	}
	content := filepath.Join(s.dataDir, "content", state.ID)
	if err := os.Rename(content, content+"-gone"); err != nil {
		t.Fatal(err)
	}
	expectPage(t, d.get(direct), http.StatusNotFound, "Not available")
	admin.expectDownloads("x", "0")
	if !admin.files().Files[0].ContentMissing {
		t.Error("it is not marked as a Missing File")
	}
	if strings.Contains(admin.row("x"), "Last:") {
		t.Errorf("there is a last Download: %s", admin.row("x"))
	}

	if err := os.Rename(content+"-gone", content); err != nil {
		t.Fatal(err)
	}
	expectPage(t, d.get(direct), http.StatusOK, "content")
	admin.expectDownloads("x", "1")
}

// A range can be empty. Then no content is sent, whatever else is in the answer.
func TestEmptyRangesDoNotCount(t *testing.T) {
	s := startService(t)
	admin := signedInDevice(t, s.URL)
	file, empty := admin.upload("x", "content").File, admin.upload("empty", "").File
	d := newDevice(t, s.URL)
	for _, ranges := range []string{"-0", "-00", " - 0 ", "-0,-0", "-0, 7-", "100-,-0"} {
		p := d.get(path(t, file.DirectLink), "Range", "bytes="+ranges)
		if p.StatusCode != http.StatusRequestedRangeNotSatisfiable || p.Header.Get("Content-Range") != "bytes */7" {
			t.Errorf("%q: %s, %v", ranges, p.Status, p.Header)
		}
	}
	expectPage(t, d.get(path(t, file.DirectLink), "Range", "bytes=--0"), http.StatusRequestedRangeNotSatisfiable, "")
	admin.expectDownloads("x", "0")
	expectPage(t, d.get(path(t, file.DirectLink), "Range", "bytes=-0,5-"), http.StatusPartialContent, "nt")
	admin.expectDownloads("x", "1")
	expectPage(t, newDevice(t, s.URL).get(path(t, file.DirectLink), "Range", "bytes=-0", "If-Range", `"other"`), http.StatusOK, "content")

	// There is no part of an empty File, only the whole.
	for _, malformed := range []string{"invalid", "--0", "5", "-0,x", "-", "\u00a0-5", "-5\u00a0"} {
		for name, link := range map[string]string{"x": file.DirectLink, "empty": empty.DirectLink} {
			if p := newDevice(t, s.URL).get(path(t, link), "Range", "bytes="+malformed); p.StatusCode != http.StatusRequestedRangeNotSatisfiable {
				t.Errorf("%q of %s: %s", malformed, name, p.Status)
			}
		}
	}
	admin.expectDownloads("empty", "0")
	for _, ranges := range []string{"-0", "-5", "0-", "-0,-5"} {
		if p := d.get(path(t, empty.DirectLink), "Range", "bytes="+ranges); p.StatusCode != http.StatusOK || p.Header.Get("Content-Range") != "" {
			t.Errorf("%q of an empty File: %s, %v", ranges, p.Status, p.Header)
		}
	}
	admin.expectDownloads("empty", "1")
}

func TestButtonTellsRecipientsApart(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file, other := admin.upload("x", "content").File, admin.upload("y", "other").File

	// Two people behind the same address, and somebody whose browser takes no cookies.
	a, b, c := deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.1"), deviceAt(t, s, "192.0.2.1")
	c.http.Jar = nil
	for _, step := range []struct {
		d     *device
		count string
	}{{a, "1"}, {b, "2"}, {a, "2"}, {c, "3"}, {c, "3"}, {b, "3"}} {
		expectPage(t, step.d.pressButton(file.Link), http.StatusOK, "content")
		admin.expectDownloads("x", step.count)
	}
	a.address = "192.0.2.2" // a phone that has changed networks
	expectPage(t, a.get(path(t, file.DirectLink), "Range", "bytes=3-"), http.StatusPartialContent, "tent")
	admin.expectDownloads("x", "3")

	expectPage(t, a.pressButton(other.Link), http.StatusOK, "other")
	admin.expectDownloads("y", "1")
	s.wait(24 * time.Hour)
	expectPage(t, a.pressButton(file.Link), http.StatusOK, "content")
	admin.expectDownloads("x", "4")
}

func TestCookieOfRecipient(t *testing.T) {
	for _, base := range []string{"", "https://files.example.com"} {
		s := startServiceIn(t, t.TempDir(), base, 0)
		admin := newDevice(t, s.URL)
		if base == "" {
			admin = signedInDevice(t, s.URL)
		} else {
			// The jar does not return cookies for HTTPS over HTTP.
			token := admin.signIn(adminName, adminPassword).Cookies()[0]
			admin.http.Jar = nil
			admin.http.Transport = withCookie{token.Name + "=" + token.Value}
		}
		file := admin.upload("a b", "content").File
		d := newDevice(t, s.URL)
		d.http.Jar = nil
		expectNoCookie(t, d.get(path(t, file.Link)).Response)
		expectNoCookie(t, d.get(path(t, file.DirectLink)).Response)

		p := d.send(http.MethodPost, path(t, file.Link), nil)
		paths := map[string]bool{}
		value := ""
		for _, c := range p.Cookies() {
			paths[c.Path] = true
			value = c.Value
			if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Secure != (base != "") || c.MaxAge != 24*3600 || c.Domain != "" ||
				strings.HasPrefix(c.Name, "__Secure-") != (base != "") {
				t.Errorf("the cookie is not protected: %s", c.Raw)
			}
		}
		// So a browser sends only the one of the File it asks for, however many it has.
		if len(paths) != 2 || !paths["/"+file.ID] || !paths["/d/"+file.ID] {
			t.Errorf("the cookies are for %v", paths)
		}
		if to := p.Header.Get("Location"); to != path(t, file.DirectLink) || len(value) < 26 || strings.Contains(to, value) {
			t.Errorf("the identifier is %q and the redirect goes to %q", value, to)
		}

		// The Download makes the cookie last as long as its window.
		p = d.get(path(t, file.DirectLink), "Cookie", p.Cookies()[0].Name+"="+value)
		if cookies := p.Cookies(); len(cookies) != 2 || cookies[0].Value != value || cookies[0].MaxAge != 24*3600 {
			t.Errorf("the Download has set %v", cookies)
		}
		s.expectNotStored(t, value)
	}
}

type withCookie struct{ cookie string }

func (c withCookie) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Cookie", c.cookie)
	return http.DefaultTransport.RoundTrip(r)
}

// expectNotStored expects that a text is nowhere in the database.
func (s *service) expectNotStored(t *testing.T, text string) {
	t.Helper()
	for _, name := range must(filepath.Glob(filepath.Join(s.dataDir, "dfs.db*"))) { // the WAL is only there while the server runs
		if strings.Contains(string(must(os.ReadFile(name))), text) {
			t.Errorf("%s has %q in it", name, text)
		}
	}
}

// Simultaneous requests that begin the same Download are one, and those of different
// Recipients are not.
func TestSimultaneousStarts(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", testContent(100_000)).File
	var answers []<-chan page
	for i := range 24 {
		d := deviceAt(t, s, "192.0.2."+string(rune('1'+i%3)))
		answers = append(answers, d.sendInBackground(d.request(http.MethodGet, path(t, file.DirectLink), nil, "Range", "bytes=0-49999")))
	}
	for _, answer := range answers {
		if p := <-answer; p.Response == nil || p.StatusCode != http.StatusPartialContent {
			t.Errorf("got %v", p.Response)
		}
	}
	admin.expectDownloads("x", "3")
}

// A copy of the database alone must not be enough to find an address by trying all.
func TestFingerprints(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	download := func(count string) {
		t.Helper()
		env, stop := startServer(t, dir, "DFS_TRUSTED_PROXIES", "127.0.0.1")
		defer stop()
		admin := signedInDevice(t, "http://"+env["DFS_LISTEN"])
		if len(admin.files().Files) == 0 {
			admin.upload("x", "content")
		}
		id := admin.fileID("x")
		d := newDevice(t, admin.base)
		d.address = recipientAddress
		expectPage(t, d.get("/d/"+id+"/x"), http.StatusOK, "content")
		admin.expectDownloads("x", count)
	}
	download("1")
	download("1") // also after a restart

	key := filepath.Join(dir, "fingerprint.key")
	if info := must(os.Stat(key)); info.Mode().Perm() != 0o600 || info.Size() < 32 {
		t.Errorf("the key has mode %v and %d bytes", info.Mode(), info.Size())
	}
	s := &service{dataDir: dir}
	s.expectNotStored(t, recipientAddress)
	s.expectNotStored(t, string(must(os.ReadFile(key))))

	// With another key, the same address has another fingerprint.
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	download("2")
	if err := os.WriteFile(key, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(t.Context(), nil, func(name string) string {
		return map[string]string{"DFS_BASE_URL": "http://localhost", "DFS_DATA_DIR": dir, "DFS_LISTEN": "127.0.0.1:0"}[name]
	}, nil, io.Discard, io.Discard); err == nil {
		t.Error("the server has started with a damaged key")
	}
}

func TestFingerprintsAreDeletedAfter24Hours(t *testing.T) {
	s := startBehindProxy(t)
	admin := signedInDevice(t, s.URL)
	file := admin.upload("x", "content").File
	expectStored := func(want int) {
		t.Helper()
		s.ForgetRecipients()
		if got := s.count(t, "download_windows"); got != want {
			t.Fatalf("%d fingerprints are stored, want %d", got, want)
		}
	}
	deviceAt(t, s, "192.0.2.1").get(path(t, file.DirectLink))
	s.wait(time.Hour)
	deviceAt(t, s, "192.0.2.2").get(path(t, file.DirectLink))
	s.wait(23*time.Hour - time.Second)
	expectStored(2)
	s.damage(t, `INSERT INTO download_windows WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 2500)
		SELECT randomblob(32), 0 FROM c`)
	s.wait(time.Second)
	expectStored(1)
	s.wait(time.Hour)
	expectStored(0)
	admin.expectDownloads("x", "2")
}
