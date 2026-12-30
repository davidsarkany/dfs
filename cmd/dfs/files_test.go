package main

import (
	"context"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFilenames(t *testing.T) {
	s := startService(t)
	d, recipient := signedInDevice(t, s.URL), newDevice(t, s.URL)
	for _, name := range []string{
		"árvíztűrő tükörfúrógép (végső).pdf",
		"a\u0301rvi\u0301z, decomposed as on a Mac.txt",
		"  spaces  everywhere  ",
		`"quoted" 'names' \..\..\back\slashes`,
		"new\nline\r\nSet-Cookie: x=y\t\x01\x7f",
		"photo\u202egpj.exe",
		"<img src=x onerror=alert(1)>&amp;.html",
		"100% %41 %2e%2e %zz ?a=b&c=d#e;f+g",
		"..hidden", "...", "-", "~", "con", "日本語 😀.txt", "a=b:c@d,e;f",
		strings.Repeat("ű", 255),
	} {
		content := "content of " + name
		state := d.upload(name, content)

		// The links lead there directly, without a redirect.
		p := recipient.get(path(t, state.File.Link))
		if p.StatusCode != http.StatusOK || !strings.Contains(html.UnescapeString(p.body), name) ||
			strings.ContainsAny(name, "<>&") && strings.Contains(p.body, name) {
			t.Errorf("%q is not on its Download Page: %s\n%s", name, p.Status, p.body)
		}
		if !regexp.MustCompile(`^/[A-Za-z0-9]{8}/[A-Za-z0-9%$&+=:@._~-]+$`).MatchString(path(t, state.File.Link)) {
			t.Errorf("the link of %q is not encoded: %s", name, state.File.Link)
		}
		recipient.expectContent(state, content)

		header := recipient.get(path(t, state.File.DirectLink)).Header
		disposition, params, err := mime.ParseMediaType(encodedOnly(header.Get("Content-Disposition")))
		if err != nil || disposition != "attachment" || params["filename"] != name {
			t.Errorf("%q is saved as %q, %v: %s", name, params["filename"], err, header.Get("Content-Disposition"))
		}
		if header.Get("Set-Cookie") != "" {
			t.Errorf("%q has added a header", name)
		}
		if !slices.ContainsFunc(d.files().Files, func(f listedFile) bool { return f.Name == name }) {
			t.Errorf("%q is not in the list", name)
		}
	}

	// No name has reached the disk.
	for _, entry := range must(os.ReadDir(filepath.Join(s.dataDir, "content"))) {
		if !regexp.MustCompile(`^[A-Z2-7]{26}$`).MatchString(entry.Name()) {
			t.Errorf("there is a file %q on disk", entry.Name())
		}
	}

	for _, name := range []string{"", ".", "..", "/", "../../etc/passwd", "nul\x00byte", strings.Repeat("x", 256), strings.Repeat("x", 1<<20)} {
		if state := d.startUpload(name, 1); state.status != http.StatusUnprocessableEntity || !strings.Contains(state.Error, "filename") {
			t.Errorf("%.20q: %+v", name, state)
		}
	}
	// This is no text at all. Go would replace it without a word.
	expectProblem(t, d.api(http.MethodPost, "uploads", "{\"name\": \"\xff\xfe\", \"size\": 1, \"modified\": 1}"), http.StatusBadRequest, "bad-request")
}

// encodedOnly removes the simple form of the filename, as browsers do.
func encodedOnly(disposition string) string {
	return regexp.MustCompile(`filename="[^"]*"; `).ReplaceAllString(disposition, "")
}

// Programs like curl only know the simple form.
func TestSimpleFilename(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	for name, want := range map[string]string{
		"árvíztűrő kép.png": `filename="árvíztűrő kép.png"`,
		"a\"b\\c\nd":        `filename="a_b_c_d"`,
	} {
		got := d.get(path(t, d.upload(name, "x").File.DirectLink)).Header.Get("Content-Disposition")
		if !strings.Contains(got, want) {
			t.Errorf("%q: %s", name, got)
		}
	}
}

func TestWrongFilenameRedirects(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	file := d.upload("új név.txt", "x").File
	for prefix, link := range map[string]string{"/": file.Link, "/d/": file.DirectLink} {
		for _, wrong := range []string{"", "/", "/old", "/%C3%BAj", "/%ff", "/a/b", "/a%2Fb", "/old?x=y"} {
			p := d.get(prefix + file.ID + wrong)
			if p.StatusCode != http.StatusFound || p.Header.Get("Location") != path(t, link) {
				t.Errorf("%s: %s to %q", prefix+file.ID+wrong, p.Status, p.Header.Get("Location"))
			}
		}
	}
}

func TestUnavailableLinksLookTheSame(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	remove := func(f uploadState) {
		t.Helper()
		expectDone(t, d.deleteFile(f.File.ID))
	}
	deleted := d.upload("x", "deleted")
	remove(deleted)

	// Content that has been damaged on disk must not be sent as if it was whole.
	truncated, missing := d.upload("x", "truncated"), d.upload("x", "missing")
	for _, err := range []error{
		os.Truncate(filepath.Join(s.dataDir, "content", truncated.ID), 3),
		os.Remove(filepath.Join(s.dataDir, "content", missing.ID)),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	recipient := newDevice(t, s.URL)
	want := recipient.get("/no-such-page")
	expectPage(t, want, http.StatusNotFound, "Not available")
	for _, unavailable := range []string{
		path(t, deleted.File.Link), path(t, deleted.File.DirectLink), "/" + deleted.File.ID,
		"/AAAAAAAA/x", "/d/AAAAAAAA/x", "/AAAAAAAA", "/d/AAAAAAAA", "/d/", "/d", "/-/x/y", "/AAAAAAAA/%00",
		path(t, truncated.File.DirectLink), path(t, missing.File.DirectLink),
	} {
		p := recipient.get(unavailable)
		if p.StatusCode != want.StatusCode || p.body != want.body || p.Header.Get("Content-Disposition") != "" {
			t.Errorf("%s: %s\n%s", unavailable, p.Status, p.body)
		}
	}
	remove(missing) // still possible
}

func TestContentIsNeverRendered(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	file := d.upload("page.html", "<script>alert(1)</script>").File
	p := d.get(path(t, file.DirectLink))
	for name, want := range map[string]string{
		"Content-Type":            "application/octet-stream",
		"Content-Disposition":     "attachment;",
		"X-Content-Type-Options":  "nosniff",
		"X-Robots-Tag":            "noindex",
		"Content-Security-Policy": "sandbox",
	} {
		if got := p.Header.Get(name); !strings.Contains(got, want) {
			t.Errorf("%s is %q", name, got)
		}
	}
	if got := d.get(path(t, file.Link)).Header.Get("X-Robots-Tag"); !strings.Contains(got, "noindex") {
		t.Errorf("the Download Page can be indexed: %q", got)
	}
}

func TestDownloadResumesAfterRestart(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir)
	content := testContent(3 << 20)
	state := signedInDevice(t, "http://"+env["DFS_LISTEN"]).upload("x", content)
	link := path(t, state.File.DirectLink)
	first := newDevice(t, "http://"+env["DFS_LISTEN"]).get(link, "Range", "bytes=0-999999")
	stop()

	env, stop = startServer(t, dir)
	defer stop()
	d := newDevice(t, "http://"+env["DFS_LISTEN"])
	again := d.get(link, "Range", "bytes=0-999999")
	for _, validator := range []string{"ETag", "Last-Modified"} {
		if before, after := first.Header.Get(validator), again.Header.Get(validator); before == "" || after != before {
			t.Errorf("%s was %q and is %q after the restart", validator, before, after)
			continue
		}
		rest := d.get(link, "Range", "bytes=1000000-", "If-Range", first.Header.Get(validator))
		if first.StatusCode != http.StatusPartialContent || rest.StatusCode != http.StatusPartialContent || first.body+rest.body != content {
			t.Errorf("with %s %q: %s, then %s", validator, first.Header.Get(validator), first.Status, rest.Status)
		}
	}
	if p := d.get(link, "Range", "bytes=1000000-", "If-Range", `"other"`); p.StatusCode != http.StatusOK || p.body != content {
		t.Errorf("a download of other content was resumed: %s", p.Status)
	}
	if p := d.get(link, "Range", "bytes=-10"); p.body != content[len(content)-10:] {
		t.Errorf("the last bytes are %q", p.body)
	}
	if p := d.get(link, "Range", "bytes=99999999-"); p.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Errorf("beyond the end: %s", p.Status)
	}
}

func TestListOfFiles(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	d.upload("middle", strings.Repeat("x", 1024))
	s.wait(48 * time.Hour)
	d.upload("large", strings.Repeat("x", 2048))
	s.wait(48 * time.Hour)
	d.upload("small", "x")

	for query, want := range map[string][]string{
		"":            {"small", "large", "middle"},
		"?sort=-date": {"small", "large", "middle"},
		"?sort=date":  {"middle", "large", "small"},
		"?sort=-size": {"large", "middle", "small"},
		"?sort=size":  {"small", "middle", "large"},
		"?sort=name;": {"small", "large", "middle"},
	} {
		var list fileList
		decode(t, d.ask("files"+query), &list)
		var names []string
		for _, f := range list.Files {
			names = append(names, f.Name)
		}
		if !slices.Equal(names, want) {
			t.Errorf("%q gives %v, want %v", query, names, want)
		}
		sort, isKnown := strings.CutPrefix(query, "?sort=")
		if !isKnown || sort == "name;" {
			sort = "-date"
		}
		if list.Sort != sort || list.Used != 3*1024+1 || list.Free <= 0 {
			t.Errorf("%q: sorted by %q, %d bytes used, %d free", query, list.Sort, list.Used, list.Free)
		}
	}
	expectPage(t, d.get("/-/", "Accept-Language", "hu"), http.StatusOK, "Az Ön fájljai %s helyet foglalnak. A kiszolgálón %s szabad.")
}

// The script shows these texts, so they must arrive exactly as they are.
func TestTextsForScript(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	for lang, wants := range map[string][]string{
		"en": {"The file cannot be read. If it has been changed, moved or deleted, please choose it again.",
			"Discard the upload of “%s”? What has arrived will be deleted."},
		"hu": {"A fájl nem olvasható. Ha módosult, vagy áthelyezték vagy törölték, kérjük, válassza ki újra.",
			"Elveti ennek a feltöltését: „%s”? Ami megérkezett belőle, törlődik."},
	} {
		var texts []string
		for _, match := range regexp.MustCompile(`\sdata-[a-z-]+="([^"]*)"`).FindAllStringSubmatch(d.get("/-/", "Accept-Language", lang).body, -1) {
			texts = append(texts, html.UnescapeString(match[1]))
		}
		for _, want := range wants {
			if !slices.Contains(texts, want) {
				t.Errorf("%s: %q is not among %q", lang, want, texts)
			}
		}
	}
}

func TestIDsAreNeverIssuedAgain(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	s.nextIDs <- "AAAAAAAA"
	deleted := d.upload("deleted", "deleted")
	expectDone(t, d.deleteFile(deleted.File.ID))

	for _, id := range []string{"AAAAAAAA", "BBBBBBBB", "AAAAAAAA", "BBBBBBBB", "aaaaaaaa"} {
		s.nextIDs <- id
	}
	b, a := d.upload("b", "b"), d.upload("a", "a")
	if deleted.File.ID != "AAAAAAAA" || b.File.ID != "BBBBBBBB" || a.File.ID != "aaaaaaaa" {
		t.Errorf("the IDs are %s, %s and %s", deleted.File.ID, b.File.ID, a.File.ID)
	}
	expectPage(t, d.get("/d/AAAAAAAA/deleted"), http.StatusNotFound, "Not available")
	d.expectContent(b, "b")
	d.expectContent(a, "a")
}

// slowDownload starts a download and reads only its beginning.
func slowDownload(t *testing.T, link string) *http.Response {
	t.Helper()
	// Small buffers, so that most of the content stays in the server.
	dialer := net.Dialer{Control: func(_, _ string, c syscall.RawConn) error {
		return c.Control(func(fd uintptr) { syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 64<<10) })
	}}
	transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, address)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	resp, err := transport.RoundTrip(must(http.NewRequest(http.MethodGet, link, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if _, err := io.ReadFull(resp.Body, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestDeletionCutsDownloads(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	content := strings.Repeat("x", maxFileSize)
	state, other := d.upload("x", content), d.upload("y", content)
	link := s.URL + path(t, state.File.DirectLink)
	downloads := []*http.Response{slowDownload(t, link), slowDownload(t, link)}
	unaffected := slowDownload(t, s.URL+path(t, other.File.DirectLink))

	expectDone(t, d.deleteFile(state.File.ID))
	if _, err := os.Stat(filepath.Join(s.dataDir, "content", state.ID)); !os.IsNotExist(err) {
		t.Errorf("the content is still on disk: %v", err)
	}
	for _, download := range downloads {
		start := time.Now()
		n, err := io.Copy(io.Discard, download.Body)
		if err == nil || n > maxFileSize*3/4 || time.Since(start) > 5*time.Second {
			t.Errorf("the download went on for %d bytes and %v: %v", n, time.Since(start), err)
		}
	}
	if n, err := io.Copy(io.Discard, unaffected.Body); err != nil || n != maxFileSize-1000 {
		t.Errorf("the download of another File ended after %d bytes: %v", n, err)
	}
}

func TestStoppingDoesNotWaitForDownloads(t *testing.T) {
	t.Parallel() // it takes a few seconds
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	env, stop := startServer(t, dir)
	base := "http://" + env["DFS_LISTEN"]
	d := signedInDevice(t, base)
	state := d.upload("x", strings.Repeat("x", maxFileSize))
	slowDownload(t, base+path(t, state.File.DirectLink))
	start := time.Now()
	stop()
	// Docker kills a container after 10 seconds.
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("stopping took %v", took)
	}
}

func TestIDLength(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, err := command(dir, adminPassword, "create-admin", adminName); err != nil {
		t.Fatal(stderr)
	}
	var old []uploadState
	for _, length := range []string{"4", "64", "8"} {
		env, stop := startServer(t, dir, "DFS_ID_LENGTH", length, "DFS_CHUNK_SIZE", "2 mb", "DFS_MAX_FILE_SIZE", "3MB")
		d := signedInDevice(t, "http://"+env["DFS_LISTEN"])
		expectPage(t, d.ask("session"), http.StatusOK, `"max_file_size":3145728,"chunk_size":2097152,`)
		expectPage(t, d.ask("allowance"), http.StatusOK, `"chunk_size":2097152`)
		state := d.upload("x", length)
		if !regexp.MustCompile(`^[A-Za-z0-9]{` + length + `}$`).MatchString(state.File.ID) {
			t.Errorf("with length %s, the ID is %q", length, state.File.ID)
		}
		old = append(old, state)
		for i, state := range old {
			d.expectContent(state, []string{"4", "64", "8"}[i])
		}
		stop()
	}
}

// A HEAD request must not send content, and a cached copy is not sent again.
func TestDownloadWithoutContent(t *testing.T) {
	d := signedInDevice(t, startService(t).URL)
	link := path(t, d.upload("x", "hello").File.DirectLink)
	p := d.send(http.MethodHead, link, nil)
	if p.StatusCode != http.StatusOK || p.ContentLength != 5 || p.Header.Get("Accept-Ranges") != "bytes" {
		t.Errorf("HEAD: %s, %v", p.Status, p.Header)
	}
	if p := d.get(link, "If-None-Match", p.Header.Get("ETag")); p.StatusCode != http.StatusNotModified || p.body != "" {
		t.Errorf("If-None-Match: %s", p.Status)
	}
}
