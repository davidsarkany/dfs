package server

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"html/template"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/davidsarkany/dfs/internal/store"
)

//go:embed templates/*.html
var templateFiles embed.FS

//go:embed static/*
var staticFiles embed.FS

var (
	downloadPage = parsePage("download")
	messagePage  = parsePage("message")

	// scripts are the names of all modules in JavaScript.
	scripts = func() (names []string) {
		for _, file := range must(staticFiles.ReadDir("static")) {
			if strings.HasSuffix(file.Name(), ".js") {
				names = append(names, file.Name())
			}
		}
		return names
	}()

	// staticVersion is part of the URLs of static files, so that browsers can
	// cache them for good and still see new ones after an upgrade.
	staticVersion = func() string {
		hash := sha256.New()
		for _, file := range must(staticFiles.ReadDir("static")) {
			hash.Write(must(staticFiles.ReadFile("static/" + file.Name())))
		}
		return hex.EncodeToString(hash.Sum(nil)[:6])
	}()
)

// page is one of the pages for signed-in Users, or the one for signing in. What the server
// sends is the same for everybody, except for the language: the frame has only texts, and
// JavaScript gets the data from the endpoints. Even whether somebody is signed in, or may
// see the page, is not known before.
type page struct {
	name     string // of its template, and for the script
	title    string // a key of texts
	template *template.Template
}

// pages has all of them, by path.
var pages = map[string]page{
	"/-/{$}":                 newPage("home", "start-page"),
	"/-/sign-in":             newPage("sign-in", "sign-in"),
	"/-/password":            newPage("password", "change-password"),
	"/-/keys":                newPage("keys", "api-keys"),
	"/-/users":               newPage("users", "users"),
	"/-/users/{id}":          newPage("user", "user"),
	"/-/users/{id}/files":    newPage("files-of-user", "files"),
	"/-/users/{id}/password": newPage("user-password", "set-user-password"),
	"/-/users/{id}/limits":   newPage("user-limits", "user-limits"),
	"/-/users/{id}/delete":   newPage("delete-user", "delete-user"),
}

func newPage(name, title string) page {
	return page{name, title, parsePage(name)}
}

func parsePage(name string) *template.Template {
	files := []string{"templates/" + name + ".html"}
	for _, shared := range []string{"layout", "icons", "new-password", "file-list", "panel", "not-oneself"} {
		files = append(files, "templates/"+shared+".html")
	}
	return template.Must(template.ParseFS(templateFiles, files...))
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// view is what the templates see. Title, Error and Text are keys of texts.
type view struct {
	Title  string
	Error  string
	Text   string
	Number int // in Error or Text, if there is one: the minutes to wait

	File          *store.File // the one to download
	NeedsPassword bool        // to do that

	Page string // the name of a page, see there; empty if this one has everything already

	Lang          string // set by render
	StaticVersion string // set by render
}

// T returns a text in the language of the page. Without args, it still has the places for
// them. Then the script fills them.
func (v view) T(key string, args ...any) string {
	return text(v.Lang, key, args...)
}

// Scripts are the modules that a page needs. Browsers can get all of them at once.
func (v view) Scripts() []string { return scripts }

// ErrorText is Error in the language of the page.
func (v view) ErrorText() string { return v.withNumber(v.Error) }

// BodyText is Text in the language of the page.
func (v view) BodyText() string { return v.withNumber(v.Text) }

func (v view) withNumber(key string) string {
	if v.Number > 0 {
		return v.T(key, v.Number)
	}
	return v.T(key)
}

// passwordField is a field in which a new password can be entered or generated.
type passwordField struct {
	view
	ID, Name      string
	Rule, Problem string // Problem is what to say if the length is wrong
}

// DownloadPasswordField needs an ID, because a page can have several.
func (v view) DownloadPasswordField(id string) passwordField {
	return passwordField{v, id, v.T("new-download-password"), v.T("download-password-rule"), v.T("download-password-length")}
}

func (v view) UserPasswordField() passwordField {
	return passwordField{v, "user-password", v.T("new-password"), v.T("user-password-rule"), v.T("password-length")}
}

// Size writes a number of bytes for people.
func (v view) Size(size int64) string {
	return formatSize(v.Lang, size)
}

// possibleKind matches what can be the kind of a file at the end of its name. Everything else
// is only a part of the name.
var possibleKind = regexp.MustCompile(`.\.([A-Za-z0-9]{1,5})$`)

// Kind is the kind of the File to download, like "ZIP", or empty if its name does not say it.
func (v view) Kind() string {
	if match := possibleKind.FindStringSubmatch(v.File.Name); match != nil {
		return strings.ToUpper(match[1])
	}
	return ""
}

// frame sends a page without any data.
func (s *Server) frame(p page) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.render(w, r, http.StatusOK, p.template, view{Title: p.title, Page: p.name})
	}
}

func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, page *template.Template, v view) {
	v.Lang = language(r)
	v.StaticVersion = staticVersion
	var body bytes.Buffer
	if err := page.ExecuteTemplate(&body, "layout.html", v); err != nil {
		s.cfg.Log.Error("cannot render page", "path", r.URL.Path, "error", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", v.Lang)
	h.Set("Vary", "Accept-Language, Cookie")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy",
		"default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(status)
	w.Write(body.Bytes())
}

// renderWait says when to try again, on the page and for programs.
func (s *Server) renderWait(w http.ResponseWriter, r *http.Request, status int, wait time.Duration, page *template.Template, v view) {
	_, v.Number = setRetryAfter(w, wait)
	s.render(w, r, status, page, v)
}

func (s *Server) renderMessage(w http.ResponseWriter, r *http.Request, status int, title, text string) {
	s.render(w, r, status, messagePage, view{Title: title, Text: text})
}

func (s *Server) notAvailable(w http.ResponseWriter, r *http.Request) {
	s.renderMessage(w, r, http.StatusNotFound, "not-available", "not-available-why")
}

// fail reports an error that is not the fault of whoever has opened the page.
func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // the browser is gone, nobody is waiting for an answer
	}
	s.logFailure(r, err)
	s.renderMessage(w, r, http.StatusInternalServerError, "error", "error-why")
}

func (s *Server) logFailure(r *http.Request, err error) {
	s.cfg.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
}
