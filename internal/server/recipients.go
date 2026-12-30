package server

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/textproto"
	"strconv"
	"strings"
	"time"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/store"
)

// fileCookie returns the name of a cookie that is only for one File: "recipient" holds the
// identifier of a Recipient, "password" the proof that they have given the Download Password.
func (s *Server) fileCookie(purpose string) string {
	if s.secure() {
		return "__Secure-dfs-" + purpose // browsers accept this prefix only from HTTPS
	}
	return "dfs-" + purpose
}

// setFileCookie sets such a cookie for the Download Page and one for the Direct Link, both
// only for this File. So however many Files somebody downloads, each request has only one.
func (s *Server) setFileCookie(w http.ResponseWriter, file store.File, purpose, value string, lifetime time.Duration) {
	for _, path := range []string{"/" + file.ID, "/d/" + file.ID} {
		http.SetCookie(w, &http.Cookie{
			Name:     s.fileCookie(purpose),
			Value:    value,
			Path:     path,
			MaxAge:   int(lifetime / time.Second),
			Secure:   s.secure(),
			HttpOnly: true,
			SameSite: http.SameSiteLaxMode,
		})
	}
}

// recipientIdentifier returns what the button on the Download Page has given to the
// browser, or nothing.
func (s *Server) recipientIdentifier(r *http.Request) string {
	cookie, err := r.Cookie(s.fileCookie("recipient"))
	if err != nil {
		return ""
	}
	return cookie.Value
}

// recipients returns how the sender of r is known as a Recipient of file, the best way
// first: by the identifier from the button on its Download Page, if there is one, and by
// the IP address. Nobody who only has the database can tell who that is.
func (s *Server) recipients(r *http.Request, file store.File) []store.Recipient {
	recipient := func(kind, value string) store.Recipient {
		mac := hmac.New(sha256.New, s.fingerprintKey)
		io.WriteString(mac, file.UploadID+" "+kind+" "+value)
		return store.Recipient(mac.Sum(nil))
	}
	var known []store.Recipient
	if identifier := s.recipientIdentifier(r); identifier != "" {
		known = append(known, recipient("cookie", identifier))
	}
	return append(known, recipient("address", addressGroup(clientAddress(r, s.cfg.TrustedProxies)).String()))
}

// setRecipientCookie hands a browser its identifier for file, for as long as a Download
// Window lasts.
func (s *Server) setRecipientCookie(w http.ResponseWriter, file store.File, identifier string) {
	s.setFileCookie(w, file, "recipient", identifier, store.DownloadWindow)
}

// pressDownload is what the button on the Download Page does. It gives the browser an
// identifier and sends it to the content. Only that counts as a Download. If the File has a
// Download Password, the form must have it, unless the browser has given it before.
func (s *Server) pressDownload(w http.ResponseWriter, r *http.Request) {
	v, ok := s.openLink(w, r, "/")
	if !ok {
		return
	}
	if v.needsPassword {
		isTooLarge := false
		if !s.readForm(w, r, func() { isTooLarge = true }) && !isTooLarge {
			return
		}
		entered := r.PostForm.Get("password")
		if isTooLarge { // like every password that is too long: wrong, but not worth a hash
			entered = strings.Repeat("x", password.MaxLength+1)
		}
		if !s.checkPassword(w, r, v.file, "/", entered) {
			return
		}
		s.setProof(w, v.file)
	}
	s.logLink(r, "/"+v.file.ID, "found")
	identifier := cmp.Or(s.recipientIdentifier(r), rand.Text()) // pressing it again must not start another Download
	s.setRecipientCookie(w, v.file, identifier)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, linkPath("/d/", v.file), http.StatusSeeOther)
}

// startDownload is called when it is certain that a visitor will get content, and before
// they do. It counts this as a Download, unless it continues one or they are the Owner.
func (s *Server) startDownload(w http.ResponseWriter, r *http.Request, v visit) error {
	if r.Method == http.MethodHead || v.isOwner || v.onlyContinues {
		return nil
	}
	isNew, err := s.cfg.Store.StartDownload(r.Context(), v.file, v.known, s.cfg.Now)
	if identifier := s.recipientIdentifier(r); isNew && identifier != "" {
		s.setRecipientCookie(w, v.file, identifier) // so that it lasts as long as the window
	}
	return err
}

// ForgetRecipients deletes what is known about Recipients whose Download Window has
// ended. It must be called regularly.
func (s *Server) ForgetRecipients(ctx context.Context) {
	if err := s.cfg.Store.ForgetRecipients(ctx, s.cfg.Now()); err != nil && ctx.Err() == nil {
		s.cfg.Log.Error("cannot forget Recipients", "error", err)
	}
}

var errRefused = errors.New("the content must not be sent")

// leaveOutEmptyRanges changes a request for content of this size so that every 206 to it
// has content. ServeContent takes the last 0 bytes for a range like any other, and so the
// last bytes of an empty File, but they cannot be sent. So this replaces them with a range
// that begins after the end. ServeContent leaves that out. If there is no other, it
// answers with 416, or for an empty File with the whole. It also refuses what is malformed.
func leaveOutEmptyRanges(r *http.Request, size int64) {
	ranges, isBytes := strings.CutPrefix(r.Header.Get("Range"), "bytes=")
	if !isBytes {
		return
	}
	parts := strings.Split(ranges, ",")
	for i, part := range parts {
		start, length, _ := strings.Cut(part, "-")
		length = textproto.TrimString(length)
		n, err := strconv.ParseInt(length, 10, 64)
		if textproto.TrimString(start) == "" && err == nil && (n == 0 || size == 0) && length[0] != '-' {
			parts[i] = strconv.FormatInt(size, 10) + "-"
		}
	}
	r.Header.Set("Range", "bytes="+strings.Join(parts, ","))
}

// contentAnswer calls start when it is certain that content will be sent, and before
// anything is. If that returns an error, it sends nothing at all, and the caller still
// has to answer the request.
type contentAnswer struct {
	http.ResponseWriter
	header   http.Header // not sent if start fails
	start    func() error
	startErr error
}

func (a *contentAnswer) Header() http.Header { return a.header }

func (a *contentAnswer) WriteHeader(status int) {
	if status == http.StatusOK || status == http.StatusPartialContent {
		if a.startErr = a.start(); a.startErr != nil {
			return
		}
	}
	maps.Copy(a.ResponseWriter.Header(), a.header)
	a.ResponseWriter.WriteHeader(status)
}

func (a *contentAnswer) Write(p []byte) (int, error) {
	if a.startErr != nil {
		return 0, errRefused
	}
	return a.ResponseWriter.Write(p)
}

// ReadFrom lets the operating system copy the content, like without a contentAnswer.
func (a *contentAnswer) ReadFrom(content io.Reader) (int64, error) {
	if a.startErr != nil {
		return 0, errRefused
	}
	return io.Copy(a.ResponseWriter, content)
}
