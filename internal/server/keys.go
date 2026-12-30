package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/davidsarkany/dfs/internal/store"
)

// keyOf returns the API Key of a request, and whether it has one. Such a request is from a
// script. What cannot be a key, because there is more than one, is a wrong one.
func keyOf(r *http.Request) (key string, hasKey bool) {
	given := r.Header.Values("Authorization")
	for _, value := range given {
		scheme, rest, _ := strings.Cut(value, " ")
		if strings.EqualFold(scheme, "Bearer") {
			key, hasKey = strings.TrimSpace(rest), true
		}
	}
	if len(given) > 1 {
		key = ""
	}
	return key, hasKey
}

// requester returns the User on whose behalf a request to an endpoint is, or
// store.ErrNotFound. If they are disabled and use an API Key, the error is store.ErrDisabled.
func (s *Server) requester(r *http.Request) (store.User, error) {
	key, hasKey := keyOf(r)
	if !hasKey {
		return s.user(r)
	}
	user, isUseDue, err := s.cfg.Store.UserOfKey(r.Context(), key, s.cfg.Now())
	if err == nil && isUseDue {
		if err := s.cfg.Store.RecordKeyUse(r.Context(), user, s.cfg.Now()); err != nil && r.Context().Err() == nil {
			// For example, the disk is full. The request can still be useful.
			s.cfg.Log.Warn("cannot record the use of an API Key", "error", err)
		}
	}
	return user, err
}

// signedOut says why a request is not carried out for anybody.
func (s *Server) signedOut(w http.ResponseWriter, r *http.Request) (status int, p *problem) {
	key, hasKey := keyOf(r)
	if !hasKey {
		return http.StatusUnauthorized, newProblem(r, "signed-out")
	}
	// It can have been cut, and its context cancelled, for just this reason.
	if _, _, err := s.cfg.Store.UserOfKey(context.WithoutCancel(r.Context()), key, s.cfg.Now()); errors.Is(err, store.ErrDisabled) {
		return http.StatusForbidden, newProblem(r, "user-disabled")
	}
	w.Header().Set("WWW-Authenticate", "Bearer")
	return http.StatusUnauthorized, newProblem(r, "wrong-key")
}

// withoutKey refuses scripts, whatever they ask for and whoever their User is.
func (s *Server) withoutKey(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, hasKey := keyOf(r); hasKey {
			s.withUser(func(w http.ResponseWriter, r *http.Request, _ store.User) {
				s.refuse(w, r, http.StatusForbidden, newProblem(r, "not-with-key"))
			})(w, r)
			return
		}
		next(w, r)
	}
}

// cutWithKey lets a request be cut when the API Key that it uses is revoked, until end is
// called. After this, the caller must check that the key is still valid.
func (s *Server) cutWithKey(user store.User, cut func()) (end func()) {
	if user.KeyID == 0 {
		return func() {}
	}
	stop := s.keyRequests.start(strconv.FormatInt(user.KeyID, 10), cut)
	return func() { stop() }
}

// keyInfo describes an API Key to its User.
type keyInfo struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	CreatedAt  string `json:"created_at"`
	LastUsedAt string `json:"last_used_at,omitempty"`
	Key        string `json:"key,omitempty"` // only in the answer to its creation
}

func newKeyInfo(k store.APIKey) keyInfo {
	return keyInfo{ID: k.ID, Name: k.Name, CreatedAt: formatTime(k.CreatedAt), LastUsedAt: formatTime(k.LastUsedAt)}
}

func (s *Server) listKeys(w http.ResponseWriter, r *http.Request, user store.User) {
	keys, err := s.cfg.Store.KeysOf(r.Context(), user)
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	list := []keyInfo{}
	for _, k := range keys {
		list = append(list, newKeyInfo(k))
	}
	s.answer(w, r, http.StatusOK, map[string][]keyInfo{"keys": list})
}

func (s *Server) createKey(w http.ResponseWriter, r *http.Request, user store.User) {
	var given struct {
		Name string `json:"name"`
	}
	badName := func() {
		s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "bad-key-name").between(1, store.MaxKeyNameLength))
	}
	switch readJSON(w, r, &given) {
	case bodyIsUnreadable:
		s.badRequest(w, r)
		return
	case bodyIsTooLarge:
		badName()
		return
	}
	k, key, err := s.cfg.Store.CreateKey(r.Context(), user, given.Name, s.cfg.Now())
	if errors.Is(err, store.ErrInvalidKeyName) {
		badName()
		return
	} else if errors.Is(err, store.ErrTooManyKeys) {
		s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "too-many-keys").between(0, store.MaxKeys))
		return
	} else if err != nil {
		s.failKey(w, r, err)
		return
	}
	info := newKeyInfo(k)
	info.Key = key
	s.answer(w, r, http.StatusCreated, info)
}

func (s *Server) revokeKey(w http.ResponseWriter, r *http.Request, user store.User) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.noEndpoint(w, r)
		return
	}
	if err := s.cfg.Store.RevokeKey(context.WithoutCancel(r.Context()), user, id); err != nil {
		s.failKey(w, r, err)
		return
	}
	s.keyRequests.cutAll(strconv.FormatInt(id, 10))
	s.answer(w, r, http.StatusNoContent, nil)
}

// failKey answers a request to change the API Keys that has not succeeded. Nothing has
// changed.
func (s *Server) failKey(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) {
		s.noEndpoint(w, r)
	} else if errors.Is(err, store.ErrDiskFull) {
		s.refuseFullDisk(w, r, err, "keys-disk-full")
	} else {
		s.failRequest(w, r, err)
	}
}
