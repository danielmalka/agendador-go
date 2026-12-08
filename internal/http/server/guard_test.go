package server

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
)

func TestHostMustBeExactlyTheListeningAddress(t *testing.T) {
	a := newAPI(t)
	hosts := []string{
		"localhost:8899", "127.0.0.1", "127.0.0.1:80", "[::1]:8899", "127.0.0.2:8899", "0.0.0.0:8899",
		"evil.example:8899", "127.0.0.1.nip.io:8899", "127.0.0.1:8899.evil.example", "",
	}
	for _, path := range []string{"/", "/index.html", "/api/v1/scheduler", "/api/v1/runs", "/api/v1/jobs"} {
		for _, host := range hosts {
			r := request(http.MethodGet, path, "", set("X-Forwarded-Host", testHost), set("Forwarded", "host="+testHost))
			r.Host = host
			got := a.do(t, r)
			expectProblem(t, host+" "+path, got, 403, "invalid_host")
			expectSecurityHeaders(t, host+" "+path, got.header)
		}
	}
	absolute := request(http.MethodGet, "/api/v1/scheduler", "")
	absolute.URL.Host = "evil.example"
	expectProblem(t, "absolute form", a.do(t, absolute), 403, "invalid_host")

	post := request(http.MethodPost, "/api/v1/jobs", validJob)
	post.Host = "localhost:8899"
	expectProblem(t, "post", a.do(t, post), 403, "invalid_host")
	if len(a.publisher.Staged) != 0 {
		t.Fatal("a foreign Host reached the job file")
	}
}

func TestChangesNeedTheOriginTheLocalHeaderAndJSON(t *testing.T) {
	a := newAPI(t)
	cases := map[string]struct {
		edit   func(*http.Request)
		status int
		code   string
	}{
		"no origin":      {set("Origin"), 403, "invalid_origin"},
		"null origin":    {set("Origin", "null"), 403, "invalid_origin"},
		"other origin":   {set("Origin", "http://evil.example"), 403, "invalid_origin"},
		"localhost":      {set("Origin", "http://localhost:8899"), 403, "invalid_origin"},
		"https":          {set("Origin", "https://127.0.0.1:8899"), 403, "invalid_origin"},
		"trailing slash": {set("Origin", testOrigin+"/"), 403, "invalid_origin"},
		"two origins":    {set("Origin", testOrigin, "http://evil.example"), 403, "invalid_origin"},
		"no header":      {set("X-Local-Request"), 403, "missing_local_header"},
		"header 0":       {set("X-Local-Request", "0"), 403, "missing_local_header"},
		"header twice":   {set("X-Local-Request", "1", "1"), 403, "missing_local_header"},
		"no type":        {set("Content-Type"), 415, "json_required"},
		"plain text":     {set("Content-Type", "text/plain"), 415, "json_required"},
		"form":           {set("Content-Type", "application/x-www-form-urlencoded"), 415, "json_required"},
		"json suffix":    {set("Content-Type", "application/jsonp"), 415, "json_required"},
	}
	for name, c := range cases {
		for _, op := range []struct{ method, path, body string }{
			{http.MethodPost, "/api/v1/jobs", validJob},
			{http.MethodPut, "/api/v1/scheduler/pause", `{"paused":true}`},
		} {
			expectProblem(t, name+" "+op.path, a.do(t, request(op.method, op.path, op.body, c.edit)), c.status, c.code)
		}
	}
	if len(a.publisher.Staged) != 0 || a.uc.Status(t.Context()).State != "active" {
		t.Fatalf("a refused request changed something: %v, %+v", a.publisher.Staged, a.uc.Status(t.Context()))
	}
	ok := a.do(t, request(http.MethodPost, "/api/v1/jobs", validJob, set("Content-Type", "application/json; charset=utf-8")))
	if ok.status != 201 {
		t.Fatalf("charset parameter: %d %s", ok.status, ok.raw)
	}
	expectSecurityHeaders(t, "created", ok.header)
}

func TestOtherMethodsAndPreflightsDoNothing(t *testing.T) {
	a := newAPI(t)
	for path, allowed := range map[string]string{
		"/api/v1/jobs": "POST", "/api/v1/scheduler/pause": "PUT", "/api/v1/scheduler": "GET",
		"/api/v1/runs": "GET", "/api/v1/runs/x": "GET", "/api/v1/logs": "GET",
	} {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
			if method == allowed {
				continue
			}
			got := a.do(t, request(method, path, `{"paused":true}`,
				set("Origin", "http://evil.example"), set("Access-Control-Request-Method", allowed)))
			expectProblem(t, method+" "+path, got, 405, "method_not_allowed")
			expectSecurityHeaders(t, method+" "+path, got.header)
			if got.header.Get("Allow") != allowed {
				t.Errorf("%s %s: Allow = %q", method, path, got.header.Get("Allow"))
			}
		}
	}
	if len(a.publisher.Staged) != 0 || a.uc.Status(t.Context()).State != "active" {
		t.Fatal("something changed")
	}
	expectProblem(t, "unknown path", a.do(t, request(http.MethodGet, "/api/v2/jobs", "")), 404, "not_found")
}

func TestBodyIsLimited(t *testing.T) {
	a := newAPI(t)
	padded := func(size int) string { return validJob + strings.Repeat(" ", size-len(validJob)) }
	if got := a.do(t, request(http.MethodPost, "/api/v1/jobs", padded(maxBodyBytes))); got.status != 201 {
		t.Fatalf("exactly the limit: %d %s", got.status, got.raw)
	}
	for _, path := range []string{"/api/v1/jobs", "/api/v1/scheduler/pause"} {
		method := http.MethodPost
		if strings.HasSuffix(path, "pause") {
			method = http.MethodPut
		}
		over := request(method, path, padded(maxBodyBytes+1), func(r *http.Request) { r.ContentLength = -1 })
		expectProblem(t, path, a.do(t, over), 413, "body_too_large")

		declared := request(method, path, "", func(r *http.Request) {
			r.ContentLength = maxBodyBytes + 1
			r.Body = io.NopCloser(iotest.ErrReader(errors.New("a body declared too large must not be read")))
		})
		expectProblem(t, path+" declared", a.do(t, declared), 413, "body_too_large")
	}
}
