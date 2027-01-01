// Package server is the HTTP interface of the service.
package server

import (
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/davidsarkany/dfs/internal/store"
	"github.com/davidsarkany/dfs/internal/throttle"
	"github.com/davidsarkany/dfs/internal/turns"
)

// maxFormBytes fits the largest request body without content of a File. That starts an Upload, or
// changes a password: a filename of 255 characters and a password of MaxLength, or three
// passwords, take up to 384 × 12 bytes = 4.6 KB, because one character can be written as
// two escapes like \ud83d in JSON. The form of the Download Page is smaller.
const maxFormBytes = 8 << 10

// After this many wrong passwords, an address has to wait for that User or File. They count
// only if they are not further apart than the time to wait.
const (
	maxWrongPasswords = 5
	wrongPasswordWait = 15 * time.Minute
)

// maxPasswordChecks is how many Download Passwords are checked at the same time. Most of
// them wait for memory, see the package password.
const maxPasswordChecks = 50

// Config is what the server needs to run.
type Config struct {
	Store       *store.Store
	BaseURL     *url.URL // scheme and host under which browsers reach the server
	MaxFileSize int64
	ChunkSize   int64         // how much of a file the browser sends at once
	MinFree     int64         // how much of the disk Uploads must leave free
	UploadTTL   time.Duration // an Upload is removed this long after its last chunk
	NewFileID   func() string // proposes an ID for a new File

	ExpiredFileTTL time.Duration // an Expired File is removed this long after it has expired
	DefaultLimits  store.ChosenLimits
	NewUserLimits  store.UserLimits // of every new account

	DownloadPasswordMinLength int // only for new ones

	Log *slog.Logger
	Now func() time.Time

	TrustedProxies []netip.Prefix // whose X-Forwarded-For is believed
	LinkMaxMisses  int            // how many requests for non-existing links make an address wait
	LinkWait       time.Duration  // the period for counting them and for waiting
	MaxSignIns     int            // how many are handled at the same time
	FormTimeout    time.Duration  // how long a request body may take to arrive, if it has no content of a File
	UploadPause    time.Duration  // for how long the content of a File may bring no data while it is sent
	LogRecipientIP bool           // whether the log may have the addresses of Recipients
	LogSignInIP    bool           // whether the log has a line with the address for each sign-in attempt
}

// Server answers all requests.
type Server struct {
	cfg        Config
	handler    http.Handler
	cookieName string
	uploads    *turns.Turns // by User and Upload
	downloads  *transfers   // by the ID of the File

	// The running requests with content that use an API Key, by its ID.
	keyRequests *transfers

	fingerprintKey []byte

	wrongPasswords *throttle.Failures // by address and User
	missingLinks   *throttle.Failures // by address
	signInPlaces   chan struct{}

	// The same for Download Passwords, so that Recipients keep nobody from signing in.
	wrongDownloadPasswords *throttle.Failures // by address and File
	downloadPasswordPlaces chan struct{}

	untrustedProxy untrustedProxy

	snapshotFailedAt time.Time // only for TakeDailySnapshot; zero if the last one has not failed
}

func New(cfg Config) (*Server, error) {
	s := &Server{cfg: cfg, cookieName: "dfs", uploads: turns.New(), downloads: newTransfers(), keyRequests: newTransfers(),
		wrongPasswords: throttle.New(maxWrongPasswords, wrongPasswordWait, cfg.Now),
		missingLinks:   throttle.New(cfg.LinkMaxMisses, cfg.LinkWait, cfg.Now),
		signInPlaces:   make(chan struct{}, cfg.MaxSignIns),

		wrongDownloadPasswords: throttle.New(maxWrongPasswords, wrongPasswordWait, cfg.Now),
		downloadPasswordPlaces: make(chan struct{}, maxPasswordChecks)}
	var err error
	if s.fingerprintKey, err = cfg.Store.FingerprintKey(); err != nil {
		return nil, fmt.Errorf("key for fingerprints: %w", err)
	}
	if s.secure() {
		// Browsers accept this prefix only from HTTPS and from this exact host.
		s.cookieName = "__Host-dfs"
	}

	mux := http.NewServeMux()
	mux.Handle("GET /{$}", http.RedirectHandler("/-/", http.StatusSeeOther))
	for path, page := range pages {
		mux.HandleFunc("GET "+path, s.frame(page))
	}
	mux.HandleFunc("GET /-/health", s.health)
	mux.HandleFunc("GET /-/static/{version}/{name}", s.static)
	mux.HandleFunc("GET /{id}", s.downloadPage)
	mux.HandleFunc("GET /{id}/{name...}", s.downloadPage)
	mux.HandleFunc("POST /{id}", s.pressDownload)
	mux.HandleFunc("POST /{id}/{name...}", s.pressDownload)
	mux.HandleFunc("GET /d/{id}", s.download)
	mux.HandleFunc("GET /d/{id}/{name...}", s.download)
	mux.HandleFunc("/", s.notAvailable)
	endpoints := s.endpoints()

	// Browsers say where a state-changing request comes from. Requests without
	// that information are not from a browser, so nobody's cookie is misused.
	crossSite := http.NewCrossOriginProtection()
	// The proxy may not pass on the original Host header.
	if err := crossSite.AddTrustedOrigin(cfg.BaseURL.String()); err != nil {
		return nil, fmt.Errorf("base URL: %w", err)
	}
	crossSite.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEndpoint(r) {
			writeAnswer(w, r, http.StatusForbidden, refusal{newProblem(r, "cross-site")})
			return
		}
		s.renderMessage(w, r, http.StatusForbidden, "refused", "cross-site-why")
	}))
	// This protects cookies, and with an API Key they do not count. No site can make a browser
	// send a key, so scripts may say about themselves what they like.
	protected := crossSite.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isEndpoint(r) {
			endpoints.ServeHTTP(w, r)
			return
		}
		// Nothing needs such a body. But it must be over before a Download begins, because the
		// time for it would end that too.
		if r.ContentLength != 0 && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if _, err := readBody(w, r); err != nil {
				s.renderMessage(w, r, http.StatusBadRequest, "refused", "bad-request-why")
				return
			}
		}
		mux.ServeHTTP(w, r)
	}))

	s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.checkProxy(r)
		h := w.Header()
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("X-Content-Type-Options", "nosniff")
		// "no-referrer" would make browsers hide the origin of our own forms too.
		h.Set("Referrer-Policy", "same-origin")
		s.limitBody(w, r)
		if isEndpoint(r) {
			if _, hasKey := keyOf(r); hasKey {
				r = r.Clone(r.Context())
				r.Header.Del("Cookie") // so nothing can use or renew a sign-in
				endpoints.ServeHTTP(w, r)
				return
			}
		}
		protected.ServeHTTP(w, r)
	})
	return s, nil
}

// endpoints answers everything below apiPath.
func (s *Server) endpoints() http.Handler {
	mux := http.NewServeMux()
	handle := func(route string, answer http.HandlerFunc) {
		method, path, _ := strings.Cut(route, " ")
		mux.HandleFunc(method+" "+apiPath+path, answer)
	}
	// What a script can do too, with an API Key of the User.
	for route, answer := range map[string]handler{
		"GET allowance": s.getAllowance,

		"PUT upload/{name}": s.uploadSingle,

		"GET uploads":         s.listUploads,
		"POST uploads":        s.startUpload,
		"GET uploads/{id}":    s.getUpload,
		"PUT uploads/{id}":    s.putChunk,
		"DELETE uploads/{id}": s.deleteUpload,

		"GET files":                  s.listOwnFiles,
		"GET files/{id}":             s.getFile,
		"DELETE files/{id}":          s.deleteFile,
		"PUT files/{id}/limits":      s.changeLimits,
		"PUT files/{id}/password":    s.setDownloadPassword,
		"DELETE files/{id}/password": s.removeDownloadPassword,
	} {
		handle(route, s.signedIn(answer))
	}
	for route, answer := range map[string]http.HandlerFunc{
		"GET session":    s.withoutBody(s.withUser(s.getSession)),
		"POST session":   s.signIn,
		"DELETE session": s.signOut,
		"PUT password":   s.signedIn(s.changePassword),

		"GET keys":         s.signedIn(s.listKeys),
		"POST keys":        s.signedIn(s.createKey),
		"DELETE keys/{id}": s.signedIn(s.revokeKey),

		"GET users":               s.adminsOnly(s.listUsers),
		"POST users":              s.adminsOnly(s.createUser),
		"GET users/{id}":          s.adminsOnly(s.getUser),
		"PATCH users/{id}":        s.adminsOnly(s.changeUser),
		"DELETE users/{id}":       s.adminsOnly(s.deleteUser),
		"GET users/{id}/files":    s.adminsOnly(s.listFilesOfUser),
		"PUT users/{id}/password": s.adminsOnly(s.setUserPassword),
		"PUT users/{id}/limits":   s.adminsOnly(s.setUserLimits),
	} {
		handle(route, s.withoutKey(answer))
	}
	mux.HandleFunc("/", s.noEndpoint)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// For a path like this, mux would redirect to a shorter one.
		if path.Clean(r.URL.Path) != r.URL.Path {
			s.noEndpoint(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

func (s *Server) secure() bool {
	return s.cfg.BaseURL.Scheme == "https"
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.cfg.Store.Ping(r.Context()); err != nil {
		s.cfg.Log.Error("health check failed", "error", err)
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	fmt.Fprintln(w, "ok")
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("version") == staticVersion {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else { // a page from before an upgrade gets the files of today
		w.Header().Set("Cache-Control", "no-store")
	}
	http.ServeFileFS(w, r, staticFiles, "static/"+r.PathValue("name"))
}

// isForm reports whether the body of r is what ParseForm reads.
func isForm(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/x-www-form-urlencoded"
}

// readForm answers the request itself if the form cannot be read. If the form is
// too large, so is something in it: it calls tooLarge to say so. See limitBody for the limits.
func (s *Server) readForm(w http.ResponseWriter, r *http.Request, tooLarge func()) bool {
	if r.ContentLength != 0 && !isForm(r) {
		// ParseForm would ignore the body. Go still reads some of it after the answer,
		// so the deadline stays.
		w.Header().Set("Connection", "close")
		s.renderMessage(w, r, http.StatusBadRequest, "refused", "bad-form-why")
		return false
	}
	err := r.ParseForm()
	if err == nil {
		endBodyTimeout(w)
	}
	if isTooLarge(err) {
		tooLarge()
		return false
	} else if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "refused", "bad-form-why")
		return false
	}
	return true
}
