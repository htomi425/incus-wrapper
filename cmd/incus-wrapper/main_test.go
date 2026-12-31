package main

import (
	"github.com/htomi425/incus-wrapper/internal/audit"
	"github.com/htomi425/incus-wrapper/internal/terminal"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/htomi425/incus-wrapper/internal/auth"
)

func TestEmbeddedUI(t *testing.T) {
	a, err := auth.New(auth.Options{TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	logger := audit.New(io.Discard)
	h := handler(a, nil, logger, time.Minute, terminal.New(nil, a, logger, terminal.Limits{Idle: time.Minute, PerUser: 1}))
	for _, test := range []struct {
		path     string
		status   int
		contains []string
	}{
		{"/", 200, []string{`href="/assets/app.css"`}},
		{"/assets/app.css", 200, []string{".btn-outline", ".max-w-2xl"}},
		{"/api/v1/healthz", 200, []string{`"version":"dev"`, `"go":`}},
		{"/assets/index.html", 404, nil},
		{"/api/v1/hosts", 401, nil},
		{"/ws/events", 401, nil},
		{"/assets/auth.js", 200, []string{"X-CSRF-Token"}},
	} {
		t.Run(test.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", test.path, nil))
			if w.Code != test.status {
				t.Fatalf("status %d, want %d", w.Code, test.status)
			}
			for _, s := range test.contains {
				if !strings.Contains(w.Body.String(), s) {
					t.Errorf("missing %q", s)
				}
			}
		})
	}
}
