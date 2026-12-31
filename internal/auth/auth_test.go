package auth

import (
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const origin = "https://ui.example.org"
const loginPath = "/api/v1/auth/login"
const mePath = "/api/v1/auth/me"
const logoutPath = "/api/v1/auth/logout"
const instances = "/api/v1/hosts/alpha/instances"

const userYAML = "users:\n  - id: 1\n    username: sample\n    role: operator\n    enabled: true\n    allowed_hosts: [alpha]\n    password_hash: %s\n"

func setup(t *testing.T) (*Service, http.Handler, string) {
	t.Helper()
	pass := token()
	hash, err := bcrypt.GenerateFromPassword([]byte(pass), 10)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "users.yaml")
	users := fmt.Sprintf(userYAML, hash)
	if err := os.WriteFile(file, []byte(users), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{UsersFile: file, PublicOrigin: origin, TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	return s, testHandler(s), pass
}

func testHandler(s *Service) http.Handler {
	return s.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if Current(r).ID == "" {
			panic("missing identity")
		}
		w.WriteHeader(204)
	}), template.Must(template.New("login").Parse("{{.}}")))
}

func request(h http.Handler, method, path, body, csrf, from string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if csrf != "" {
		r.Header.Set("X-CSRF-Token", csrf)
	}
	if from != "" {
		r.Header.Set("Origin", from)
	}
	for _, c := range cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func status(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("HTTP %d, want %d", w.Code, want)
	}
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("missing security headers")
	}
}
func getCookie(t *testing.T, w *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			if !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Domain != "" || c.Path != "/" {
				t.Fatal("unsafe cookie")
			}
			return c
		}
	}
	t.Fatal("missing cookie")
	return nil
}

func TestLoginSession(t *testing.T) {
	s, h, pass := setup(t)
	now := time.Now()
	s.now = func() time.Time { return now }
	status(t, request(h, "GET", "/", "", "", ""), 303)
	for _, path := range []string{mePath, "/ws/events", "/api/unknown", "/ws/sessions/x"} {
		status(t, request(h, "GET", path, "", "", ""), 401)
	}
	page := request(h, "GET", "/login", "", "", "")
	status(t, page, 200)
	pre := getCookie(t, page, loginCookie)
	challenge := page.Body.String()
	body := fmt.Sprintf(`{"username":"sample","password":%q}`, pass)
	status(t, request(h, "POST", loginPath, body, "", origin, pre), 403)
	status(t, request(h, "POST", loginPath, body, challenge, "https://other.example.org", pre), 403)
	status(t, request(h, "POST", loginPath, strings.Replace(body, pass, "wrong", 1), challenge, origin, pre), 401)
	w := request(h, "POST", loginPath, body, challenge, origin, pre)
	status(t, w, 200)
	c := getCookie(t, w, sessionCookie)
	if c.MaxAge != 3600 || c.Value == challenge || strings.Contains(w.Body.String(), c.Value) || strings.Contains(w.Body.String(), pass) || strings.Contains(w.Body.String(), "password_hash") {
		t.Fatal("unsafe session response")
	}
	me := request(h, "GET", mePath, "", "", "", c)
	status(t, me, 200)
	var result struct {
		Data session `json:"data"`
	}
	if err := json.Unmarshal(me.Body.Bytes(), &result); err != nil || result.Data.User.Role != Operator || result.Data.CSRF == "" {
		t.Fatal("invalid me response")
	}
	status(t, request(h, "POST", logoutPath, "", challenge, origin, c), 403)
	w = request(h, "POST", loginPath, body, challenge, origin, pre, c)
	status(t, w, 200)
	status(t, request(h, "GET", mePath, "", "", "", c), 401)
	c = getCookie(t, w, sessionCookie)
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	w = request(h, "POST", logoutPath, "", result.Data.CSRF, origin, c)
	status(t, w, 204)
	if getCookie(t, w, sessionCookie).MaxAge >= 0 {
		t.Fatal("cookie not cleared")
	}
	status(t, request(h, "GET", mePath, "", "", "", c), 401)
	c = getCookie(t, request(h, "POST", loginPath, body, challenge, origin, pre), sessionCookie)
	now = now.Add(time.Hour)
	status(t, request(h, "GET", mePath, "", "", "", c), 401)
}

func TestAccess(t *testing.T) {
	s, h, _ := setup(t)
	for _, tc := range []struct {
		role         Role
		method, path string
		want         int
	}{
		{Viewer, "GET", instances, 204}, {Viewer, "POST", instances, 403}, {Operator, "POST", instances, 204},
		{Viewer, "GET", "/ws/sessions/x", 403}, {Operator, "GET", "/ws/sessions/x", 204},
		{Viewer, "GET", "/ws/events?host_id=alpha", 204}, {Admin, "GET", "/ws/events?host_id=beta", 403},
		{Operator, "GET", "/api/v1/audit", 403}, {Admin, "GET", "/api/v1/audit", 204},
		{Operator, "DELETE", instances + "/a", 403}, {Admin, "DELETE", instances + "/a", 204},
		{Admin, "GET", "/api/v1/hosts/beta/instances", 403}, {Operator, "PATCH", instances + "/a", 204},
		{Viewer, "PUT", instances + "/a", 403}, {Operator, "DELETE", instances + "/a/snapshots/b", 204},
	} {
		t.Run(string(tc.role)+tc.method+tc.path, func(t *testing.T) {
			c := &http.Cookie{Name: sessionCookie, Value: token(), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
			csrf := token()
			s.store.replace("", c.Value, session{User: User{ID: "u", Role: tc.role, AllowedHosts: []string{"alpha"}}, CSRF: csrf, Expires: time.Now().Add(time.Hour)})
			status(t, request(h, tc.method, tc.path, "", csrf, origin, c), tc.want)
			if tc.method != "GET" {
				status(t, request(h, tc.method, tc.path, "", "", origin, c), 403)
				status(t, request(h, tc.method, tc.path, "", csrf, "https://other.example.org", c), 403)
			}
			if strings.HasPrefix(tc.path, "/ws/") {
				status(t, request(h, "GET", tc.path, "", "", "", c), 403)
			}
		})
	}
	s.opts.OperatorCanDelete = true
	c := &http.Cookie{Name: sessionCookie, Value: token(), Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	csrf := token()
	s.store.replace("", c.Value, session{User: User{ID: "u", Role: Operator}, CSRF: csrf, Expires: time.Now().Add(time.Hour)})
	status(t, request(testHandler(s), "DELETE", instances+"/a", "", csrf, origin, c), 204)
}

func TestRateAndDisabled(t *testing.T) {
	s, h, pass := setup(t)
	a := s.users["sample"]
	a.Enabled = false
	s.users["sample"] = a
	pre := getCookie(t, request(h, "GET", "/login", "", "", ""), loginCookie)
	body := fmt.Sprintf(`{"username":"sample","password":%q}`, pass)
	status(t, request(h, "POST", loginPath, body, pre.Value, origin, pre), 401)
	for range 12 {
		status(t, request(h, "POST", loginPath, "{}", pre.Value, origin, pre), 400)
	}
	for range 9 {
		if !s.allowAttempt(netip.MustParseAddr("192.0.2.1")) {
			t.Fatal("quota exhausted too early")
		}
	}
	status(t, request(h, "POST", loginPath, body, pre.Value, origin, pre), 429)
	s.now = func() time.Time { return time.Now().Add(time.Minute) }
	status(t, request(h, "POST", loginPath, body, pre.Value, origin, pre), 401)
}

func TestUsersFile(t *testing.T) {
	s, _, _ := setup(t)
	data := fmt.Sprintf(userYAML, s.users["sample"].Hash)
	for _, replacement := range []string{"null", "[null]", "[1]", "alpha"} {
		if err := os.WriteFile(s.opts.UsersFile, []byte(strings.Replace(data, "[alpha]", replacement, 1)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(s.opts); err == nil {
			t.Fatal("invalid allowed_hosts accepted")
		}
	}
	for _, change := range [][2]string{{"operator", "root"}, {"password_hash", "password"}, {"enabled", "enable"}, {"allowed_hosts: [alpha]", "allowed_hosts: []"}} {
		if err := os.WriteFile(s.opts.UsersFile, []byte(strings.Replace(data, change[0], change[1], 1)), 0600); err != nil {
			t.Fatal(err)
		}
		service, err := New(s.opts)
		if change[0] == "allowed_hosts: [alpha]" {
			if err != nil || service.users["sample"].AllowsHost("alpha") {
				t.Fatal("empty allowlist should deny all hosts")
			}
		} else if !errors.Is(err, errInvalidUsers) {
			t.Fatal("invalid users file accepted")
		}
	}
}

func TestTrustedProxy(t *testing.T) {
	s, _, _ := setup(t)
	r := httptest.NewRequest("POST", loginPath, nil)
	r.RemoteAddr = "192.0.2.2:1234"
	r.Header.Set("X-Real-IP", "192.0.2.3")
	if ip, ok := s.ClientIP(r); !ok || ip.String() != "192.0.2.2" {
		t.Fatal("trusted unsolicited header")
	}
	s.opts.TrustedProxy = netip.MustParseAddr("192.0.2.2")
	for _, client := range []string{"192.0.2.3", "192.0.2.4"} {
		r.Header.Set("X-Real-IP", client)
		ip, ok := s.ClientIP(r)
		if !ok || ip.String() != client {
			t.Fatal("client address lost")
		}
		for range 10 {
			if !s.allowAttempt(ip) {
				t.Fatal("shared quota")
			}
		}
		if s.allowAttempt(ip) {
			t.Fatal("quota not enforced")
		}
	}
	r.Header.Add("X-Real-IP", "192.0.2.5")
	if _, ok := s.ClientIP(r); ok {
		t.Fatal("duplicate accepted")
	}
	r.Header.Del("X-Real-IP")
	if _, ok := s.ClientIP(r); ok {
		t.Fatal("missing address accepted")
	}
	r.RemoteAddr = "192.0.2.6:1234"
	r.Header.Set("X-Real-IP", "192.0.2.3")
	if _, ok := s.ClientIP(r); ok {
		t.Fatal("wrong peer accepted")
	}
}

func TestCanonicalOrigin(t *testing.T) {
	for input, want := range map[string]string{
		"https://192.0.2.1.:443":      "https://192.0.2.1",
		"https://192.0.2.1.:8443":     "https://192.0.2.1:8443",
		"https://127.1":               "",
		"https://192.0.2.1..":         "",
		"https://UI.example.org.:443": origin + ".",
		"https://ui.example.org..":    "",
		"https://UI.example.org:443":  origin,
		"https://UI.example.org:8443": origin + ":8443",
		"https://[::1]:443":           "https://[::1]",
		"https://example.org:65536":   "", "http://example.org": "", "https://example.org/path": "", "https://user@example.org": "",
	} {
		got, err := canonicalOrigin(input)
		if got != want || (err != nil) != (want == "") {
			t.Errorf("unexpected origin for %q", input)
		}
	}
}

func TestIPv6Quota(t *testing.T) {
	s, err := New(Options{TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr("2001:db8::1")
	for i := range 100 {
		if s.allowAttempt(ip) != (i < 10) {
			t.Fatalf("unexpected quota at attempt %d", i)
		}
		ip = ip.Next()
	}
	if len(s.attempts) != 1 || !s.allowAttempt(netip.MustParseAddr("2001:db8:0:1::1")) {
		t.Fatal("IPv6 quota should apply per /64")
	}
	if !s.allowAttempt(netip.MustParseAddr("::ffff:192.0.2.1")) || !s.allowAttempt(netip.MustParseAddr("192.0.2.1")) || len(s.attempts) != 3 {
		t.Fatal("mapped IPv4 addresses should share a quota")
	}
}
