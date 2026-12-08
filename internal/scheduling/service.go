package scheduling

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

type service struct {
	loader    JobLoader
	runner    Runner
	scheduler Scheduler
	observer  Observer
	now       func() time.Time
	admission admission
	publisher JobPublisher  // nil: the job file is only read
	degraded  chan struct{} // closed when a publication ends uncertain

	changes sync.Mutex     // one change of the job file at a time; guards jobs
	jobs    map[string]Job // the applied definitions, by name

	// Read by Status without waiting for a change in progress.
	applied    atomic.Int64 // len(jobs)
	fileFailed atomic.Bool
}

// Option adjusts a service built by NewService.
type Option func(*service)

// WithClock replaces the clock that stamps events. A nil clock is ignored.
func WithClock(now func() time.Time) Option {
	return func(s *service) {
		if now != nil {
			s.now = now
		}
	}
}

// NewService builds the scheduling use case.
func NewService(l JobLoader, r Runner, s Scheduler, obs Observer, opts ...Option) UseCase {
	if obs == nil {
		obs = ObserverFunc(func(context.Context, Event) {})
	}
	svc := &service{
		loader:    l,
		runner:    r,
		scheduler: s,
		observer:  obs,
		now:       time.Now,
		admission: admission{state: StateActive, running: map[string]bool{}},
		degraded:  make(chan struct{}),
		jobs:      map[string]Job{},
	}
	for _, opt := range opts {
		opt(svc)
	}
	return svc
}

// Start loads the jobs from configPath, registers them, and starts the scheduler.
func (s *service) Start(ctx context.Context, configPath string) error {
	s.changes.Lock()
	defer s.changes.Unlock()
	jj, err := s.loader.Load(ctx, configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	for _, j := range jj {
		install, err := s.scheduler.Prepare(ctx, j, s.jobFunc(j))
		if err != nil {
			return err
		}
		install()
		s.jobs[j.Name] = j
		s.applied.Store(int64(len(s.jobs)))
		s.observe(ctx, Event{Kind: EventJobRegistered, Job: j})
	}

	if err := s.scheduler.Start(ctx); err != nil {
		return err
	}
	s.observe(ctx, Event{Kind: EventSchedulerStarted, JobCount: len(jj)})
	return nil
}

// CloseAdmission implements UseCase.
func (s *service) CloseAdmission() {
	s.admission.close()
}

// Stop closes admission, halts new triggers and waits for running jobs until ctx is done.
func (s *service) Stop(ctx context.Context) error {
	s.admission.close()
	return s.scheduler.Stop(ctx)
}

// SetPaused implements UseCase. It never stops the scheduler nor cancels a run.
func (s *service) SetPaused(_ context.Context, paused bool) error {
	return s.admission.setPaused(paused)
}

// Degraded implements UseCase.
func (s *service) Degraded() <-chan struct{} {
	return s.degraded
}

// Status implements UseCase.
func (s *service) Status(ctx context.Context) Status {
	state := s.State(ctx)
	return Status{
		State:    state,
		Jobs:     int(s.applied.Load()),
		Writable: s.publisher != nil && !s.fileFailed.Load() && state != StateStopping,
	}
}

// State implements UseCase.
func (s *service) State(context.Context) State {
	return s.admission.current()
}

func (s *service) observe(ctx context.Context, e Event) {
	e.At = s.now().UTC()
	s.observer.Observe(ctx, e)
}

// jobFunc is what each trigger of j calls: it admits the trigger or discards it, without queueing.
func (s *service) jobFunc(j Job) func(context.Context) {
	return func(ctx context.Context) {
		if err := s.admission.reserve(j.Name); err != nil {
			if errors.Is(err, ErrJobSkipped) {
				s.observe(ctx, Event{Kind: EventJobSkipped, Job: j, Err: err})
			}
			return
		}
		defer s.admission.release(j.Name)
		s.run(ctx, j, rand.Text())
	}
}

func (s *service) run(ctx context.Context, j Job, runID string) {
	defer func() {
		if r := recover(); r != nil {
			s.observe(ctx, Event{Kind: EventJobPanicked, RunID: runID, Job: j, Err: fmt.Errorf("%w: %v", ErrJobPanicked, r)})
		}
	}()
	s.observe(ctx, Event{Kind: EventJobStarted, RunID: runID, Job: j})
	res, err := s.runner.Run(ctx, j)
	if err != nil {
		s.observe(ctx, Event{Kind: EventJobFailed, RunID: runID, Job: j, Result: res, Err: err})
		return
	}
	s.observe(ctx, Event{Kind: EventJobFinished, RunID: runID, Job: j, Result: res})
}

var errNotAdmitting = errors.New("not admitting triggers")

// admission holds the global state and the names with a run in progress under one short lock, so a
// pause and a trigger cannot interleave. The lock is never held while a job runs.
type admission struct {
	mu      sync.Mutex
	state   State
	running map[string]bool
}

// reserve claims name for one run; the claim is the logical start of that run.
func (a *admission) reserve(name string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.state != StateActive:
		return errNotAdmitting
	case a.running[name]:
		return ErrJobSkipped
	}
	a.running[name] = true
	return nil
}

func (a *admission) release(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.running, name)
}

func (a *admission) setPaused(paused bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == StateStopping {
		return ErrStopping
	}
	a.state = StateActive
	if paused {
		a.state = StatePaused
	}
	return nil
}

// exclusive runs commit with admission held, so no trigger, pause or shutdown interleaves with it.
// A commit that ends uncertain closes admission before the lock is released.
func (a *admission) exclusive(commit func() error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state == StateStopping {
		return ErrStopping
	}
	err := commit()
	if errors.Is(err, ErrCommitUncertain) {
		a.state = StateStopping
	}
	return err
}

func (a *admission) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = StateStopping
}

func (a *admission) current() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}
