package scheduling

import (
	"context"
	"errors"
	"fmt"
)

var (
	// ErrInvalidJob indicates a new definition that fails validation.
	ErrInvalidJob = errors.New("invalid job")
	// ErrMalformedJob indicates a definition that could not even be read: bad syntax, unknown or repeated
	// field, or a value of the wrong type. It comes together with ErrInvalidJob.
	ErrMalformedJob = errors.New("malformed job definition")
	// ErrNameConflict indicates a new definition that reuses a name with different content.
	ErrNameConflict = errors.New("name already used by a different job")
	// ErrConfigChanged indicates the job file is no longer the version the service applied.
	ErrConfigChanged = errors.New("job file changed outside the service")
	// ErrUnsupportedEdit indicates a job file that cannot be extended without altering what it holds.
	ErrUnsupportedEdit = errors.New("job file cannot be edited safely")
	// ErrWriteFailed indicates the job file was left as it was because writing failed.
	ErrWriteFailed = errors.New("job file was not written")
	// ErrCommitUncertain indicates the job file may have been replaced but the publication did not complete.
	ErrCommitUncertain = errors.New("job file may have been replaced and the publication did not complete")
	// ErrReadOnly indicates a service built without a publisher.
	ErrReadOnly = errors.New("publishing is not enabled")
)

// JobPublisher is the only writer of the job file the service was started from. The service never
// calls it concurrently.
type JobPublisher interface {
	// Verify returns ErrConfigChanged when the file is no longer the applied version.
	Verify(ctx context.Context) error
	// Stage prepares, aside, the file with j appended. Nothing visible changes.
	Stage(ctx context.Context, j Job) (StagedJob, error)
}

// StagedJob is a prepared change of the job file.
type StagedJob interface {
	// Commit replaces the job file. It takes no context: once started it runs to the end. An error
	// wrapping ErrCommitUncertain means the file may already have been replaced.
	Commit() error
	// Discard drops what was prepared; after the file was replaced it does nothing.
	Discard()
}

// WithPublisher enables Publish. Use the same value as loader when it needs to know the applied version.
func WithPublisher(p JobPublisher) Option {
	return func(s *service) { s.publisher = p }
}

// Publish implements UseCase.
func (s *service) Publish(ctx context.Context, j Job) (created bool, err error) {
	if err := j.ValidateNew(); err != nil {
		return false, err
	}
	if s.publisher == nil {
		return false, ErrReadOnly
	}
	j = j.clone()
	s.changes.Lock()
	defer s.changes.Unlock()
	if s.admission.current() == StateStopping {
		return false, ErrStopping
	}
	defer func() { s.noteJobFile(err) }()
	if err := s.publisher.Verify(ctx); err != nil {
		return false, err
	}
	if applied, ok := s.jobs[j.Name]; ok {
		if applied.Equivalent(j) {
			return false, nil
		}
		return false, fmt.Errorf("job %q: %w", j.Name, ErrNameConflict)
	}
	if err := s.addPublished(ctx, j); err != nil {
		return false, err
	}
	return true, nil
}

// addPublished prepares the schedule entry and the file, and only then commits both.
func (s *service) addPublished(ctx context.Context, j Job) error {
	install, err := s.scheduler.Prepare(ctx, j, s.jobFunc(j))
	if err != nil {
		return InField("schedule", fmt.Errorf("%w: %w", ErrInvalidJob, err))
	}
	staged, err := s.publisher.Stage(ctx, j)
	if err != nil {
		return err
	}
	defer staged.Discard()
	if err := ctx.Err(); err != nil {
		return err // the last point where giving up still changes nothing
	}
	err = s.admission.exclusive(func() error { return s.commit(j, staged, install) })
	// The outcome is reported even when the caller already left.
	ctx = context.WithoutCancel(ctx)
	if errors.Is(err, ErrCommitUncertain) {
		close(s.degraded) // admission is closed for good, so this happens once
		s.observe(ctx, Event{Kind: EventSchedulerDegraded, Job: j, Err: err})
	}
	if err != nil {
		return err
	}
	s.observe(ctx, Event{Kind: EventJobRegistered, Job: j})
	return nil
}

// commit replaces the file and then installs the entry. A panic in between leaves the two possibly
// apart, which is the uncertain case.
func (s *service) commit(j Job, staged StagedJob, install func() EntryID) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%w: panic: %v", ErrCommitUncertain, r)
		}
	}()
	if err := staged.Commit(); err != nil {
		return err
	}
	install()
	s.jobs[j.Name] = j
	s.applied.Add(1)
	return nil
}

// noteJobFile remembers whether the latest publication could use the job file.
func (s *service) noteJobFile(err error) {
	switch {
	case err == nil, errors.Is(err, ErrNameConflict):
		s.fileFailed.Store(false)
	case errors.Is(err, ErrConfigChanged), errors.Is(err, ErrUnsupportedEdit),
		errors.Is(err, ErrWriteFailed), errors.Is(err, ErrCommitUncertain):
		s.fileFailed.Store(true)
	}
}
