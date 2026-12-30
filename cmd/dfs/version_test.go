package main

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func setVersion(t *testing.T, v string) {
	before := version
	version = v
	t.Cleanup(func() { version = before })
}

func TestVersion(t *testing.T) {
	if version != "dev" {
		t.Errorf("a build without a version is %q", version)
	}
	setVersion(t, "1.2.3-rc.1")
	// Without any setting, and with a data directory that does not exist.
	dir := filepath.Join(t.TempDir(), "missing")
	stdout, stderr, err := command(dir, "", "version")
	if err != nil || stdout != "1.2.3-rc.1\n" || stderr != "" {
		t.Errorf("got %q, %q, %v", stdout, stderr, err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the data directory: %v", err)
	}
}

func TestVersionInLogOnly(t *testing.T) {
	setVersion(t, "98.76.54-rc.32")
	dir := t.TempDir()
	if log := logOfServer(t, dir); !regexp.MustCompile(`msg="server started" version=98\.76\.54-rc\.32 `).MatchString(log) {
		t.Errorf("the log does not say the version: %s", log)
	}

	s := startService(t)
	d := signedInDevice(t, s.URL)
	for _, path := range []string{"/-/", "/-/health", "/api/v1/session", "/api/v1/allowance", "/api/v1/none", "/none"} {
		resp, err := d.http.Get(s.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var header strings.Builder
		resp.Header.Write(&header)
		if strings.Contains(string(body)+header.String(), version) {
			t.Errorf("%s says the version", path)
		}
		if resp.StatusCode == http.StatusInternalServerError {
			t.Errorf("%s: %s", path, resp.Status)
		}
	}
}
