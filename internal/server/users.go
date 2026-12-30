package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/davidsarkany/dfs/internal/password"
	"github.com/davidsarkany/dfs/internal/store"
)

// Everything here is only for Admins, see adminsOnly. Whether somebody still is one is
// checked again when something changes.

// userInfo describes a User to an Admin.
type userInfo struct {
	ID           int64  `json:"id"`
	Username     string `json:"username"`
	IsAdmin      bool   `json:"is_admin"`
	IsDisabled   bool   `json:"is_disabled"`
	Files        int64  `json:"files"`
	FilesSize    int64  `json:"files_size"`
	Uploads      int64  `json:"uploads"`       // the unfinished ones
	ReservedSize int64  `json:"reserved_size"` // the whole size of those, however much has arrived

	Limits userLimitsInfo `json:"limits"` // also those of an Admin, to whom they do not apply
}

func newUserInfo(u store.UserSummary) userInfo {
	return userInfo{ID: u.ID, Username: u.Username, IsAdmin: u.IsAdmin, IsDisabled: u.IsDisabled,
		Files: u.Files, FilesSize: u.FilesSize, Uploads: u.Uploads, ReservedSize: u.ReservedSize, Limits: newUserLimitsInfo(u.Limits)}
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, _ store.User) {
	users, err := s.cfg.Store.Users(r.Context())
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	list := []userInfo{}
	for _, u := range users {
		list = append(list, newUserInfo(u))
	}
	s.answer(w, r, http.StatusOK, map[string][]userInfo{"users": list})
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request, admin store.User) {
	var given struct {
		Username string `json:"username"`
		Password string `json:"password"`
		IsAdmin  bool   `json:"is_admin"`
	}
	hash, ok := s.readNewPassword(w, r, &given, &given.Password)
	if !ok {
		return
	}
	id, err := s.cfg.Store.CreateUser(context.WithoutCancel(r.Context()), admin, given.Username, hash, given.IsAdmin, s.cfg.NewUserLimits)
	if errors.Is(err, store.ErrInvalidUsername) {
		s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "bad-username"))
		return
	} else if errors.Is(err, store.ErrUsernameTaken) {
		s.refuse(w, r, http.StatusUnprocessableEntity, newProblem(r, "username-taken"))
		return
	} else if err != nil {
		s.failUser(w, r, err)
		return
	}
	s.answer(w, r, http.StatusCreated, map[string]int64{"id": id})
}

// readNewPassword reads a request body into content, and returns the hash of the password
// for signing in that is then in entered. If it returns false, it has answered the request.
func (s *Server) readNewPassword(w http.ResponseWriter, r *http.Request, content any, entered *string) (hash string, ok bool) {
	switch readJSON(w, r, content) {
	case bodyIsUnreadable:
		s.badRequest(w, r)
		return "", false
	case bodyIsTooLarge:
		s.refuseUserPassword(w, r)
		return "", false
	}
	hash, err := password.Hash(r.Context(), *entered, password.MinLength)
	if errors.Is(err, password.ErrLength) {
		s.refuseUserPassword(w, r)
		return "", false
	} else if err != nil {
		s.failRequest(w, r, err)
		return "", false
	}
	return hash, true
}

// subject finds the User that a request is about. If it returns false, it has answered the
// request.
func (s *Server) subject(w http.ResponseWriter, r *http.Request) (store.UserSummary, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.noEndpoint(w, r)
		return store.UserSummary{}, false
	}
	user, err := s.cfg.Store.UserByID(r.Context(), id)
	if err != nil {
		s.failUser(w, r, err)
		return user, false
	}
	return user, true
}

// otherUser is like subject, for what Admins cannot do to themselves.
func (s *Server) otherUser(w http.ResponseWriter, r *http.Request, admin store.User) (store.UserSummary, bool) {
	user, ok := s.subject(w, r)
	if ok && user.ID == admin.ID {
		s.failUser(w, r, store.ErrOneself)
		return user, false
	}
	return user, ok
}

// failUser answers a request about a User that did not succeed. Nothing has changed.
func (s *Server) failUser(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) { // the User has just been deleted, or whoever asks is no longer an Admin
		s.noEndpoint(w, r)
	} else if errors.Is(err, store.ErrOneself) {
		s.refuse(w, r, http.StatusForbidden, newProblem(r, "not-oneself"))
	} else if errors.Is(err, store.ErrDiskFull) {
		s.refuseFullDisk(w, r, err, "user-disk-full")
	} else {
		s.failRequest(w, r, err)
	}
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request, _ store.User) {
	if user, ok := s.subject(w, r); ok {
		s.answer(w, r, http.StatusOK, newUserInfo(user))
	}
}

// changeUser enables or disables a User, or changes their role. One request does only one
// of the two, so that there is never half of a change.
func (s *Server) changeUser(w http.ResponseWriter, r *http.Request, admin store.User) {
	var given struct {
		IsDisabled *bool `json:"is_disabled"`
		IsAdmin    *bool `json:"is_admin"`
	}
	if readJSON(w, r, &given) != bodyIsGood || (given.IsDisabled == nil) == (given.IsAdmin == nil) {
		s.badRequest(w, r)
		return
	}
	user, ok := s.otherUser(w, r, admin)
	if !ok {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	var err error
	if given.IsAdmin != nil {
		err = s.cfg.Store.SetAdmin(ctx, admin, user.ID, *given.IsAdmin)
	} else {
		err = s.cfg.Store.SetDisabled(ctx, admin, user.ID, *given.IsDisabled)
		if err == nil && *given.IsDisabled {
			// A chunk that begins only now finds out by itself, see claimedUpload.
			s.uploads.cutAll(turnKeys(user.ID))
		}
	}
	if err != nil {
		s.failUser(w, r, err)
		return
	}
	s.answer(w, r, http.StatusNoContent, nil)
}

func (s *Server) listFilesOfUser(w http.ResponseWriter, r *http.Request, _ store.User) {
	if user, ok := s.subject(w, r); ok {
		s.listFiles(w, r, user.User)
	}
}

func (s *Server) setUserPassword(w http.ResponseWriter, r *http.Request, admin store.User) {
	user, ok := s.otherUser(w, r, admin)
	if !ok {
		return
	}
	var given struct {
		Password string `json:"password"`
	}
	hash, ok := s.readNewPassword(w, r, &given, &given.Password)
	if !ok {
		return
	}
	if err := s.cfg.Store.SetUserPassword(context.WithoutCancel(r.Context()), admin, user.ID, hash); err != nil {
		s.failUser(w, r, err)
		return
	}
	s.answer(w, r, http.StatusNoContent, nil)
}

// deleteUser deletes a User if "files" in the query is the number of their Files. That is
// what the Admin has seen. Otherwise they have to look again.
func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request, admin store.User) {
	user, ok := s.otherUser(w, r, admin)
	if !ok {
		return
	}
	seen, err := strconv.ParseInt(r.URL.Query().Get("files"), 10, 64)
	if err != nil {
		seen = -1
	}
	ctx := context.WithoutCancel(r.Context()) // it must not stop halfway
	files, err := s.cfg.Store.DeleteUser(ctx, admin, user.ID, seen)
	if errors.Is(err, store.ErrFilesChanged) {
		s.refuse(w, r, http.StatusConflict, newProblem(r, "delete-user-files-changed"))
		return
	} else if err != nil {
		s.failUser(w, r, err)
		return
	}
	for _, id := range files {
		s.downloads.cutAll(id)
	}
	s.uploads.cutAll(turnKeys(user.ID))
	if err := s.cfg.Store.RemoveContent(ctx); err != nil {
		// It is gone for everyone. The next call tries again.
		s.cfg.Log.Error("cannot remove the content of a deleted User", "error", err)
	}
	s.answer(w, r, http.StatusNoContent, nil)
}
