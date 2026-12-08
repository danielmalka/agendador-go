package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

var epoch = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func (a api) observe(kind scheduling.EventKind, id string, res scheduling.Result, err error) {
	a.runs.Observe(context.Background(), scheduling.Event{
		Kind: kind, RunID: id, At: epoch, Job: scheduling.Job{Name: "job-" + id, Env: map[string]string{"K": "hunter2"}},
		Result: res, Err: err,
	})
}

func (a api) get(t *testing.T, path string) answer {
	t.Helper()
	return a.do(t, request(http.MethodGet, path, ""))
}

func TestRunListHasNoOutputAndDetailHas(t *testing.T) {
	a := newAPI(t)
	a.observe(scheduling.EventJobStarted, "ok", scheduling.Result{}, nil)
	a.observe(scheduling.EventJobFinished, "ok", scheduling.Result{Stdout: "<script>OUT", Stderr: "ERR", Duration: time.Second, StderrTruncated: true}, nil)
	a.observe(scheduling.EventJobStarted, "live", scheduling.Result{}, nil)

	list := a.get(t, "/api/v1/runs")
	want := `{"items":[` +
		`{"id":"live","job":"job-live","state":"running","started_at":"2026-12-07T10:00:00Z","ended_at":null,"duration_ms":null,"exit_code":null,"error":null},` +
		`{"id":"ok","job":"job-ok","state":"finished","started_at":"2026-12-07T10:00:00Z","ended_at":"2026-12-07T10:00:00Z","duration_ms":1000,"exit_code":0,"error":null}` +
		`],"next":null}`
	if list.status != 200 || list.raw != want {
		t.Fatalf("list = %d %s", list.status, list.raw)
	}

	done := a.get(t, "/api/v1/runs/ok")
	if done.body["stdout"] != "<script>OUT" || done.body["stderr"] != "ERR" || done.body["stdout_truncated"] != false ||
		done.body["stderr_truncated"] != true || strings.Contains(done.raw, "<script>") || strings.Contains(done.raw, "hunter2") {
		t.Fatalf("detail = %s", done.raw)
	}
	live := a.get(t, "/api/v1/runs/live")
	for _, key := range []string{"ended_at", "duration_ms", "exit_code", "error", "stdout", "stderr", "stdout_truncated", "stderr_truncated"} {
		if v, present := live.body[key]; !present || v != nil {
			t.Errorf("running %s = %v (present %v)", key, v, present)
		}
	}
	expectProblem(t, "unknown", a.get(t, "/api/v1/runs/nope"), 404, "run_not_found")
}

func TestRunErrorsDoNotCarryPaths(t *testing.T) {
	a := newAPI(t)
	for id, c := range map[string]struct {
		kind scheduling.EventKind
		err  string
		want string
	}{
		"exit":     {scheduling.EventJobFailed, "exit status 3", "exit status 3"},
		"signal":   {scheduling.EventJobFailed, "signal: segmentation fault (core dumped)", "signal: segmentation fault (core dumped)"},
		"timeout":  {scheduling.EventJobFailed, "job interrupted: context deadline exceeded", "job interrupted: context deadline exceeded"},
		"canceled": {scheduling.EventJobFailed, "job interrupted: context canceled", "job interrupted: context canceled"},
		"launch":   {scheduling.EventJobFailed, "fork/exec /srv/private/x: permission denied", "the job could not be run; see the service log"},
		"extra":    {scheduling.EventJobFailed, "exit status 3: /srv/private", "the job could not be run; see the service log"},
		"panic":    {scheduling.EventJobPanicked, "job panicked: /srv/private hunter2", "job panicked"},
	} {
		a.observe(scheduling.EventJobStarted, id, scheduling.Result{}, nil)
		a.observe(c.kind, id, scheduling.Result{ExitCode: -1}, errors.New(c.err))
		got := a.get(t, "/api/v1/runs/"+id)
		if got.body["error"] != c.want || strings.Contains(got.raw, "private") {
			t.Errorf("%s: %s", id, got.raw)
		}
		if panicked := c.kind == scheduling.EventJobPanicked; (got.body["exit_code"] == nil) != panicked {
			t.Errorf("%s: exit_code = %v", id, got.body["exit_code"])
		}
	}
}

func TestPaginationOfRunsAndLog(t *testing.T) {
	a := newAPI(t)
	logger := slog.New(a.log.Handler(slog.LevelInfo))
	for i := range 3 {
		a.observe(scheduling.EventJobStarted, fmt.Sprint("x", i), scheduling.Result{}, nil)
		logger.Warn(fmt.Sprint("m", i), "k", i)
	}
	for _, path := range []string{"/api/v1/runs", "/api/v1/logs"} {
		first := a.get(t, path+"?limit=2")
		next, ok := first.body["next"].(string)
		if first.status != 200 || !ok || len(first.body["items"].([]any)) != 2 {
			t.Fatalf("%s: %s", path, first.raw)
		}
		second := a.get(t, path+"?limit=2&before="+next)
		if len(second.body["items"].([]any)) != 1 || second.body["next"] != nil {
			t.Fatalf("%s: %s", path, second.raw)
		}
		for _, limit := range []string{"0", "-1", "x", "", "1.5"} {
			expectProblem(t, path+" limit "+limit, a.get(t, path+"?limit="+limit), 400, "invalid_limit")
		}
		if got := a.get(t, path+"?limit=100000"); got.status != 200 {
			t.Fatalf("%s: %s", path, got.raw)
		}
		expectProblem(t, path+" garbage", a.get(t, path+"?before=nope"), 400, "invalid_cursor")

		restarted := newAPI(t)
		expectProblem(t, path+" old cursor", restarted.get(t, path+"?before="+next), 410, "cursor_expired")
		if got := restarted.get(t, path); !strings.Contains(got.raw, `"items":[]`) || got.body["next"] != nil {
			t.Fatalf("%s empty = %s", path, got.raw)
		}
	}
	log := a.get(t, "/api/v1/logs?limit=1")
	item := log.body["items"].([]any)[0].(map[string]any)
	if item["level"] != "warn" || item["message"] != "m2" || item["attributes"] != "k=2" || item["id"] != "l3" || log.body["dropped"] != false {
		t.Fatalf("log = %s", log.raw)
	}
}
