package server

import (
	"context"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/history"
	"github.com/danielmalka/agendador-go/internal/scheduling/jobfile"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

const (
	testHost   = "127.0.0.1:8899"
	testOrigin = "http://127.0.0.1:8899"
	validJob   = `{"name":"lembrete","schedule":"@hourly","type":"command","command":"echo","args":["ok"]}`
)

// api is a server over the real service and history, with the job file and the cron replaced.
type api struct {
	*Server
	publisher *mock.Publisher
	uc        scheduling.UseCase
	runs      *history.Store
	log       *history.Log
}

func newAPI(t *testing.T) api {
	t.Helper()
	a := api{publisher: &mock.Publisher{}, runs: history.NewStore(), log: history.NewLog()}
	seed := scheduling.Job{Name: "seed", Schedule: "@daily", Type: scheduling.TypeCommand, Command: "echo"}
	a.uc = scheduling.NewService(&mock.Loader{Jobs: []scheduling.Job{seed}}, &mock.Runner{}, &mock.Scheduler{}, a.runs,
		scheduling.WithPublisher(a.publisher))
	if err := a.uc.Start(context.Background(), "jobs.yml"); err != nil {
		t.Fatal(err)
	}
	a.Server = New(Config{
		Host: testHost, Scheduler: a.uc, Jobs: jobfile.NewLoader(trigger.NewValidator()),
		Runs: a.runs, Log: a.log, Logger: slog.New(a.log.Handler(slog.LevelInfo)),
	})
	return a
}

// request builds a request as a well-behaved local client sends it; edits break it.
func request(method, path, body string, edits ...func(*http.Request)) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = testHost
	if method == http.MethodPost || method == http.MethodPut {
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("X-Local-Request", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	for _, edit := range edits {
		edit(r)
	}
	return r
}

func set(header string, values ...string) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Del(header)
		for _, v := range values {
			r.Header.Add(header, v)
		}
	}
}

type answer struct {
	status int
	header http.Header
	raw    string
	body   map[string]any
}

func (a api) do(t *testing.T, r *http.Request) answer {
	t.Helper()
	w := httptest.NewRecorder()
	a.http.Handler.ServeHTTP(w, r)
	return readAnswer(t, w.Result())
}

func readAnswer(t *testing.T, res *http.Response) answer {
	t.Helper()
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := answer{status: res.StatusCode, header: res.Header, raw: string(raw)}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &out.body); err != nil {
			t.Fatalf("body %q: %v", raw, err)
		}
	}
	return out
}

// expectProblem checks the status, the code and that the error carries a message and a request ID.
func expectProblem(t *testing.T, name string, got answer, status int, code string) {
	t.Helper()
	id := got.header.Get("X-Request-Id")
	if got.status != status || got.body["code"] != code || got.body["message"] == "" || id == "" || got.body["request_id"] != id {
		t.Errorf("%s: %d %s, want %d %s", name, got.status, got.raw, status, code)
	}
}

func expectSecurityHeaders(t *testing.T, name string, h http.Header) {
	t.Helper()
	for header, want := range map[string]string{
		"Content-Security-Policy": "default-src 'self'; object-src 'none'; frame-ancestors 'none'",
		"Cache-Control":           "private, no-store",
		"X-Content-Type-Options":  "nosniff",
	} {
		if got := h.Get(header); got != want {
			t.Errorf("%s: %s = %q", name, header, got)
		}
	}
	for header := range h {
		if strings.HasPrefix(header, "Access-Control-") {
			t.Errorf("%s: CORS header %s", name, header)
		}
	}
}
