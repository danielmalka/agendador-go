package history

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

const (
	// MaxEndedRuns is how many ended runs are kept, the oldest end leaving first. Running ones are all kept.
	MaxEndedRuns = 100
	// MaxStreamBytes caps the text kept for each of stdout and stderr.
	MaxStreamBytes = 64 * 1024
	// maxReasonBytes caps the failure reason, since a panic value can be arbitrarily long.
	maxReasonBytes = 4 * 1024
)

// RunState says how far a run got.
type RunState string

const (
	// RunRunning is a run with no end yet.
	RunRunning RunState = "running"
	// RunFinished is a run that ended with success.
	RunFinished RunState = "finished"
	// RunFailed is a run that ended with an error, including a timeout or a cancellation.
	RunFailed RunState = "failed"
	// RunPanicked is a run that panicked.
	RunPanicked RunState = "panicked"
)

// Run is one admitted trigger. It carries only what is shown: never the job definition or its env.
// While State is RunRunning the fields after StartedAt are zero.
type Run struct {
	ID        string
	Job       string
	State     RunState
	StartedAt time.Time // UTC
	RunEnd
}

// RunEnd is what is known once a run is over.
type RunEnd struct {
	EndedAt  time.Time // UTC
	Duration time.Duration
	// ExitCode is meaningful only when HasExitCode: a panic has none. -1 means the runner does not know it.
	ExitCode        int
	HasExitCode     bool
	Reason          string // why it failed or panicked; empty on success
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

// RunPage is a page of runs, latest start first. Next is empty on the last page.
type RunPage struct {
	Items []Run
	Next  string
}

type storedRun struct {
	seq uint64 // order of start
	Run
}

// Store keeps the runs it observes. It is safe for concurrent use.
type Store struct {
	cursors cursors

	mu    sync.Mutex
	last  uint64
	runs  map[string]*storedRun // by run ID
	ended []string              // IDs of the ended runs, oldest end first
}

var _ scheduling.Observer = (*Store)(nil)

// NewStore builds an empty Store.
func NewStore() *Store {
	return &Store{cursors: newCursors("r"), runs: map[string]*storedRun{}}
}

// Observe records the start and the end of each run. Events without a RunID are not runs: an overlap,
// or the job_panicked that the trigger adapter emits as a last resort.
func (s *Store) Observe(_ context.Context, e scheduling.Event) {
	if e.RunID == "" {
		return
	}
	switch e.Kind {
	case scheduling.EventJobStarted:
		s.start(e.RunID, e.Job.Name, e.At.UTC())
	case scheduling.EventJobFinished:
		s.end(e.RunID, RunFinished, endOf(e))
	case scheduling.EventJobFailed:
		s.end(e.RunID, RunFailed, endOf(e))
	case scheduling.EventJobPanicked:
		s.end(e.RunID, RunPanicked, endOf(e))
	}
}

func (s *Store) start(id, job string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.runs[id]; ok {
		return
	}
	s.last++
	s.runs[id] = &storedRun{seq: s.last, Run: Run{ID: id, Job: job, State: RunRunning, StartedAt: at}}
}

// end closes a running run. Only the first end counts: the service emits job_panicked after a
// job_finished or job_failed if observing that one panicked, and the result must survive.
func (s *Store) end(id string, state RunState, end RunEnd) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	if !ok || r.State != RunRunning {
		return
	}
	if state == RunPanicked {
		end.Duration = end.EndedAt.Sub(r.StartedAt)
	}
	r.State, r.RunEnd = state, end
	s.ended = append(s.ended, id)
	if len(s.ended) > MaxEndedRuns {
		delete(s.runs, s.ended[0])
		s.ended = s.ended[1:]
	}
}

// endOf copies out of a final event what is kept, outside the lock.
func endOf(e scheduling.Event) RunEnd {
	end := RunEnd{EndedAt: e.At.UTC()}
	if e.Err != nil {
		end.Reason, _ = clip(e.Err.Error(), maxReasonBytes)
	}
	if e.Kind == scheduling.EventJobPanicked {
		return end // no result
	}
	res := e.Result
	end.Duration, end.ExitCode, end.HasExitCode = res.Duration, res.ExitCode, true
	var cutOut, cutErr bool
	end.Stdout, cutOut = clip(res.Stdout, MaxStreamBytes)
	end.Stderr, cutErr = clip(res.Stderr, MaxStreamBytes)
	end.StdoutTruncated, end.StderrTruncated = res.StdoutTruncated || cutOut, res.StderrTruncated || cutErr
	return end
}

// Run returns one run by its ID.
func (s *Store) Run(_ context.Context, id string) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.runs[id]
	if !ok {
		return Run{}, ErrRunNotFound
	}
	return r.Run, nil
}

// Runs lists runs by start, latest first. limit zero means DefaultPageSize; before is a RunPage.Next.
func (s *Store) Runs(_ context.Context, limit int, before string) (RunPage, error) {
	all, last := s.snapshot()
	items, next, err := page(s.cursors, all, func(r storedRun) uint64 { return r.seq }, last, limit, before)
	if err != nil {
		return RunPage{}, err
	}
	out := RunPage{Items: make([]Run, len(items)), Next: next}
	for i, r := range items {
		out.Items[i] = r.Run
	}
	return out, nil
}

// snapshot copies every run, latest start first.
func (s *Store) snapshot() ([]storedRun, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	all := make([]storedRun, 0, len(s.runs))
	for _, r := range s.runs {
		all = append(all, *r)
	}
	slices.SortFunc(all, func(a, b storedRun) int { return cmp.Compare(b.seq, a.seq) })
	return all, s.last
}
