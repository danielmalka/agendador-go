// Package scheduling defines the core job scheduling domain, entities, errors, and ports.
package scheduling

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// JobType says how a job's Command is launched.
type JobType string

const (
	// TypePython runs Command as a script through an interpreter.
	TypePython JobType = "python"
	// TypeCommand runs Command directly as an executable.
	TypeCommand JobType = "command"
)

// Schedule is a cron expression or descriptor accepted by a ScheduleValidator.
type Schedule string

// DefaultPythonInterpreter is used when a python job sets no Interpreter.
const DefaultPythonInterpreter = "python3"

var (
	// ErrEmptyName indicates a job without a name.
	ErrEmptyName = errors.New("name is required")
	// ErrEmptySchedule indicates a job without a schedule.
	ErrEmptySchedule = errors.New("schedule is required")
	// ErrEmptyCommand indicates a job without a command.
	ErrEmptyCommand = errors.New("command is required")
	// ErrInvalidJobType indicates an unsupported JobType.
	ErrInvalidJobType = errors.New("unknown type")
	// ErrNegativeTimeout indicates a negative job timeout.
	ErrNegativeTimeout = errors.New("timeout must not be negative")
	// ErrDuplicateJob indicates a repeated job name in the same configuration.
	ErrDuplicateJob = errors.New("duplicate name")
	// ErrJobSkipped indicates a trigger was skipped because a prior run is still active.
	ErrJobSkipped = errors.New("previous run still in progress")
	// ErrJobPanicked indicates a job execution panicked.
	ErrJobPanicked = errors.New("job panicked")
	// ErrStopping indicates the service is shutting down and no longer changes state.
	ErrStopping = errors.New("scheduler is stopping")
)

// State says whether triggers are admitted.
type State string

const (
	// StateActive admits triggers. It is the state of a service that just started: a pause does not survive a restart.
	StateActive State = "active"
	// StatePaused discards new triggers; runs already admitted finish.
	StatePaused State = "paused"
	// StateStopping discards new triggers for good.
	StateStopping State = "stopping"
)

// Status is what the service knows about itself without reading the disk.
type Status struct {
	State State
	Jobs  int
	// Writable reports that publishing is enabled and the last use of the job file worked.
	Writable bool
}

// Job is a scheduled unit of work.
type Job struct {
	Name        string
	Schedule    Schedule
	Type        JobType
	Command     string
	Args        []string
	Interpreter string
	Timeout     time.Duration // zero means no timeout
	Env         map[string]string
	WorkDir     string
}

// Validate checks the structural invariants of a job (not the schedule syntax).
func (j Job) Validate() error {
	switch {
	case j.Name == "":
		return InField("name", ErrEmptyName)
	case j.Schedule == "":
		return InField("schedule", ErrEmptySchedule)
	case j.Command == "":
		return InField("command", ErrEmptyCommand)
	case j.Type != TypePython && j.Type != TypeCommand:
		return InField("type", fmt.Errorf("%w %q (want %q or %q)", ErrInvalidJobType, j.Type, TypePython, TypeCommand))
	case j.Timeout < 0:
		return InField("timeout", ErrNegativeTimeout)
	}
	return nil
}

// Argv returns the executable and arguments to launch; it never involves a shell.
func (j Job) Argv() (string, []string) {
	if j.Type == TypePython {
		interpreter := j.Interpreter
		if interpreter == "" {
			interpreter = DefaultPythonInterpreter
		}
		return interpreter, append([]string{j.Command}, j.Args...)
	}
	return j.Command, append([]string(nil), j.Args...)
}

// Result is the outcome of one job execution. Output is truncated by the runner.
type Result struct {
	ExitCode int // -1 when the process was killed by a signal or never started
	Duration time.Duration
	Stdout   string
	Stderr   string
	// StdoutTruncated and StderrTruncated report that the stream exceeded the runner's limit.
	StdoutTruncated bool
	StderrTruncated bool
}

// EventKind identifies a scheduling or job execution lifecycle event.
type EventKind string

const (
	// EventJobRegistered signals that a job was registered in the scheduler.
	EventJobRegistered EventKind = "job_registered"
	// EventSchedulerStarted signals that the scheduler started dispatching jobs.
	EventSchedulerStarted EventKind = "scheduler_started"
	// EventJobStarted signals that a job run began.
	EventJobStarted EventKind = "job_started"
	// EventJobFinished signals that a job run completed with zero exit code.
	EventJobFinished EventKind = "job_finished"
	// EventJobFailed signals that a job run failed.
	EventJobFailed EventKind = "job_failed"
	// EventJobSkipped signals that a trigger was skipped because the job was already running.
	EventJobSkipped EventKind = "job_skipped"
	// EventJobPanicked signals that a job run panicked and was recovered.
	EventJobPanicked EventKind = "job_panicked"
	// EventSchedulerDegraded signals that a publication ended uncertain and the shutdown began.
	EventSchedulerDegraded EventKind = "scheduler_degraded"
)

// Event carries a scheduling lifecycle event or asynchronous job error to the entrypoint.
//
// A run is one admitted trigger: it emits job_started and then exactly one of job_finished, job_failed
// or job_panicked, all with the same RunID. A discarded trigger is not a run: an overlap emits
// job_skipped without RunID, and a trigger discarded by a pause or a shutdown emits nothing.
// Observe is called from the goroutine of each trigger, so concurrently: for different jobs, and also for
// the same one, where the job_skipped of an overlap can arrive while the run's job_finished is being observed.
type Event struct {
	Kind  EventKind
	RunID string    // opaque and unique; empty outside a run
	At    time.Time // UTC; for a run, its start and its end
	// Job is the full definition, for logging. Anything that stores or serves events must copy only
	// the fields it needs: Env may hold secrets.
	Job      Job
	JobCount int    // scheduler_started only
	Result   Result // job_finished and job_failed only; a panic has no exit code
	Err      error  // job_failed, job_skipped and job_panicked
}

// Observer receives scheduling lifecycle events and asynchronous job errors.
type Observer interface {
	Observe(ctx context.Context, e Event)
}

// ObserverFunc adapts a function to Observer.
type ObserverFunc func(ctx context.Context, e Event)

// Observe implements Observer.
func (f ObserverFunc) Observe(ctx context.Context, e Event) {
	f(ctx, e)
}

// UseCase defines the job scheduling application operations.
type UseCase interface {
	Start(ctx context.Context, configPath string) error
	// CloseAdmission refuses, for good, every later run, pause and publication. It returns after a
	// publication being committed, so nothing changes once it has returned. Stop does it too.
	CloseAdmission()
	// Stop closes admission for good and waits for running jobs until ctx is done.
	Stop(ctx context.Context) error
	// SetPaused pauses or resumes admission. Repeating the current state does nothing; once Stop was
	// called it returns ErrStopping. After it returns with true, no further trigger is admitted; one that
	// reserved its job before the pause is already a run and may only then start its process.
	SetPaused(ctx context.Context, paused bool) error
	State(ctx context.Context) State
	// Status reports the state, the number of applied jobs and whether publishing is expected to work.
	Status(ctx context.Context) Status
	// Publish adds j to the job file and to the running schedule. created is false when an equivalent
	// job is already applied. It never overwrites a job, never runs it at once, and works while paused.
	// ctx can cancel only until the file starts being replaced.
	Publish(ctx context.Context, j Job) (created bool, err error)
	// Degraded is closed when a publication ends uncertain. Admission is then closed for good and the
	// caller must finish the shutdown with Stop.
	Degraded() <-chan struct{}
}

// JobLoader reads and validates job definitions.
type JobLoader interface {
	Load(ctx context.Context, path string) ([]Job, error)
}

// ScheduleValidator checks whether a schedule expression is valid.
type ScheduleValidator interface {
	Validate(ctx context.Context, s Schedule) error
}

// ScheduleValidatorFunc adapts a function to ScheduleValidator.
type ScheduleValidatorFunc func(ctx context.Context, s Schedule) error

// Validate implements ScheduleValidator.
func (f ScheduleValidatorFunc) Validate(ctx context.Context, s Schedule) error {
	return f(ctx, s)
}

// Runner executes a job once. Result is always populated; the error reports
// failures such as a non-zero exit, a timeout or a launch problem.
type Runner interface {
	Run(ctx context.Context, j Job) (Result, error)
}

// EntryID identifies one installed entry inside a Scheduler.
type EntryID int

// Scheduler triggers registered functions on each job's schedule.
type Scheduler interface {
	// Prepare compiles the job's schedule without registering anything. The returned install adds the
	// entry, also to a running scheduler, without moving the other entries; it cannot fail.
	Prepare(ctx context.Context, j Job, fn func(ctx context.Context)) (install func() EntryID, err error)
	Start(ctx context.Context) error
	// Stop halts new triggers and waits for running ones until ctx is done.
	Stop(ctx context.Context) error
}
