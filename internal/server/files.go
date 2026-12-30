package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/davidsarkany/dfs/internal/store"
)

// fileOrders are the values of the query parameter "sort". A minus sign means
// descending.
var fileOrders = map[string]store.FileOrder{
	"-date": store.NewestFirst,
	"date":  store.OldestFirst,
	"-size": store.LargestFirst,
	"size":  store.SmallestFirst,
}

// link opens the Download Page of f.
func (s *Server) link(f store.File) string {
	return s.cfg.BaseURL.String() + linkPath("/", f)
}

func (s *Server) directLink(f store.File) string {
	return s.cfg.BaseURL.String() + linkPath("/d/", f)
}

func linkPath(prefix string, f store.File) string {
	return prefix + f.ID + "/" + url.PathEscape(f.Name)
}

// fileInfo describes a File. What is not there is not limited, or has not happened.
type fileInfo struct {
	ID             string `json:"id"`
	OwnerID        int64  `json:"owner_id"`
	Name           string `json:"name"`
	Size           int64  `json:"size"`
	Link           string `json:"link"`
	DirectLink     string `json:"direct_link"`
	UploadedAt     string `json:"uploaded_at"`
	Downloads      int64  `json:"downloads"`
	LastDownloadAt string `json:"last_download_at,omitempty"`
	ExpiresAt      string `json:"expires_at,omitempty"`
	MaxDownloads   int64  `json:"max_downloads,omitempty"`
	HasPassword    bool   `json:"has_password,omitempty"`
	ExpiredAt      string `json:"expired_at,omitempty"` // only of an Expired File
	RemoveAt       string `json:"remove_at,omitempty"`  // at the earliest, if it is not revived

	// ContentMissing is true for a Missing File. Its links do not work.
	ContentMissing bool `json:"content_missing,omitempty"`
}

// newFileInfo fails with store.ErrNotFound if f has been deleted since it was read.
func (s *Server) newFileInfo(ctx context.Context, f store.File) (fileInfo, error) {
	isMissing, err := s.cfg.Store.IsMissing(ctx, f)
	info := fileInfo{ID: f.ID, OwnerID: f.OwnerID, Name: f.Name, Size: f.Size, Link: s.link(f), DirectLink: s.directLink(f),
		UploadedAt: formatTime(f.UploadedAt), Downloads: f.Downloads, LastDownloadAt: formatTime(f.LastDownloadAt),
		ExpiresAt: formatTime(f.ExpiresAt), MaxDownloads: f.MaxDownloads, HasPassword: f.PasswordHash != "", ContentMissing: isMissing}
	if since, isExpired := f.ExpiredSince(s.cfg.Now()); isExpired {
		removeAt, _ := f.RemovableFrom(s.cfg.ExpiredFileTTL, s.cfg.Now())
		info.ExpiredAt, info.RemoveAt = formatTime(since), formatTime(s.notBeforeKeepUntil(removeAt))
	}
	return info, err
}

// notBeforeKeepUntil returns when something is removed by itself that could be removed at a
// time: after a restore, that can be later, see mustKeep.
func (s *Server) notBeforeKeepUntil(t time.Time) time.Time {
	if until := s.cfg.Store.KeepUntil(); until.After(t) {
		return until
	}
	return t
}

// mustKeep reports whether nothing may be removed by itself now, because there was a restore
// lately. If that was the wrong Snapshot, it can still be needed. What somebody deletes or
// discards is always removed at once.
func (s *Server) mustKeep() bool {
	return s.cfg.Now().Before(s.cfg.Store.KeepUntil())
}

// fileList is the list of the Files of an Owner.
type fileList struct {
	Files []fileInfo `json:"files"`
	Sort  string     `json:"sort"` // a key of fileOrders
	Used  int64      `json:"used"` // by all of these Files, in bytes
	Free  int64      `json:"free"` // on the server
}

func (s *Server) listOwnFiles(w http.ResponseWriter, r *http.Request, user store.User) {
	s.listFiles(w, r, user)
}

// listFiles answers with the Files of owner, for a User who manages them. If "sort" is
// unknown, the newest one is the first.
func (s *Server) listFiles(w http.ResponseWriter, r *http.Request, owner store.User) {
	list := fileList{Files: []fileInfo{}, Sort: r.URL.Query().Get("sort")}
	if fileOrders[list.Sort] == "" {
		list.Sort = "-date"
	}
	files, err := s.cfg.Store.FilesOf(r.Context(), owner, fileOrders[list.Sort])
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	for _, f := range files {
		info, err := s.newFileInfo(r.Context(), f)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			s.failRequest(w, r, err)
			return
		}
		list.Files = append(list.Files, info)
		list.Used += f.Size
	}
	if list.Free, err = s.cfg.Store.FreeSpace(); err != nil {
		s.failRequest(w, r, err)
		return
	}
	s.answer(w, r, http.StatusOK, list)
}

// managedFile finds a File that the User may manage: their own, or any if they are an Admin.
// If it returns false, it has answered the request.
func (s *Server) managedFile(w http.ResponseWriter, r *http.Request, user store.User) (store.File, bool) {
	file, err := s.cfg.Store.File(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) || err == nil && file.OwnerID != user.ID && !user.IsAdmin {
		s.noEndpoint(w, r)
		return file, false
	} else if err != nil {
		s.failRequest(w, r, err)
		return file, false
	}
	return file, true
}

// managedFileInfo describes a File to a User who manages it.
type managedFileInfo struct {
	fileInfo
	LongestExpiry *longestExpiry `json:"longest_expiry,omitempty"` // only if User Limits apply to it
}

// longestExpiry is what a User can choose at most when they change the expiry of a File.
type longestExpiry struct {
	At     string `json:"at"`
	Days   int64  `json:"days"`    // the most whole days from now; 0 if there is less than one left
	IsOver bool   `json:"is_over"` // they can only keep the expiry
}

func (s *Server) getFile(w http.ResponseWriter, r *http.Request, user store.User) {
	file, ok := s.managedFile(w, r, user)
	if !ok {
		return
	}
	longest, err := s.cfg.Store.LongestExpiry(r.Context(), user, file, s.cfg.Now())
	if err != nil {
		s.failRequest(w, r, err)
		return
	}
	described, err := s.newFileInfo(r.Context(), file)
	if errors.Is(err, store.ErrNotFound) {
		s.noEndpoint(w, r)
		return
	} else if err != nil {
		s.failRequest(w, r, err)
		return
	}
	info := managedFileInfo{fileInfo: described}
	if longest != nil {
		info.LongestExpiry = &longestExpiry{formatTime(longest.At), longest.Days, longest.IsOver}
	}
	s.answer(w, r, http.StatusOK, info)
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request, user store.User) {
	file, ok := s.managedFile(w, r, user)
	if !ok {
		return
	}
	// Even if the browser is gone, a deletion must not stop halfway.
	ctx := context.WithoutCancel(r.Context())
	if err := s.cfg.Store.DeleteFile(ctx, user, file.ID); err != nil {
		s.failChange(w, r, err, "delete-disk-full")
		return
	}
	s.downloads.cutAll(file.ID)
	if err := s.cfg.Store.RemoveContent(ctx); err != nil {
		// The File is gone for everyone. The next call tries again.
		s.cfg.Log.Error("cannot remove the content of a deleted File", "error", err)
	}
	s.answer(w, r, http.StatusNoContent, nil)
}

// failChange answers a request to change a File that has not succeeded. The code is for the
// case that the disk is full. Nothing has changed.
func (s *Server) failChange(w http.ResponseWriter, r *http.Request, err error, code string) {
	if errors.Is(err, store.ErrNotFound) { // it has just been removed
		s.noEndpoint(w, r)
	} else if errors.Is(err, store.ErrDiskFull) {
		s.refuseFullDisk(w, r, err, code)
	} else {
		s.failRequest(w, r, err)
	}
}

func (s *Server) downloadPage(w http.ResponseWriter, r *http.Request) {
	v, ok := s.openLink(w, r, "/")
	if !ok {
		return
	}
	s.logLink(r, "/"+v.file.ID, "found")
	s.render(w, r, http.StatusOK, downloadPage, view{Title: "download", File: &v.file, NeedsPassword: v.needsPassword})
}

// download is what a Direct Link leads to.
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	// Start before looking for the File: if it is deleted after that, this
	// download is cut.
	connection := http.NewResponseController(w)
	end := s.downloads.start(r.PathValue("id"), func() { connection.SetWriteDeadline(longAgo) })
	defer func() {
		if end() {
			panic(http.ErrAbortHandler) // close the connection, so nobody takes the content for complete
		}
	}()

	v, ok := s.openLink(w, r, "/d/")
	if !ok {
		return
	}
	if v.needsPassword {
		_, entered, _ := r.BasicAuth() // nobody needs a username, so it can be anything
		if !s.checkPassword(w, r, v.file, "/d/", entered) {
			return
		}
	}
	content, err := s.cfg.Store.OpenContent(v.file)
	if errors.Is(err, store.ErrContentMissing) {
		// It was there when openLink looked. Checking a password takes a moment.
		if _, err := s.isMissing(r, v.file); err != nil && !errors.Is(err, store.ErrNotFound) {
			s.fail(w, r, err)
			return
		}
		s.refuseMissingLink(w, r, v, "/d/")
		return
	} else if err != nil {
		s.fail(w, r, err)
		return
	}
	defer content.Close()
	s.logLink(r, "/d/"+v.file.ID, "found")

	answer := &contentAnswer{ResponseWriter: w, header: http.Header{}, start: func() error { return s.startDownload(w, r, v) }}
	h := answer.Header()
	// Never let a browser show or run the content under our address.
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", contentDisposition(v.file.Name))
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	h.Set("Cache-Control", "private, no-cache")
	// The content of an Upload never changes and its ID is never used again.
	h.Set("ETag", `"`+v.file.UploadID+`"`)
	leaveOutEmptyRanges(r, v.file.Size)
	http.ServeContent(answer, r, "", v.file.UploadedAt, content)
	if errors.Is(answer.startErr, store.ErrNotFound) {
		// It has expired since the check above.
		s.refuseMissingLink(w, r, v, "/d/")
	} else if answer.startErr != nil {
		s.fail(w, r, answer.startErr)
	}
}

// refuseMissingLink answers a visit to a File that has been there when it began, but is not any
// more. That is like any other link that leads to nothing.
func (s *Server) refuseMissingLink(w http.ResponseWriter, r *http.Request, v visit, prefix string) {
	if !v.isUser && s.mustWaitForLinks(w, r, prefix, true) {
		return
	}
	s.logLink(r, prefix+v.file.ID, "missing")
	s.notAvailable(w, r)
}

// isMissing reports whether file is a Missing File, and says so in the log, because the
// maintainer should know. A File that has just been deleted is none, and nothing is wrong: then
// the error is store.ErrNotFound.
func (s *Server) isMissing(r *http.Request, file store.File) (bool, error) {
	isMissing, err := s.cfg.Store.IsMissing(r.Context(), file)
	if isMissing {
		s.cfg.Log.Error("a link leads to a File whose content is missing", "file", file.ID)
	}
	return isMissing, err
}

// possibleID matches what can be the ID of a File, whatever DFS_ID_LENGTH was when it
// was uploaded. Other paths are not links, for example those that browsers ask for by
// themselves, like /favicon.ico.
var possibleID = regexp.MustCompile("^[A-Za-z0-9]{4,64}$")

// visit is a request for the link of a File by somebody who may open it.
type visit struct {
	file    store.File
	known   []store.Recipient // how the visitor is known; not used for the Owner
	isUser  bool
	isOwner bool

	needsPassword bool // they still have to give the Download Password
	onlyContinues bool // they may continue a Download, but not start one
}

// openLink finds the File of a link that starts with prefix. Only the ID
// counts: if the name is wrong, it redirects to the correct link. If it returns
// false, it has answered the request. Otherwise the caller still has to ask for the
// Download Password, if that is necessary, and to log how it went.
//
// An Expired File does not exist for anybody but its Owner and the Recipients whose
// Download Window is open. A Missing File does not exist for anybody.
//
// An address that asks for too many non-existing links has to wait. While it
// does, the answer does not say whether a link exists.
func (s *Server) openLink(w http.ResponseWriter, r *http.Request, prefix string) (visit, bool) {
	id := r.PathValue("id")
	if !possibleID.MatchString(id) {
		s.notAvailable(w, r)
		return visit{}, false
	}
	// Signed-in Users never wait, and their requests do not count.
	user, err := s.user(r)
	isUser := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, err)
		return visit{}, false
	}
	if !isUser && s.mustWaitForLinks(w, r, prefix, false) {
		return visit{}, false
	}

	file, err := s.cfg.Store.File(r.Context(), id)
	isMissing := errors.Is(err, store.ErrNotFound)
	v := visit{file: file, isUser: isUser, isOwner: isUser && user.ID == file.OwnerID}
	if err == nil && !v.isOwner {
		v.known = s.recipients(r, file)
		if _, isExpired := file.ExpiredSince(s.cfg.Now()); isExpired {
			var isOpen bool
			isOpen, err = s.cfg.Store.HasDownloadWindow(r.Context(), v.known, s.cfg.Now())
			isMissing = !isOpen
		}
	}
	if err == nil && !isMissing {
		isMissing, err = s.isMissing(r, file)
		isMissing = isMissing || errors.Is(err, store.ErrNotFound)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.fail(w, r, err)
		return visit{}, false
	}
	// Other requests may have failed since the check above.
	if !isUser && s.mustWaitForLinks(w, r, prefix, isMissing) {
		return visit{}, false
	}
	if isMissing {
		s.logLink(r, prefix+id, "missing")
		s.notAvailable(w, r)
		return visit{}, false
	}
	if r.PathValue("name") != file.Name {
		s.logLink(r, prefix+id, "found")
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, linkPath(prefix, file), http.StatusFound)
		return visit{}, false
	}
	if file.PasswordHash != "" && !v.isOwner {
		if v.needsPassword, v.onlyContinues, err = s.needsPassword(r, v); err != nil {
			s.fail(w, r, err)
			return visit{}, false
		}
	}
	return v, true
}

// mustWaitForLinks reports whether the address of r has to wait before it can open
// links. If so, it has answered the request. Otherwise, a missing link counts.
func (s *Server) mustWaitForLinks(w http.ResponseWriter, r *http.Request, prefix string, isMissing bool) bool {
	check := s.missingLinks.wait
	if isMissing {
		check = s.missingLinks.failed
	}
	wait := check(newFailureKey(clientAddress(r, s.cfg.TrustedProxies), ""))
	if wait == 0 {
		return false
	}
	s.logLink(r, prefix+r.PathValue("id"), "refused")
	s.renderWait(w, r, http.StatusTooManyRequests, wait, messagePage, view{Title: "wait", Text: "wait-for-links"})
	return true
}

// logLink logs who has opened a link, if that is allowed. The result is "found", "missing",
// "refused" if they have to wait, or "wrong-password". Addresses get into the log
// only here, in checkProxy and in logSignIn. Each needs its setting.
func (s *Server) logLink(r *http.Request, link, result string) {
	if s.cfg.LogRecipientIP {
		s.cfg.Log.Info("link opened", "address", clientAddress(r, s.cfg.TrustedProxies), "link", link, "result", result)
	}
}

// contentDisposition makes browsers save the content under its original name.
func contentDisposition(name string) string {
	// Browsers use the second, encoded form. The first is for simple programs,
	// which mostly expect UTF-8 but cannot unescape anything.
	simple := strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || c == '"' || c == '\\' {
			return '_'
		}
		return c
	}, name)
	// PathEscape leaves some characters alone that are not allowed here.
	encoded := strings.NewReplacer("=", "%3D", ":", "%3A", "@", "%40").Replace(url.PathEscape(name))
	return `attachment; filename="` + simple + `"; filename*=UTF-8''` + encoded
}
