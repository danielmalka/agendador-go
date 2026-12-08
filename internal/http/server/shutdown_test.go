package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const shutdownPath = "/api/v1/shutdown"

func asked(s *Server) bool {
	select {
	case <-s.ShutdownRequested():
		return true
	default:
		return false
	}
}

func TestShutdownIsGuardedLikeEveryChange(t *testing.T) {
	a := newAPI(t)
	for name, c := range map[string]struct {
		r      *http.Request
		status int
		code   string
	}{
		"wrong host":        {request(http.MethodPost, shutdownPath, "", func(r *http.Request) { r.Host = "localhost:8899" }), 403, "invalid_host"},
		"no origin":         {request(http.MethodPost, shutdownPath, "", set("Origin")), 403, "invalid_origin"},
		"foreign origin":    {request(http.MethodPost, shutdownPath, "", set("Origin", "http://evil.example")), 403, "invalid_origin"},
		"no local header":   {request(http.MethodPost, shutdownPath, "", set("X-Local-Request")), 403, "missing_local_header"},
		"not JSON":          {request(http.MethodPost, shutdownPath, "", set("Content-Type", "text/plain")), 415, "json_required"},
		"no content type":   {request(http.MethodPost, shutdownPath, "", set("Content-Type")), 415, "json_required"},
		"unknown member":    {request(http.MethodPost, shutdownPath, `{"force":true}`), 400, "invalid_json"},
		"null":              {request(http.MethodPost, shutdownPath, `null`), 400, "invalid_json"},
		"array":             {request(http.MethodPost, shutdownPath, `[]`), 400, "invalid_json"},
		"two objects":       {request(http.MethodPost, shutdownPath, `{}{}`), 400, "invalid_json"},
		"GET does nothing":  {request(http.MethodGet, shutdownPath, ""), 405, "method_not_allowed"},
		"preflight refused": {request(http.MethodOptions, shutdownPath, ""), 405, "method_not_allowed"},
	} {
		expectProblem(t, name, a.do(t, c.r), c.status, c.code)
	}
	if asked(a.Server) {
		t.Fatal("a refused request asked for the shutdown")
	}
	if got := a.do(t, request(http.MethodPut, "/api/v1/scheduler/pause", `{"paused":false}`)); got.status != 200 {
		t.Fatalf("a refused request closed the changes: %d %s", got.status, got.raw)
	}
}

// onFlush runs a check at the moment the answer leaves the server.
type onFlush struct {
	*httptest.ResponseRecorder
	check func()
}

func (w onFlush) Flush() {
	w.check()
	w.ResponseRecorder.Flush()
}

func TestShutdownAnswersBeforeAskingForIt(t *testing.T) {
	for _, body := range []string{"", "{}", " { } "} {
		a := newAPI(t)
		flushed := false
		w := onFlush{ResponseRecorder: httptest.NewRecorder()}
		w.check = func() {
			flushed = true
			if asked(a.Server) || w.Body.String() != `{"stopping":true}` || w.Header().Get("Content-Length") != "17" {
				t.Errorf("at flush: asked=%v body=%q header=%v", asked(a.Server), w.Body, w.Header())
			}
		}
		a.http.Handler.ServeHTTP(w, request(http.MethodPost, shutdownPath, body))
		if w.Code != http.StatusAccepted || !flushed || !asked(a.Server) {
			t.Fatalf("%q: %d flushed=%v asked=%v", body, w.Code, flushed, asked(a.Server))
		}
		expectSecurityHeaders(t, "shutdown", w.Header())

		expectProblem(t, "again", a.do(t, request(http.MethodPost, shutdownPath, body)), 503, "stopping")
		expectProblem(t, "create", a.post(t, validJob), 503, "stopping")
		expectProblem(t, "pause", a.do(t, request(http.MethodPut, "/api/v1/scheduler/pause", `{"paused":true}`)), 503, "stopping")
		if len(a.publisher.Staged) != 0 {
			t.Fatal("a change reached the job file")
		}
	}
}
