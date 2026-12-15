package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerTimingMiddleware(t *testing.T) {
	handler := serverTimingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/user" {
			return
		}
		if _, ok := w.(http.Flusher); !ok {
			t.Error("wrapped writer must stay an http.Flusher")
		}
		if _, ok := w.(http.Hijacker); !ok {
			t.Error("wrapped writer must stay an http.Hijacker")
		}
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("ok"))
	}))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/auth/user", nil))
	got := rec.Header().Values("Server-Timing")
	if len(got) != 1 || !strings.HasPrefix(got[0], "app;dur=") {
		t.Fatalf("Server-Timing = %q, want one app;dur= entry", got)
	}
	if rec.Code != http.StatusTeapot {
		t.Fatalf("status = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if v := rec.Header().Get("Server-Timing"); v != "" {
		t.Fatalf("non-API path got Server-Timing %q", v)
	}
}
