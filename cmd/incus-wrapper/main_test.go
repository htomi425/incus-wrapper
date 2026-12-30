package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedUI(t *testing.T) {
	h := handler()
	for _, test := range []struct {
		path     string
		status   int
		contains []string
	}{
		{"/", 200, []string{`href="/assets/app.css"`}},
		{"/assets/app.css", 200, []string{".btn-outline", ".max-w-2xl"}},
		{"/api/v1/healthz", 200, []string{`"version":"dev"`, `"go":`}},
		{"/assets/index.html", 404, nil},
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
