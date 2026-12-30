package main

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func TestLanguageFollowsBrowser(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	for header, want := range map[string]string{
		"":                                    "en",
		"hu":                                  "hu",
		"hu-HU,hu;q=0.9,en-US;q=0.8,en;q=0.7": "hu",
		"en-US,en;q=0.9,hu;q=0.8":             "en",
		"en;q=0.5, HU;q=0.8":                  "hu",
		"de-DE,de;q=0.9,hu;q=0.5":             "hu",
		"de,fr;q=0.5":                         "en",
		"hu;q=0,de":                           "en",
		"hu;q=nonsense":                       "en",
		"*":                                   "en",
	} {
		text := map[string]string{"en": "Password", "hu": "Jelszó"}[want]
		p := d.get("/-/sign-in", "Accept-Language", header)
		if !strings.Contains(p.body, `<html lang="`+want+`">`) || !strings.Contains(p.body, text) {
			t.Errorf("Accept-Language %q did not give %q", header, want)
		}
	}
}

func TestEveryPageInBothLanguages(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	for path, titles := range map[string][2]string{
		"/-/":                  {"Files", "Fájlok"},
		"/-/?password-changed": {"Password changed.", "A jelszó módosult."},
		"/-/password":          {"Change password", "Jelszó módosítása"},
		"/-/sign-in":           {"Username", "Felhasználónév"},
		"/-/users/2/files":     {"Keep", "Marad"},
		"/no-such-page":        {"Not available", "Nem elérhető"},
	} {
		for i, lang := range []string{"en", "hu"} {
			p := d.get(path, "Accept-Language", lang)
			if p.StatusCode >= 500 || !strings.Contains(p.body, titles[i]) {
				t.Errorf("%s in %s: %s\n%s", path, lang, p.Status, p.body)
			}
			if !strings.Contains(p.body, `name="viewport"`) {
				t.Errorf("%s is not laid out for phones", path)
			}
		}
	}
	expectPage(t, d.api(http.MethodDelete, "session", nil, "Origin", "https://evil.example", "Accept-Language", "hu"),
		http.StatusForbidden, "másik webhelyről")
	expectPage(t, d.api(http.MethodPost, "session", signInBody{}, "Accept-Language", "hu"),
		http.StatusUnauthorized, "Hibás felhasználónév vagy jelszó.")
}

// The Download Page shows the kind of a File, if the end of its name says it.
func TestKindOfFile(t *testing.T) {
	s := startService(t)
	d := signedInDevice(t, s.URL)
	for name, want := range map[string]string{
		"a.zip": "ZIP", "a.tar.gz": "GZ", "a..mp4": "MP4", "x.b": "B", "photos 2026.JPEG": "JPEG",
		"a": "File", ".bashrc": "File", "a.": "File", "a.b c": "File", "a.<b>": "File", "a.torrent": "File", "a.képe": "File", "a.zip ": "File",
	} {
		p := d.get(path(t, d.upload(name, "x").File.Link))
		expectPage(t, p, http.StatusOK, `<div class="kind" aria-hidden="true">`+want+`</div>`)
		if strings.Contains(p.body, "Expir") || strings.Contains(p.body, "expir") {
			t.Errorf("the Download Page says something about the expiry:\n%s", p.body)
		}
	}
}

func TestStyleSheet(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	p := d.get("/-/sign-in")
	link := regexp.MustCompile(`<link rel="stylesheet" href="([^"]+)"`).FindStringSubmatch(p.body)
	if link == nil {
		t.Fatal("the page has no style sheet")
	}
	css := d.get(link[1])
	expectPage(t, css, http.StatusOK, "prefers-color-scheme: dark")
	if got := css.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/css") {
		t.Errorf("the style sheet is served as %q", got)
	}
}

func TestPageHeaders(t *testing.T) {
	d := newDevice(t, startService(t).URL)
	p := d.get("/-/sign-in")
	for name, want := range map[string]string{
		"X-Robots-Tag":            "noindex",
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-store",
		"Content-Security-Policy": "frame-ancestors 'none'",
	} {
		if got := p.Header.Get(name); !strings.Contains(got, want) {
			t.Errorf("%s is %q, want %q in it", name, got, want)
		}
	}
}
