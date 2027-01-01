package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/store"
	"github.com/davidsarkany/dfs/internal/throttle"
)

// session says who is signed in, and what the pages need to know besides.
type session struct {
	User     sessionUser     `json:"user"`
	Settings sessionSettings `json:"settings"`
	Warning  string          `json:"warning,omitempty"` // about an untrusted proxy, for Admins
}

type sessionUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	IsAdmin  bool   `json:"is_admin"`
}

type sessionSettings struct {
	MaxFileSize int64 `json:"max_file_size"`
	ChunkSize   int64 `json:"chunk_size"`

	DefaultLimits    limitsInfo `json:"default_limits"`
	MaxExpiryDays    int64      `json:"max_expiry_days"`
	MaxDownloadLimit int64      `json:"max_download_limit"`

	// In characters.
	PasswordMinLength         int `json:"password_min_length"`
	DownloadPasswordMinLength int `json:"download_password_min_length"`
	PasswordMaxLength         int `json:"password_max_length"` // of both
}

func (s *Server) getSession(w http.ResponseWriter, r *http.Request, user store.User) {
	answer := session{
		User: sessionUser{ID: user.ID, Username: user.Username, IsAdmin: user.IsAdmin},
		Settings: sessionSettings{
			MaxFileSize: s.cfg.MaxFileSize, ChunkSize: s.cfg.ChunkSize,
			DefaultLimits: newLimitsInfo(s.cfg.DefaultLimits), MaxExpiryDays: store.MaxExpiryDays, MaxDownloadLimit: store.MaxMaxDownloads,
			PasswordMinLength: password.MinLength, DownloadPasswordMinLength: s.cfg.DownloadPasswordMinLength, PasswordMaxLength: password.MaxLength,
		},
	}
	if user.IsAdmin {
		answer.Warning = s.proxyWarning(language(r))
	}
	s.answer(w, r, http.StatusOK, answer)
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	// None of the answers renews an earlier sign-in of this browser.
	refuse := func(status int, p *problem) { writeAnswer(w, r, status, refusal{p}) }
	wrong := func() { refuse(http.StatusUnauthorized, newProblem(r, "wrong-sign-in")) }
	var given struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	switch readJSON(w, r, &given) {
	case bodyIsUnreadable:
		refuse(http.StatusBadRequest, newProblem(r, "bad-request"))
		return
	case bodyIsTooLarge:
		wrong()
		return
	}

	mustWait := func(wait time.Duration) {
		s.logSignIn(r, "refused")
		refuse(http.StatusTooManyRequests, waitProblem(w, r, wait, "wait-for-password"))
	}
	// Unknown Users count too, so that the answer does not reveal who exists.
	target := s.passwordTarget(r, given.Username)
	if wait := s.wrongPasswords.Wait(target); wait > 0 {
		mustWait(wait)
		return
	}
	// Each of those that wait for the check of their password takes some memory. The
	// body has arrived by now, so nobody keeps a place by sending it slowly.
	select {
	case s.signInPlaces <- struct{}{}:
		defer func() { <-s.signInPlaces }()
	default:
		p := newProblem(r, "too-many-sign-ins")
		p.RetryAfter, _ = setRetryAfter(w, 5*time.Second)
		refuse(http.StatusServiceUnavailable, p)
		return
	}

	// If there is no such User, the empty hash makes the check fail as slowly.
	user, err := s.cfg.Store.UserByUsername(r.Context(), given.Username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.failRequest(w, r, err)
		return
	}
	ok, err := password.Matches(r.Context(), given.Password, user.PasswordHash)
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	// Others may have failed since the check above.
	check := s.wrongPasswords.Wait
	if !ok {
		check = s.wrongPasswords.Failed
	}
	if wait := check(target); wait > 0 {
		mustWait(wait)
		return
	}
	var token string
	if ok {
		token, err = s.cfg.Store.SignIn(r.Context(), user, s.cfg.Now())
		if errors.Is(err, store.ErrDisabled) {
			// Whoever knows the password may know that. For everybody else, nothing differs.
			s.wrongPasswords.Succeeded(target)
			s.logSignIn(r, "disabled", "user", user.Username)
			refuse(http.StatusForbidden, newProblem(r, "user-disabled"))
			return
		}
		if err != nil && !errors.Is(err, store.ErrPasswordChanged) {
			s.failRequest(w, r, err)
			return
		}
	}
	if !ok || err != nil { // it can have changed just now
		s.logSignIn(r, "wrong-password")
		wrong()
		return
	}
	s.wrongPasswords.Succeeded(target)
	s.logSignIn(r, "successful", "user", user.Username)
	if old, err := r.Cookie(s.cookieName); err == nil {
		if err := s.cfg.Store.SignOut(r.Context(), old.Value); err != nil {
			s.cfg.Log.Warn("cannot end the previous sign-in", "error", err)
		}
	}
	s.setCookie(w, token)
	writeAnswer(w, r, http.StatusNoContent, nil)
}

// passwordTarget is under what wrong passwords of a User count, whatever they are entered for.
func (s *Server) passwordTarget(r *http.Request, username string) throttle.Key {
	return s.failureKey(r, "user "+strings.ToLower(username))
}

// logSignIn logs the result of an attempt to sign in, if that is allowed. Tools like
// fail2ban read these lines, so they must stay as they are.
//
// Unless the password was right, the line must not have what was entered as the username:
// it could be a password.
func (s *Server) logSignIn(r *http.Request, result string, more ...any) {
	if s.cfg.LogSignInIP {
		s.cfg.Log.With("address", clientAddress(r, s.cfg.TrustedProxies), "result", result).Info("sign-in attempt", more...)
	}
}

// signOut is no error for somebody who is signed out already. But a page that was made for
// somebody else must not end the sign-in of another User.
func (s *Server) signOut(w http.ResponseWriter, r *http.Request) {
	end := func(w http.ResponseWriter, r *http.Request, _ store.User) {
		if cookie, err := r.Cookie(s.cookieName); err == nil {
			if err := s.cfg.Store.SignOut(r.Context(), cookie.Value); err != nil {
				s.failRequest(w, r, err)
				return
			}
		}
		s.setCookie(w, "")
		writeAnswer(w, r, http.StatusNoContent, nil)
	}
	user, err := s.user(r)
	if errors.Is(err, store.ErrNotFound) {
		s.withoutBody(func(w http.ResponseWriter, r *http.Request) { end(w, r, user) })(w, r)
	} else if err != nil {
		s.failRequest(w, r, err)
	} else {
		s.fromTheirPage(end)(w, r, user)
	}
}

// changePassword needs the present password too. Wrong ones count like those for signing in, or
// whoever finds a browser that is signed in could try as many as they like.
func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, user store.User) {
	refuse := func(code string) { s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, code)) }
	badLength := func() { s.refuseUserPassword(w, r) }
	var given struct {
		Current string `json:"current"`
		New     string `json:"new"`
		Repeat  string `json:"repeat"`
	}
	switch readJSON(w, r, &given) {
	case bodyIsUnreadable:
		s.badRequest(w, r)
		return
	case bodyIsTooLarge:
		badLength()
		return
	}

	mustWait := func(wait time.Duration) {
		s.refuse(w, r, http.StatusTooManyRequests, waitProblem(w, r, wait, "wait-for-password"))
	}
	target := s.passwordTarget(r, user.Username)
	if wait := s.wrongPasswords.Wait(target); wait > 0 {
		mustWait(wait)
		return
	}
	ok, err := password.Matches(r.Context(), given.Current, user.PasswordHash)
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	// Others may have failed since the check above.
	check := s.wrongPasswords.Wait
	if !ok {
		check = s.wrongPasswords.Failed
	}
	if wait := check(target); wait > 0 {
		mustWait(wait)
		return
	}
	if !ok {
		refuse("wrong-password")
		return
	}
	if given.New != given.Repeat {
		refuse("passwords-differ")
		return
	}
	hash, err := password.Hash(r.Context(), given.New, password.MinLength)
	if errors.Is(err, password.ErrLength) {
		badLength()
		return
	} else if err != nil {
		s.failRequest(w, r, err)
		return
	}
	cookie, err := r.Cookie(s.cookieName)
	if err != nil {
		s.failRequest(w, r, err) // cannot happen, signedIn has found it
		return
	}
	token, err := s.cfg.Store.ChangePassword(r.Context(), user, cookie.Value, hash, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		s.refuseSignedOut(w, r) // while this request was running
		return
	} else if errors.Is(err, store.ErrPasswordChanged) {
		refuse("wrong-password")
		return
	} else if err != nil {
		s.failRequest(w, r, err)
		return
	}

	s.wrongPasswords.Succeeded(target)
	// This device has a new token too, in case the old one was stolen.
	s.setCookie(w, token)
	writeAnswer(w, r, http.StatusNoContent, nil)
}

// refuseUserPassword says that a new password for signing in has the wrong length.
func (s *Server) refuseUserPassword(w http.ResponseWriter, r *http.Request) {
	s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "password-length").between(password.MinLength, password.MaxLength))
}

// user returns the signed-in User, or store.ErrNotFound.
func (s *Server) user(r *http.Request) (store.User, error) {
	cookie, err := r.Cookie(s.cookieName)
	if err != nil {
		return store.User{}, store.ErrNotFound
	}
	return s.cfg.Store.SignedInUser(r.Context(), cookie.Value, s.cfg.Now())
}

// renewSignIn restarts the lifetime of the sign-in in use, if that is due. It
// belongs at the end of a request: if the password has changed while the request
// was running, the browser must keep its new cookie.
func (s *Server) renewSignIn(w http.ResponseWriter, r *http.Request) {
	cookie, err := r.Cookie(s.cookieName)
	if err != nil {
		return
	}
	renewed, err := s.cfg.Store.RenewSignIn(r.Context(), cookie.Value, s.cfg.Now())
	if err != nil && r.Context().Err() != nil {
		return // the browser is gone, or its chunk was cut; the next request does it
	} else if err != nil {
		// For example, the disk is full. The page can still be useful.
		s.cfg.Log.Warn("cannot renew a sign-in", "error", err)
	} else if renewed {
		s.setCookie(w, cookie.Value)
	}
}

// setCookie hands the browser its token. An empty
// token removes the cookie.
func (s *Server) setCookie(w http.ResponseWriter, token string) {
	cookie := http.Cookie{
		Name:     s.cookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   int(store.SignInLifetime / time.Second),
		Secure:   s.secure(),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	if token == "" {
		cookie.MaxAge = -1
	}
	http.SetCookie(w, &cookie)
}
