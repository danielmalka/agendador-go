package server

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
)

const (
	requestIDHeader = "X-Request-Id"
	localHeader     = "X-Local-Request"
	contentPolicy   = "default-src 'self'; object-src 'none'; frame-ancestors 'none'"
)

// guard applies to every request, whatever the path: the response headers, a new request ID and the
// Host check. A name that merely resolves to the loopback (DNS rebinding) is refused. Proxy headers are
// never read.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentPolicy)
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set(requestIDHeader, rand.Text())
		defer s.recoverPanic(w)
		// URL.Host is set by a request line in absolute form, which no direct client needs.
		if r.Host != s.cfg.Host || r.URL.Host != "" {
			writeProblem(w, problemInvalidHost)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) recoverPanic(w http.ResponseWriter) {
	if v := recover(); v != nil {
		s.cfg.Logger.Error("web request panicked", "request_id", w.Header().Get(requestIDHeader), "panic", v)
		writeProblem(w, problemInternal)
	}
}

// changeHandler handles a change whose origin, type and size were already checked.
type changeHandler func(w http.ResponseWriter, r *http.Request, body []byte)

// change wraps every operation that alters something.
func (s *Server) change(next changeHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !onlyValue(r, "Origin", "http://"+s.cfg.Host):
			writeProblem(w, problemInvalidOrigin)
		case !onlyValue(r, localHeader, "1"):
			writeProblem(w, problemMissingLocalHeader)
		case !isJSON(r):
			writeProblem(w, problemJSONRequired)
		case r.ContentLength > maxBodyBytes: // declared too large: do not even wait for it
			writeProblem(w, problemBodyTooLarge)
		case !s.beginChange():
			writeProblem(w, problemStopping)
		default:
			defer s.changes.Done()
			s.readAndChange(w, r, next)
		}
	}
}

func (s *Server) readAndChange(w http.ResponseWriter, r *http.Request, next changeHandler) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
		writeProblem(w, problemBodyTooLarge)
		return
	}
	if err != nil {
		writeProblem(w, problemInvalidJSON)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mutationTimeout)
	defer cancel()
	next(w, r.WithContext(ctx), body)
}

// onlyValue reports that the header was sent exactly once, with want.
func onlyValue(r *http.Request, header, want string) bool {
	return slices.Equal(r.Header.Values(header), []string{want})
}

func isJSON(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == "application/json"
}
