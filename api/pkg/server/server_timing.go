package server

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

// serverTimingMiddleware adds `Server-Timing: app;dur=<ms>` to API responses
// so browser waterfalls can tell server processing apart from queueing and
// transfer. The duration covers the handler up to its first header/body
// write. It carries no identity or request data, only a duration.
func serverTimingMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(&serverTimingWriter{ResponseWriter: w, started: time.Now()}, r)
	})
}

type serverTimingWriter struct {
	http.ResponseWriter
	started     time.Time
	wroteHeader bool
}

func (w *serverTimingWriter) setHeader() {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	ms := float64(time.Since(w.started).Microseconds()) / 1000
	w.Header().Add("Server-Timing", fmt.Sprintf("app;dur=%.1f", ms))
}

func (w *serverTimingWriter) WriteHeader(code int) {
	w.setHeader()
	w.ResponseWriter.WriteHeader(code)
}

func (w *serverTimingWriter) Write(b []byte) (int, error) {
	w.setHeader()
	return w.ResponseWriter.Write(b)
}

// Flush lets streaming handlers (SSE) keep flushing through the wrapper.
func (w *serverTimingWriter) Flush() {
	w.setHeader()
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap exposes the underlying writer to http.ResponseController.
func (w *serverTimingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Hijack supports websocket upgrades through the wrapper.
func (w *serverTimingWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("the ResponseWriter does not support Hijack")
	}
	w.wroteHeader = true
	return hijacker.Hijack()
}
