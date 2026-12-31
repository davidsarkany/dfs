package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/davidsarkany/dfs/internal/store"
)

// apiPath is how the paths of all endpoints begin. The pages for signed-in Users do
// everything through these.
const apiPath = "/api/v1/"

func isEndpoint(r *http.Request) bool {
	return strings.HasPrefix(r.URL.Path+"/", apiPath)
}

// problem is what an answer says if the request has not succeeded, always as "error".
type problem struct {
	Code    string `json:"code"`    // for programs; it stays the same
	Message string `json:"message"` // for people, in the language of the browser

	Minutes    int `json:"minutes,omitempty"`     // to wait before the next attempt
	RetryAfter int `json:"retry_after,omitempty"` // the same in seconds, as in the header

	// The range of what would be accepted: characters, bytes or a number.
	Minimum int64 `json:"minimum,omitempty"`
	Maximum int64 `json:"maximum,omitempty"`

	// The latest expiry that would be accepted. The message has it too, written in the same
	// way, so that a page can replace it by the time where the User is.
	Latest string `json:"latest,omitempty"`
}

// problemTexts are the keys of the texts for codes that have not the same name.
var problemTexts = map[string]string{
	"not-available": "not-available-why",
	"cross-site":    "cross-site-why",
	"bad-request":   "bad-form-why",
}

// newProblem describes a problem in the language of the browser. The args belong to the text.
func newProblem(r *http.Request, code string, args ...any) *problem {
	lang := language(r)
	if code == "error" {
		return &problem{Code: code, Message: text(lang, "error") + ". " + text(lang, "error-why")}
	}
	key, ok := problemTexts[code]
	if !ok {
		key = code
	}
	return &problem{Code: code, Message: text(lang, key, args...)}
}

// between adds the range of what would be accepted.
func (p *problem) between(minimum, maximum int64) *problem {
	p.Minimum, p.Maximum = minimum, maximum
	return p
}

// waitProblem is a problem that goes away by waiting. Its text has the minutes. It also
// tells programs, so nothing may have been written to w.
func waitProblem(w http.ResponseWriter, r *http.Request, wait time.Duration, code string) *problem {
	seconds, minutes := setRetryAfter(w, wait)
	p := newProblem(r, code, minutes)
	p.Minutes, p.RetryAfter = minutes, seconds
	return p
}

// setRetryAfter returns how long to wait, rounded up.
func setRetryAfter(w http.ResponseWriter, wait time.Duration) (seconds, minutes int) {
	seconds = int(math.Ceil(wait.Seconds()))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	return seconds, (seconds + 59) / 60
}

// refusal is the body of an answer to a request that has not succeeded.
type refusal struct {
	Error *problem `json:"error"`
}

// answer sends content as JSON, or nothing if that is nil. It is for requests of somebody
// who is signed in, and renews that.
func (s *Server) answer(w http.ResponseWriter, r *http.Request, status int, content any) {
	s.renewSignIn(w, r)
	writeAnswer(w, r, status, content)
}

func (s *Server) refuse(w http.ResponseWriter, r *http.Request, status int, p *problem) {
	s.answer(w, r, status, refusal{p})
}

// writeAnswer is answer without renewing the sign-in.
func writeAnswer(w http.ResponseWriter, r *http.Request, status int, content any) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Vary", "Accept-Language, Cookie, Authorization")
	if content == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	h.Set("Content-Type", "application/json")
	h.Set("Content-Language", language(r))
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(content)
}

// noEndpoint answers a request for something that does not exist, or that whoever asks must
// not know of.
func (s *Server) noEndpoint(w http.ResponseWriter, r *http.Request) {
	writeAnswer(w, r, http.StatusNotFound, refusal{newProblem(r, "not-available")})
}

func (s *Server) badRequest(w http.ResponseWriter, r *http.Request) {
	s.refuse(w, r, http.StatusBadRequest, newProblem(r, "bad-request"))
}

// failRequest reports an error that is not the User's fault. It is no failure if the User has
// just been deleted, or their API Key revoked: that has signed them out.
func (s *Server) failRequest(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		return // the browser is gone, nobody is waiting for an answer
	}
	if errors.Is(err, store.ErrNotAllowed) {
		s.refuseSignedOut(w, r)
		return
	}
	s.logFailure(r, err)
	writeAnswer(w, r, http.StatusInternalServerError, refusal{newProblem(r, "error")})
}

// refuseFullDisk reports that something could not be changed for want of space.
func (s *Server) refuseFullDisk(w http.ResponseWriter, r *http.Request, err error, code string) {
	s.logFailure(r, err)
	s.refuse(w, r, http.StatusInsufficientStorage, newProblem(r, code))
}

// handler answers a request of a signed-in User.
type handler func(http.ResponseWriter, *http.Request, store.User)

// signedIn lets only signed-in Users through, and scripts with an API Key, unless withoutKey
// is before it.
func (s *Server) signedIn(next handler) http.HandlerFunc {
	return s.withUser(s.fromTheirPage(next))
}

// adminsOnly lets only signed-in Admins through. For other Users, there is nothing there.
func (s *Server) adminsOnly(next handler) http.HandlerFunc {
	next = s.fromTheirPage(next)
	return s.withUser(func(w http.ResponseWriter, r *http.Request, user store.User) {
		if !user.IsAdmin {
			s.noEndpoint(w, r)
			return
		}
		next(w, r, user)
	})
}

func (s *Server) withUser(next handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, err := s.requester(r)
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrDisabled) {
			s.refuseSignedOut(w, r)
			return
		} else if err != nil {
			s.failRequest(w, r, err)
			return
		}
		next(w, r, user)
	}
}

// fromTheirPage refuses requests of pages that were made for somebody else. Every request
// says in "user" for whom its page was made. Another User may have signed in since, in
// another window. They must neither get files that are still waiting on that page, nor
// change something without knowing.
//
// With an API Key, that cannot happen, so a script does not have to say it.
func (s *Server) fromTheirPage(next handler) handler {
	return func(w http.ResponseWriter, r *http.Request, user store.User) {
		query := r.URL.Query()
		if (user.KeyID == 0 || query.Has("user")) && query.Get("user") != strconv.FormatInt(user.ID, 10) {
			s.refuse(w, r, http.StatusPreconditionFailed, newProblem(r, "other-user"))
			return
		}
		s.withoutBody(func(w http.ResponseWriter, r *http.Request) { next(w, r, user) })(w, r)
	}
}

func (s *Server) refuseSignedOut(w http.ResponseWriter, r *http.Request) {
	status, p := s.signedOut(w, r)
	writeAnswer(w, r, status, refusal{p})
}

// bodyProblem says why a request body cannot be used.
type bodyProblem int

const (
	bodyIsGood bodyProblem = iota
	bodyIsUnreadable
	bodyIsTooLarge // so something in it is too long
)

// limitBody limits the size of the body of a request to an endpoint, and the time that it may
// take to arrive. This holds for whoever sends it, whether anything reads it or not: Go
// reads some of what is left over before the next request. Whoever reads the body to its end
// must call endBodyTimeout.
//
// Content of a File is large and may take its time, so its handler replaces the time by a
// longest pause, see steadyBody. But if it is refused before that, it has only the time of the others.
func (s *Server) limitBody(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength == 0 {
		return // and there must be no deadline: Go already waits for the next request
	}
	isContent := r.Method == http.MethodPut &&
		(strings.HasPrefix(r.URL.Path, apiPath+"uploads/") || strings.HasPrefix(r.URL.Path, apiPath+"upload/"))
	if !isContent {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	}
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.cfg.FormTimeout))
}

// readBody reads the body of a request that has no content of a File.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		w.Header().Set("Connection", "close") // the deadline stays for the rest
		return nil, err
	}
	endBodyTimeout(w)
	return raw, nil
}

// endBodyTimeout must be called once the body has arrived. Go would take the end of that time
// for the end of the connection.
func endBodyTimeout(w http.ResponseWriter) {
	http.NewResponseController(w).SetReadDeadline(time.Time{})
}

// withoutBody lets only requests through that have no body, if none belongs to their method.
// Somebody could rely on what is in there, and would not learn that it is ignored.
func (s *Server) withoutBody(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		belongs := r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodPatch
		if !belongs && r.ContentLength != 0 {
			// It can be empty nevertheless, if a proxy does not say so.
			if raw, err := readBody(w, r); err != nil || len(raw) > 0 {
				writeAnswer(w, r, http.StatusBadRequest, refusal{newProblem(r, "bad-request")})
				return
			}
		}
		next(w, r)
	}
}

func isTooLarge(err error) bool {
	var limit *http.MaxBytesError
	return errors.As(err, &limit)
}

// readJSON reads the body of a request into content. What content does not have is refused,
// so that nobody relies on something that is ignored.
func readJSON(w http.ResponseWriter, r *http.Request, content any) bodyProblem {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		w.Header().Set("Connection", "close") // the deadline stays for the body
		return bodyIsUnreadable
	}
	raw, err := readBody(w, r)
	if isTooLarge(err) {
		return bodyIsTooLarge
	} else if err != nil {
		return bodyIsUnreadable
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	// Go would replace what is not UTF-8, also in a password.
	if !utf8.Valid(raw) || decoder.Decode(content) != nil {
		return bodyIsUnreadable
	}
	if _, err := decoder.Token(); err != io.EOF { // there is more
		return bodyIsUnreadable
	}
	return bodyIsGood
}

// entered is a number as somebody has entered it, whether it can be used or not. In JSON,
// it can be a number or a text. It is empty if there is nothing, or null.
type entered string

func (e *entered) UnmarshalJSON(raw []byte) error {
	var written string
	if bytes.Equal(raw, []byte("null")) {
		return nil
	} else if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &written); err != nil {
			return err
		}
	} else {
		var number json.Number
		if err := json.Unmarshal(raw, &number); err != nil {
			return err
		}
		written = number.String()
	}
	*e = entered(strings.TrimSpace(written))
	return nil
}

// optionalEntry is like entered, but also tells whether there was a value at all. An empty one
// and null count as one.
type optionalEntry struct {
	entered
	isGiven bool
}

func (e *optionalEntry) UnmarshalJSON(raw []byte) error {
	e.isGiven = true
	return e.entered.UnmarshalJSON(raw)
}

// enteredSize is a size like entered: a text with a unit, for example 20GB, or a number of
// bytes.
type enteredSize entered

func (e *enteredSize) UnmarshalJSON(raw []byte) error {
	var value entered
	if err := value.UnmarshalJSON(raw); err != nil {
		return err
	}
	if value != "" && raw[0] != '"' {
		value += "B"
	}
	*e = enteredSize(value)
	return nil
}
