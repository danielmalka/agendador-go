package server

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
)

func (a api) post(t *testing.T, body string) answer {
	t.Helper()
	return a.do(t, request(http.MethodPost, "/api/v1/jobs", body))
}

func (a api) status(t *testing.T) string {
	t.Helper()
	return a.do(t, request(http.MethodGet, "/api/v1/scheduler", "")).raw
}

func TestCreateJob(t *testing.T) {
	a := newAPI(t)
	if got := a.status(t); got != `{"paused":false,"jobs":1,"writable":true}` {
		t.Fatalf("status = %s", got)
	}
	for _, want := range []int{201, 200} {
		got := a.post(t, validJob)
		if got.status != want || got.raw != `{"name":"lembrete","published":true}` {
			t.Fatalf("%d: %d %s", want, got.status, got.raw)
		}
	}
	if got := a.status(t); got != `{"paused":false,"jobs":2,"writable":true}` {
		t.Fatalf("status = %s", got)
	}
	expectProblem(t, "other content", a.post(t, strings.Replace(validJob, "@hourly", "@daily", 1)), 409, "name_conflict")

	ids := map[any]bool{}
	for body, field := range map[string]string{
		`{"name":"n","schedule":"SECRET-INPUT","type":"command","command":"x"}`:                       "schedule",
		`{"name":" SECRET-INPUT","schedule":"@daily","type":"command","command":"x"}`:                 "name",
		`{"name":"n","schedule":"@daily","type":"SECRET-INPUT","command":"x"}`:                        "type",
		`{"name":"n","schedule":"@daily","type":"command","command":"x","env":{"A=SECRET-INPUT":""}}`: "env",
		`{"name":"n","schedule":"@daily","type":"command","command":"x","timeout":"SECRET-INPUT"}`:    "timeout",
		`null`: "name",
	} {
		got := a.post(t, body)
		expectProblem(t, body, got, 422, "invalid_job")
		if got.body["field"] != field || strings.Contains(got.raw, "SECRET-INPUT") {
			t.Errorf("%s: %s", body, got.raw)
		}
		ids[got.body["request_id"]] = true
	}
	if len(ids) != 6 {
		t.Errorf("request IDs repeat: %v", ids)
	}
	for _, body := range []string{``, `{`, `[]`, `{"name":"n","SECRET-INPUT":1}`, `{"name":"n","name":"m"}`, `{"Name":"n"}`, validJob + `{}`} {
		got := a.post(t, body)
		expectProblem(t, body, got, 400, "invalid_json")
		if strings.Contains(got.raw, "SECRET-INPUT") || got.body["field"] != nil {
			t.Errorf("%s: %s", body, got.raw)
		}
	}
	if len(a.publisher.Staged) != 1 {
		t.Fatalf("staged = %v", a.publisher.Staged)
	}
}

func TestJobFileProblemsAreReportedWithoutInternalDetails(t *testing.T) {
	const secret = "/etc/private/jobs.yml line 3: hunter2"
	for code, c := range map[string]struct {
		sentinel error
		status   int
	}{
		"config_changed":      {scheduling.ErrConfigChanged, 409},
		"unsupported_edit":    {scheduling.ErrUnsupportedEdit, 409},
		"config_write_failed": {scheduling.ErrWriteFailed, 503},
		"commit_uncertain":    {scheduling.ErrCommitUncertain, 503},
		"internal":            {errors.New("surprise"), 500},
	} {
		a := newAPI(t)
		failure := fmt.Errorf("%w: %s", c.sentinel, secret)
		if code == "commit_uncertain" {
			a.publisher.CommitErr = failure
		} else {
			a.publisher.StageErr = failure
		}
		got := a.post(t, validJob)
		expectProblem(t, code, got, c.status, code)
		if strings.Contains(got.raw, "private") || strings.Contains(got.raw, "hunter2") {
			t.Errorf("%s leaked: %s", code, got.raw)
		}
		page, err := a.log.Entries(t.Context(), 0, "")
		if err != nil || len(page.Items) == 0 || !strings.Contains(page.Items[0].Attrs, fmt.Sprint(got.body["request_id"])) ||
			!strings.Contains(page.Items[0].Attrs, "hunter2") {
			t.Errorf("%s: the operator needs the detail with the request ID: %+v %v", code, page.Items, err)
		}
		if code != "internal" && !strings.Contains(a.status(t), `"writable":false`) {
			t.Errorf("%s: still writable", code)
		}
		if code == "commit_uncertain" {
			expectProblem(t, "after uncertain", a.post(t, validJob), 503, "stopping")
		}
	}
}

func TestPauseAndResume(t *testing.T) {
	a := newAPI(t)
	pause := func(body string) answer {
		return a.do(t, request(http.MethodPut, "/api/v1/scheduler/pause", body))
	}
	for _, c := range []struct{ body, status string }{
		{`{"paused":true}`, `"paused":true`}, {`{"paused":true}`, `"paused":true`}, {`{"paused":false}`, `"paused":false`},
	} {
		got := pause(c.body)
		if got.status != 200 || got.raw != c.body || !strings.Contains(a.status(t), c.status) {
			t.Fatalf("%s: %d %s then %s", c.body, got.status, got.raw, a.status(t))
		}
	}
	for _, body := range []string{``, `{}`, `{"paused":null}`, `{"paused":"true"}`, `{"paused":1}`, `{"paused":true,"x":1}`, `true`} {
		expectProblem(t, body, pause(body), 400, "invalid_json")
	}
	if err := a.uc.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	expectProblem(t, "stopping", pause(`{"paused":true}`), 503, "stopping")
	expectProblem(t, "publish while stopping", a.post(t, validJob), 503, "stopping")
}

func TestClosedChangesNeverReachTheService(t *testing.T) {
	a := newAPI(t)
	a.closeChanges()
	expectProblem(t, "post", a.post(t, validJob), 503, "stopping")
	expectProblem(t, "pause", a.do(t, request(http.MethodPut, "/api/v1/scheduler/pause", `{"paused":true}`)), 503, "stopping")
	if len(a.publisher.Staged) != 0 {
		t.Fatalf("staged = %v", a.publisher.Staged)
	}
	if got := a.status(t); got != `{"paused":false,"jobs":1,"writable":true}` {
		t.Fatalf("reads must keep working: %s", got)
	}
}

// A service started over a file it cannot replace has no publisher.
func TestCreationTurnedOffIsRefusedWithItsOwnCode(t *testing.T) {
	a := newAPI(t)
	cfg := a.cfg
	cfg.Scheduler = scheduling.NewService(&mock.Loader{}, &mock.Runner{}, &mock.Scheduler{}, nil)
	readOnly := api{Server: New(cfg)}
	expectProblem(t, "create", readOnly.post(t, validJob), 503, "config_not_writable")
	if got := readOnly.status(t); got != `{"paused":false,"jobs":0,"writable":false}` {
		t.Fatalf("status = %s", got)
	}
	if got := readOnly.do(t, request(http.MethodPut, "/api/v1/scheduler/pause", `{"paused":true}`)); got.status != 200 {
		t.Fatalf("pause: %d %s", got.status, got.raw)
	}
}
