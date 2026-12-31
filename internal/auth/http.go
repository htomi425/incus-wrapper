package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"html/template"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/httpapi"
	"golang.org/x/crypto/bcrypt"
)

const (
	sessionCookie = "__Host-incus-session"
	loginCookie   = "__Host-incus-login"
)

type Service struct {
	opts     Options
	users    map[string]account
	dummy    string
	store    sessions
	now      func() time.Time
	mu       sync.Mutex
	attempts map[string]window
	checks   chan struct{}
}

type sessionKey struct{}

func Current(r *http.Request) User { return r.Context().Value(sessionKey{}).(session).User }

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Print("cannot write JSON response")
	}
}
func reject(w http.ResponseWriter, r *http.Request, status int, code string) {
	if rec := audit.From(r); rec != nil {
		rec.Error = code
	}
	httpapi.Reject(w, status, code)
}

func cookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: seconds, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}
func readCookie(r *http.Request, name string) string {
	cookies := r.CookiesNamed(name)
	if len(cookies) != 1 {
		return ""
	}
	return cookies[0].Value
}
func csrf(r *http.Request, want string) bool {
	values := r.Header.Values("X-CSRF-Token")
	return len(values) == 1 && len(want) == 43 && subtle.ConstantTimeCompare([]byte(values[0]), []byte(want)) == 1
}
func (s *Service) OriginOK(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] != "" && origins[0] == s.opts.PublicOrigin
}

// Handler exposes only the login flow, assets and health check publicly.
// With no users file the placeholder home page is available for local builds.
func (s *Service) Handler(next http.Handler, page *template.Template) http.Handler {
	public := http.NewServeMux()
	public.Handle("GET /api/v1/healthz", next)
	public.Handle("GET /assets/", next)
	if len(s.users) == 0 {
		public.Handle("GET /{$}", next)
	}
	public.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) {
		if len(s.users) == 0 {
			reject(w, r, 503, "login_unavailable")
			return
		}
		challenge := readCookie(r, loginCookie)
		if len(challenge) != 43 {
			challenge = token()
		}
		cookie(w, loginCookie, challenge, 600)
		if err := page.Execute(w, challenge); err != nil {
			log.Print("cannot render login page")
		}
	})
	public.HandleFunc("POST /api/v1/auth/login", s.login)
	private := s.routes(next)
	public.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		sess, ok := s.store.lookup(readCookie(r, sessionCookie), s.now())
		if !ok {
			if r.Method == "GET" && r.URL.Path == "/" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			reject(w, r, 401, "unauthenticated")
			return
		}
		identify(r, sess.User)
		if strings.HasPrefix(r.URL.Path, "/ws/") && !s.OriginOK(r) {
			reject(w, r, 403, "origin_denied")
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
			if !csrf(r, sess.CSRF) || (len(r.Header.Values("Origin")) > 0 && !s.OriginOK(r)) {
				reject(w, r, 403, "csrf_denied")
				return
			}
		}
		private.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), sessionKey{}, sess)))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpapi.RequestID(w)
		if rec := audit.From(r); rec != nil {
			if ip, ok := s.ClientIP(r); ok {
				rec.ClientIP = ip.String()
			}
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		public.ServeHTTP(w, r)
	})
}

func (s *Service) login(w http.ResponseWriter, r *http.Request) {
	if len(s.users) == 0 {
		reject(w, r, 503, "login_unavailable")
		return
	}
	if !s.OriginOK(r) || !csrf(r, readCookie(r, loginCookie)) {
		reject(w, r, 403, "csrf_denied")
		return
	}
	ip, ok := s.ClientIP(r)
	if !ok {
		reject(w, r, 403, "invalid_peer")
		return
	}
	media, _, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if parseErr != nil || media != "application/json" {
		reject(w, r, 415, "json_required")
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF || body.Password == "" || len(body.Password) > 72 {
		reject(w, r, 400, "invalid_login")
		return
	}
	if !s.allowAttempt(ip) {
		w.Header().Set("Retry-After", "60")
		reject(w, r, 429, "rate_limited")
		return
	}
	select {
	case s.checks <- struct{}{}:
		defer func() { <-s.checks }()
	default:
		reject(w, r, 429, "rate_limited")
		return
	}
	a, ok := s.users[body.Username]
	hash := s.dummy
	if ok {
		hash = a.Hash
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(body.Password)) != nil || !ok || !a.Enabled {
		reject(w, r, 401, "invalid_credentials")
		return
	}
	now := s.now()
	id := token()
	sess := session{User: a.User, Created: now, Expires: now.Add(s.opts.TTL), CSRF: token()}
	if !s.store.replace(readCookie(r, sessionCookie), id, sess) {
		reject(w, r, 503, "session_limit")
		return
	}
	identify(r, a.User)
	cookie(w, loginCookie, "", -1)
	cookie(w, sessionCookie, id, int(s.opts.TTL/time.Second))
	send(w, 200, map[string]any{"data": sess})
}

func identify(r *http.Request, u User) {
	if rec := audit.From(r); rec != nil {
		rec.Actor = u.ID
		rec.Role = string(u.Role)
	}
}

// Revalidate checks expiry and logout even after HTTP authentication completed.
func (s *Service) Revalidate(r *http.Request) (User, bool) {
	sess, ok := s.store.lookup(readCookie(r, sessionCookie), s.now())
	return sess.User, ok
}
