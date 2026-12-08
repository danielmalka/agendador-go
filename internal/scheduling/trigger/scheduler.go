// Package trigger adapts robfig/cron to the scheduling.Scheduler and scheduling.ScheduleValidator ports.
package trigger

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

// parser accepts 5-field specs, an optional leading seconds field and
// descriptors such as @every and @daily. Validator and Scheduler share it.
var parser = cron.NewParser(
	cron.SecondOptional | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor,
)

// parseSchedule is the only way into the library parser. A panic there becomes an error: robfig/cron
// v3.0.1 panics on a TZ= or CRON_TZ= prefix with no expression, and a schedule can come from outside.
func parseSchedule(s scheduling.Schedule) (schedule cron.Schedule, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("the cron parser cannot read it; a TZ= or CRON_TZ= prefix needs a schedule after it")
		}
	}()
	return parser.Parse(string(s))
}

// Validator implements scheduling.ScheduleValidator using robfig/cron's parser.
type Validator struct{}

var _ scheduling.ScheduleValidator = (*Validator)(nil)

// NewValidator builds a ScheduleValidator backed by robfig/cron.
func NewValidator() *Validator {
	return &Validator{}
}

// Validate reports whether s is a schedule accepted by the cron parser.
func (*Validator) Validate(_ context.Context, s scheduling.Schedule) error {
	_, err := parseSchedule(s)
	return err
}

// Scheduler implements scheduling.Scheduler.
type Scheduler struct {
	cron     *cron.Cron
	observer scheduling.Observer
	baseCtx  context.Context // parent of every job context; canceled when Stop gives up waiting
	cancel   context.CancelFunc
}

var _ scheduling.Scheduler = (*Scheduler)(nil)

// NewScheduler builds a scheduler that reports a panicking callback to obs.
func NewScheduler(obs scheduling.Observer) *Scheduler {
	if obs == nil {
		obs = scheduling.ObserverFunc(func(context.Context, scheduling.Event) {})
	}
	baseCtx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		cron:     cron.New(cron.WithParser(parser)),
		observer: obs,
		baseCtx:  baseCtx,
		cancel:   cancel,
	}
}

// Prepare parses the job's schedule; the returned install adds it to the same cron, running or not.
// Overlapping triggers are the caller's concern: fn runs on every one of them.
func (s *Scheduler) Prepare(_ context.Context, j scheduling.Job, fn func(ctx context.Context)) (func() scheduling.EntryID, error) {
	schedule, err := parseSchedule(j.Schedule)
	if err != nil {
		return nil, fmt.Errorf("schedule job %q: %w", j.Name, err)
	}
	run := cron.FuncJob(func() { s.fire(s.baseCtx, j, fn) })
	return func() scheduling.EntryID {
		return scheduling.EntryID(s.cron.Schedule(schedule, run))
	}, nil
}

// Start begins triggering jobs in the background.
func (s *Scheduler) Start(ctx context.Context) error {
	s.cancel()
	s.baseCtx, s.cancel = context.WithCancel(context.WithoutCancel(ctx))
	s.cron.Start()
	return nil
}

// Stop stops new triggers and waits for running jobs until ctx is done. If ctx
// expires first, the jobs' context is canceled so their processes are killed.
func (s *Scheduler) Stop(ctx context.Context) error {
	defer s.cancel()
	done := s.cron.Stop().Done()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		s.cancel()
		<-done // jobs return promptly once killed; the runner bounds the wait
		return fmt.Errorf("waiting for running jobs: %w", ctx.Err())
	}
}

// fire keeps a panicking callback from taking the process down: the cron library does not recover.
// The service recovers its own runs, so this event carries no RunID.
func (s *Scheduler) fire(ctx context.Context, j scheduling.Job, fn func(ctx context.Context)) {
	defer func() {
		if r := recover(); r != nil {
			s.observer.Observe(ctx, scheduling.Event{
				Kind: scheduling.EventJobPanicked,
				At:   time.Now().UTC(),
				Job:  j,
				Err:  fmt.Errorf("%w: %v", scheduling.ErrJobPanicked, r),
			})
		}
	}()
	fn(ctx)
}
