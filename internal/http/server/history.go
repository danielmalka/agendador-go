package server

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling/history"
)

type pageBody[T any] struct {
	Items []T     `json:"items"`
	Next  *string `json:"next"` // null on the last page
}

type logBody struct {
	pageBody[logEntryBody]
	Dropped bool `json:"dropped"` // older records already left the history
}

type logEntryBody struct {
	ID         string    `json:"id"`
	Time       time.Time `json:"time"`
	Level      string    `json:"level"`
	Message    string    `json:"message"`
	Attributes string    `json:"attributes"`
	Truncated  bool      `json:"truncated"`
}

// runBody is a run without its output. The fields after StartedAt are null while it runs.
type runBody struct {
	ID         string           `json:"id"`
	Job        string           `json:"job"`
	State      history.RunState `json:"state"`
	StartedAt  time.Time        `json:"started_at"`
	EndedAt    *time.Time       `json:"ended_at"`
	DurationMS *int64           `json:"duration_ms"`
	ExitCode   *int             `json:"exit_code"` // also null for a panic
	Error      *string          `json:"error"`     // also null on success
}

type runDetailBody struct {
	runBody
	Stdout          *string `json:"stdout"`
	Stderr          *string `json:"stderr"`
	StdoutTruncated *bool   `json:"stdout_truncated"`
	StderrTruncated *bool   `json:"stderr_truncated"`
}

// pageQuery reads limit and before. A limit above the maximum is capped by the history.
func pageQuery(w http.ResponseWriter, r *http.Request) (limit int, before string, ok bool) {
	query := r.URL.Query()
	if query.Has("limit") {
		n, err := strconv.Atoi(query.Get("limit"))
		if err != nil || n < 1 {
			writeProblem(w, problemInvalidLimit)
			return 0, "", false
		}
		limit = n
	}
	return limit, query.Get("before"), true
}

func nextCursor(next string) *string {
	if next == "" {
		return nil
	}
	return &next
}

func (s *Server) listLog(w http.ResponseWriter, r *http.Request) {
	limit, before, ok := pageQuery(w, r)
	if !ok {
		return
	}
	page, err := s.cfg.Log.Entries(r.Context(), limit, before)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := logBody{Dropped: page.Dropped}
	out.Next = nextCursor(page.Next)
	for _, e := range page.Items {
		out.Items = append(out.Items, logEntryBody{
			ID: e.ID, Time: e.Time, Level: strings.ToLower(e.Level.String()),
			Message: e.Message, Attributes: e.Attrs, Truncated: e.Truncated,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listRuns(w http.ResponseWriter, r *http.Request) {
	limit, before, ok := pageQuery(w, r)
	if !ok {
		return
	}
	page, err := s.cfg.Runs.Runs(r.Context(), limit, before)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := pageBody[runBody]{Next: nextCursor(page.Next)}
	for _, run := range page.Items {
		out.Items = append(out.Items, summarize(run))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) showRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Runs.Run(r.Context(), r.PathValue("id"))
	if err != nil {
		s.fail(w, err)
		return
	}
	out := runDetailBody{runBody: summarize(run)}
	if run.State != history.RunRunning {
		out.Stdout, out.Stderr = &run.Stdout, &run.Stderr
		out.StdoutTruncated, out.StderrTruncated = &run.StdoutTruncated, &run.StderrTruncated
	}
	writeJSON(w, http.StatusOK, out)
}

func summarize(run history.Run) runBody {
	out := runBody{ID: run.ID, Job: run.Job, State: run.State, StartedAt: run.StartedAt}
	if run.State == history.RunRunning {
		return out
	}
	ms := run.Duration.Milliseconds()
	out.EndedAt, out.DurationMS = &run.EndedAt, &ms
	if run.HasExitCode {
		out.ExitCode = &run.ExitCode
	}
	if run.State != history.RunFinished {
		reason := publicReason(run)
		out.Error = &reason
	}
	return out
}

// harmlessReason matches the failure reasons made only of fixed words and numbers.
var harmlessReason = regexp.MustCompile(`^(exit status \d+|signal: [a-z ]+( \(core dumped\))?|job interrupted: context (deadline exceeded|canceled))$`)

// publicReason keeps any other reason, which can carry paths or a panic value, in the service log only.
func publicReason(run history.Run) string {
	switch {
	case run.State == history.RunPanicked:
		return "job panicked"
	case harmlessReason.MatchString(run.Reason):
		return run.Reason
	}
	return "the job could not be run; see the service log"
}
