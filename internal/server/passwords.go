package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/store"
)

// proofLifetime is for how long a browser can start Downloads of a File after it has given
// the right Download Password.
const proofLifetime = 24 * time.Hour

// proof returns what a browser gets that has given the Download Password of file at a time,
// in Unix seconds. It is only good for the password that the File has now: every hash is
// different, even of the same password.
func (s *Server) proof(file store.File, at int64) string {
	// A key of its own, because the other one is for fingerprints of Recipients.
	key := hmac.New(sha256.New, s.fingerprintKey)
	io.WriteString(key, "proof of a Download Password")
	mac := hmac.New(sha256.New, key.Sum(nil))
	fmt.Fprintf(mac, "%s %d %s", file.UploadID, at, file.PasswordHash)
	return strconv.FormatInt(at, 10) + "." + hex.EncodeToString(mac.Sum(nil))
}

// setProof hands a browser its proof. That can be needed until the Download Window of the
// last Download has ended that it can start.
func (s *Server) setProof(w http.ResponseWriter, file store.File) {
	s.setFileCookie(w, file, "password", s.proof(file, s.cfg.Now().Unix()), proofLifetime+store.DownloadWindow)
}

// needsPassword reports whether a Recipient still has to give the Download Password of the
// File that v is for. They do not if their browser has a proof. If that is older than
// proofLifetime, it is only good for continuing a Download that this browser has started.
func (s *Server) needsPassword(r *http.Request, v visit) (needed, onlyContinues bool, err error) {
	cookie, err := r.Cookie(s.fileCookie("password"))
	if err != nil {
		return true, false, nil
	}
	atText, _, _ := strings.Cut(cookie.Value, ".")
	at, err := strconv.ParseInt(atText, 10, 64)
	if err != nil || !hmac.Equal([]byte(cookie.Value), []byte(s.proof(v.file, at))) {
		return true, false, nil
	}
	age := s.cfg.Now().Sub(time.Unix(at, 0))
	if age >= 0 && age < proofLifetime {
		return false, false, nil
	}
	if age < 0 || age >= proofLifetime+store.DownloadWindow || s.recipientIdentifier(r) == "" {
		return true, false, nil
	}
	// Not by the address: that can be the window of somebody else.
	isOpen, err := s.cfg.Store.HasDownloadWindow(r.Context(), v.known[:1], s.cfg.Now())
	return !isOpen, isOpen, err
}

// checkPassword reports whether entered is the Download Password of file. If not, it has
// answered the request, which was for a link that starts with prefix. If nothing was
// entered, that is no wrong attempt.
func (s *Server) checkPassword(w http.ResponseWriter, r *http.Request, file store.File, prefix, entered string) bool {
	if entered == "" {
		s.refusePassword(w, r, file, prefix, http.StatusUnauthorized, 0, "download-password-needed")
		return false
	}
	mustWait := func(wait time.Duration) {
		s.refusePassword(w, r, file, prefix, http.StatusTooManyRequests, wait, "wait-for-password")
	}
	target := newFailureKey(clientAddress(r, s.cfg.TrustedProxies), file.UploadID)
	if wait := s.wrongDownloadPasswords.wait(target); wait > 0 {
		mustWait(wait)
		return false
	}
	// Each of those that wait for the check takes some memory.
	select {
	case s.downloadPasswordPlaces <- struct{}{}:
		defer func() { <-s.downloadPasswordPlaces }()
	default:
		w.Header().Set("Retry-After", "5")
		s.refusePassword(w, r, file, prefix, http.StatusServiceUnavailable, 0, "too-many-passwords")
		return false
	}
	ok, err := password.Matches(r.Context(), entered, file.PasswordHash)
	if err != nil {
		s.fail(w, r, err)
		return false
	}
	// Others may have failed since the check above.
	check := s.wrongDownloadPasswords.wait
	if !ok {
		check = s.wrongDownloadPasswords.failed
	}
	if wait := check(target); wait > 0 {
		mustWait(wait)
		return false
	}
	if !ok {
		s.refusePassword(w, r, file, prefix, http.StatusUnauthorized, 0, "wrong-download-password")
		return false
	}
	s.wrongDownloadPasswords.succeeded(target)
	return true
}

// refusePassword answers a request without the right Download Password. The Download Page
// says why and asks again. For a Direct Link, the browser or program does.
func (s *Server) refusePassword(w http.ResponseWriter, r *http.Request, file store.File, prefix string, status int, wait time.Duration, reason string) {
	result := "found"
	if wait > 0 {
		result = "refused"
	} else if reason == "wrong-download-password" {
		result = "wrong-password"
	}
	s.logLink(r, prefix+file.ID, result)

	page, v := downloadPage, view{Title: "download", File: &file, NeedsPassword: true, Error: reason}
	if prefix == "/d/" {
		page, v = messagePage, view{Title: "download", Text: reason}
		if status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Basic realm="DFS", charset="UTF-8"`)
		}
	}
	if wait > 0 {
		s.renderWait(w, r, status, wait, page, v)
		return
	}
	s.render(w, r, status, page, v)
}

// setDownloadPassword sets or replaces the Download Password of a File. Transfers that are
// running go on.
func (s *Server) setDownloadPassword(w http.ResponseWriter, r *http.Request, user store.User) {
	var given struct {
		Password string `json:"password"`
	}
	if readJSON(w, r, &given) != bodyIsGood {
		s.badRequest(w, r)
		return
	}
	file, ok := s.managedFile(w, r, user)
	if !ok {
		return
	}
	hash, err := password.Hash(r.Context(), given.Password, s.cfg.DownloadPasswordMinLength)
	if errors.Is(err, password.ErrLength) {
		s.refuse(w, r, http.StatusUnprocessableEntity, s.downloadPasswordProblem(r))
		return
	} else if err != nil {
		s.failRequest(w, r, err)
		return
	}
	s.changeDownloadPassword(w, r, user, file, hash)
}

// removeDownloadPassword is no error if there is none.
func (s *Server) removeDownloadPassword(w http.ResponseWriter, r *http.Request, user store.User) {
	if file, ok := s.managedFile(w, r, user); ok {
		s.changeDownloadPassword(w, r, user, file, "")
	}
}

func (s *Server) changeDownloadPassword(w http.ResponseWriter, r *http.Request, user store.User, file store.File, hash string) {
	if err := s.cfg.Store.SetPassword(context.WithoutCancel(r.Context()), user, file.ID, hash); err != nil {
		s.failChange(w, r, err, "download-password-disk-full")
		return
	}
	s.answer(w, r, http.StatusNoContent, nil)
}

// downloadPasswordProblem says that a new Download Password has the wrong length.
func (s *Server) downloadPasswordProblem(r *http.Request) *problem {
	least := s.cfg.DownloadPasswordMinLength
	return newProblem(r, "download-password-length", least).between(int64(least), password.MaxLength)
}
