// Package mock provides reusable test doubles for scheduling domain ports.
package mock

import (
	"context"
	"sync"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

var (
	_ scheduling.JobLoader         = (*Loader)(nil)
	_ scheduling.ScheduleValidator = (*ScheduleValidator)(nil)
	_ scheduling.Runner            = (*Runner)(nil)
	_ scheduling.Scheduler         = (*Scheduler)(nil)
	_ scheduling.Observer          = (*Observer)(nil)
	_ scheduling.JobPublisher      = (*Publisher)(nil)
)

// Loader is a test double for scheduling.JobLoader.
type Loader struct {
	Jobs []scheduling.Job
	Err  error
}

// Load returns the configured Jobs and Err.
func (l *Loader) Load(context.Context, string) ([]scheduling.Job, error) {
	return l.Jobs, l.Err
}

// ScheduleValidator is a test double for scheduling.ScheduleValidator.
type ScheduleValidator struct {
	Fn  func(ctx context.Context, s scheduling.Schedule) error
	Err error
}

// Validate delegates to Fn when set, otherwise returns Err.
func (v *ScheduleValidator) Validate(ctx context.Context, s scheduling.Schedule) error {
	if v.Fn != nil {
		return v.Fn(ctx, s)
	}
	return v.Err
}

// Runner is a test double for scheduling.Runner. It is safe for concurrent runs.
type Runner struct {
	Res scheduling.Result
	Err error
	// Fn, when set, produces the outcome instead of Res and Err; a test blocks in it to hold a run open.
	Fn func(ctx context.Context, j scheduling.Job) (scheduling.Result, error)

	mu  sync.Mutex
	ran []string
}

// Run records the job name and returns what Fn, or Res and Err, say.
func (r *Runner) Run(ctx context.Context, j scheduling.Job) (scheduling.Result, error) {
	r.mu.Lock()
	r.ran = append(r.ran, j.Name)
	r.mu.Unlock()
	if r.Fn != nil {
		return r.Fn(ctx, j)
	}
	return r.Res, r.Err
}

// Ran returns the names of the jobs run so far, in order.
func (r *Runner) Ran() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ran...)
}

// Scheduler is a test double for scheduling.Scheduler.
type Scheduler struct {
	Fns        map[string]func(context.Context)
	Installs   int // entries installed, repeated names included
	PrepareErr error
	StartErr   error
	Started    bool
	Stopped    bool
	StopErr    error
	StopCtx    context.Context
}

// Prepare returns an install that stores fn by job name, unless PrepareErr is set.
func (s *Scheduler) Prepare(_ context.Context, j scheduling.Job, fn func(context.Context)) (func() scheduling.EntryID, error) {
	if s.PrepareErr != nil {
		return nil, s.PrepareErr
	}
	return func() scheduling.EntryID {
		if s.Fns == nil {
			s.Fns = map[string]func(context.Context){}
		}
		s.Fns[j.Name] = fn
		s.Installs++
		return scheduling.EntryID(s.Installs)
	}, nil
}

// Start marks the scheduler as started and returns StartErr.
func (s *Scheduler) Start(context.Context) error {
	s.Started = true
	return s.StartErr
}

// Stop marks the scheduler as stopped, records ctx, and returns StopErr.
func (s *Scheduler) Stop(ctx context.Context) error {
	s.Stopped, s.StopCtx = true, ctx
	return s.StopErr
}

// Observer is a thread-safe test double for scheduling.Observer.
type Observer struct {
	mu     sync.Mutex
	events []scheduling.Event
}

// Observe appends e to the recorded events.
func (o *Observer) Observe(_ context.Context, e scheduling.Event) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

// Events returns a snapshot of the observed events.
func (o *Observer) Events() []scheduling.Event {
	o.mu.Lock()
	defer o.mu.Unlock()
	ee := make([]scheduling.Event, len(o.events))
	copy(ee, o.events)
	return ee
}

// Publisher is a test double for scheduling.JobPublisher and the StagedJob it returns. The service
// serializes publications, so its records need no lock.
type Publisher struct {
	VerifyErr error
	StageErr  error
	CommitErr error
	// OnStage and OnCommit run inside the call; a test cancels, blocks or panics there.
	OnStage   func()
	OnCommit  func()
	Staged    []string
	Committed []string
	Discarded int
}

// Verify returns VerifyErr.
func (p *Publisher) Verify(context.Context) error { return p.VerifyErr }

// Stage records the job name and returns a staged job, unless StageErr is set.
func (p *Publisher) Stage(_ context.Context, j scheduling.Job) (scheduling.StagedJob, error) {
	if p.OnStage != nil {
		p.OnStage()
	}
	if p.StageErr != nil {
		return nil, p.StageErr
	}
	p.Staged = append(p.Staged, j.Name)
	return &stagedJob{publisher: p, name: j.Name}, nil
}

type stagedJob struct {
	publisher *Publisher
	name      string
}

func (s *stagedJob) Commit() error {
	if s.publisher.OnCommit != nil {
		s.publisher.OnCommit()
	}
	if s.publisher.CommitErr != nil {
		return s.publisher.CommitErr
	}
	s.publisher.Committed = append(s.publisher.Committed, s.name)
	return nil
}

func (s *stagedJob) Discard() { s.publisher.Discarded++ }
