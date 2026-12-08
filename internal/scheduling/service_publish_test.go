package scheduling_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
)

func newJob(name string) scheduling.Job {
	return scheduling.Job{Name: name, Schedule: "@daily", Type: scheduling.TypeCommand, Command: "echo"}
}

func publishingService(t *testing.T, publisher *mock.Publisher) harness {
	t.Helper()
	h := harness{sched: &mock.Scheduler{}, runner: &mock.Runner{}, obs: &mock.Observer{}}
	h.uc = scheduling.NewService(&mock.Loader{Jobs: []scheduling.Job{newJob("seed")}}, h.runner, h.sched, h.obs, scheduling.WithPublisher(publisher))
	if err := h.uc.Start(context.Background(), "x.yml"); err != nil {
		t.Fatal(err)
	}
	return h
}

func (h harness) publish(j scheduling.Job) (bool, error) {
	return h.uc.Publish(context.Background(), j)
}

func degraded(uc scheduling.UseCase) bool {
	select {
	case <-uc.Degraded():
		return true
	default:
		return false
	}
}

func TestPublishCommitsThenInstallsAndNeverRunsAtOnce(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	publisher.OnCommit = func() {
		if _, installed := h.sched.Fns["new"]; installed {
			t.Error("the entry must not be installed before the file is committed")
		}
	}
	created, err := h.publish(newJob("new"))
	if !created || err != nil {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if !slices.Equal(publisher.Committed, []string{"new"}) || h.sched.Installs != 2 || len(h.runner.Ran()) != 0 {
		t.Fatalf("committed = %v, installs = %d, ran = %v", publisher.Committed, h.sched.Installs, h.runner.Ran())
	}
	ee := h.obs.Events()
	if last := ee[len(ee)-1]; last.Kind != scheduling.EventJobRegistered || last.Job.Name != "new" {
		t.Fatalf("last event = %+v", last)
	}
	h.fire("new")
	if !slices.Equal(h.runner.Ran(), []string{"new"}) {
		t.Fatalf("ran = %v", h.runner.Ran())
	}
}

func TestPublishSameNameIsIdempotentOrAConflict(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	python := scheduling.Job{Name: "py", Schedule: "@daily", Type: scheduling.TypePython, Command: "s.py"}
	if _, err := h.publish(python); err != nil {
		t.Fatal(err)
	}
	repeat := python
	repeat.Interpreter, repeat.Args = scheduling.DefaultPythonInterpreter, []string{}
	for _, j := range []scheduling.Job{python, repeat, newJob("seed")} { // seed came from the file
		if created, err := h.publish(j); created || err != nil {
			t.Fatalf("repeat of %q: created = %v, err = %v", j.Name, created, err)
		}
	}
	changed := python
	changed.Command = "other.py"
	if created, err := h.publish(changed); created || !errors.Is(err, scheduling.ErrNameConflict) {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if !slices.Equal(publisher.Staged, []string{"py"}) || h.sched.Installs != 2 {
		t.Fatalf("staged = %v, installs = %d: only the first publication writes", publisher.Staged, h.sched.Installs)
	}
}

func TestPublishFailuresBeforeTheCommitChangeNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		publisher *mock.Publisher
		prepare   error
		job       scheduling.Job
		want      error
	}{
		"invalid definition": {publisher: &mock.Publisher{}, job: scheduling.Job{Name: "new"}, want: scheduling.ErrInvalidJob},
		"invalid schedule":   {publisher: &mock.Publisher{}, prepare: errors.New("bad spec"), job: newJob("new"), want: scheduling.ErrInvalidJob},
		"file changed":       {publisher: &mock.Publisher{VerifyErr: scheduling.ErrConfigChanged}, job: newJob("new"), want: scheduling.ErrConfigChanged},
		"file not editable":  {publisher: &mock.Publisher{StageErr: scheduling.ErrUnsupportedEdit}, job: newJob("new"), want: scheduling.ErrUnsupportedEdit},
		"rename failed":      {publisher: &mock.Publisher{CommitErr: scheduling.ErrWriteFailed}, job: newJob("new"), want: scheduling.ErrWriteFailed},
	} {
		t.Run(name, func(t *testing.T) {
			h := publishingService(t, tt.publisher)
			h.sched.PrepareErr = tt.prepare
			created, err := h.publish(tt.job)
			if created || !errors.Is(err, tt.want) {
				t.Fatalf("created = %v, err = %v, want %v", created, err, tt.want)
			}
			if h.sched.Installs != 1 || len(tt.publisher.Committed) != 0 || degraded(h.uc) || h.uc.State(context.Background()) != scheduling.StateActive {
				t.Fatalf("installs = %d, committed = %v, state = %s", h.sched.Installs, tt.publisher.Committed, h.uc.State(context.Background()))
			}
			if tt.publisher.Discarded != len(tt.publisher.Staged) {
				t.Fatalf("staged %d, discarded %d", len(tt.publisher.Staged), tt.publisher.Discarded)
			}
			// The failure does not block the next publication.
			h.sched.PrepareErr, tt.publisher.VerifyErr, tt.publisher.StageErr, tt.publisher.CommitErr = nil, nil, nil, nil
			if created, err := h.publish(newJob("new")); !created || err != nil {
				t.Fatalf("next publication: created = %v, err = %v", created, err)
			}
		})
	}
}

func TestUncertainCommitDegradesAndStartsTheShutdown(t *testing.T) {
	for name, arrange := range map[string]func(*mock.Publisher){
		"directory not synced": func(p *mock.Publisher) { p.CommitErr = fmt.Errorf("sync: %w", scheduling.ErrCommitUncertain) },
		"panic after commit":   func(p *mock.Publisher) { p.OnCommit = func() { panic("kaboom") } },
	} {
		t.Run(name, func(t *testing.T) {
			publisher := &mock.Publisher{}
			arrange(publisher)
			h := publishingService(t, publisher)
			created, err := h.publish(newJob("new"))
			if created || !errors.Is(err, scheduling.ErrCommitUncertain) {
				t.Fatalf("created = %v, err = %v", created, err)
			}
			if !degraded(h.uc) || h.uc.State(context.Background()) != scheduling.StateStopping || h.sched.Installs != 1 {
				t.Fatalf("degraded = %v, state = %s, installs = %d", degraded(h.uc), h.uc.State(context.Background()), h.sched.Installs)
			}
			ee := h.obs.Events()
			if last := ee[len(ee)-1]; last.Kind != scheduling.EventSchedulerDegraded || !errors.Is(last.Err, scheduling.ErrCommitUncertain) {
				t.Fatalf("last event = %+v", last)
			}
			publisher.CommitErr, publisher.OnCommit = nil, nil
			if _, err := h.publish(newJob("later")); !errors.Is(err, scheduling.ErrStopping) {
				t.Fatalf("further changes must be blocked: %v", err)
			}
			if err := h.uc.SetPaused(context.Background(), false); !errors.Is(err, scheduling.ErrStopping) {
				t.Fatalf("resume = %v", err)
			}
			h.fire("seed")
			if len(h.runner.Ran()) != 0 {
				t.Fatalf("no run is admitted once degraded: %v", h.runner.Ran())
			}
			if err := h.uc.Stop(context.Background()); err != nil || !h.sched.Stopped {
				t.Fatalf("the normal shutdown still works: %v", err)
			}
		})
	}
}

func TestPublishCancellation(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	ctx, cancel := context.WithCancel(context.Background())
	publisher.OnStage = cancel // the caller gives up before the commit
	if created, err := h.uc.Publish(ctx, newJob("early")); created || !errors.Is(err, context.Canceled) {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if len(publisher.Committed) != 0 || publisher.Discarded != 1 || h.sched.Installs != 1 {
		t.Fatalf("committed = %v, discarded = %d, installs = %d", publisher.Committed, publisher.Discarded, h.sched.Installs)
	}

	ctx, cancel = context.WithCancel(context.Background())
	publisher.OnStage, publisher.OnCommit = nil, cancel // gives up while the file is being replaced
	if created, err := h.uc.Publish(ctx, newJob("late")); !created || err != nil {
		t.Fatalf("after the rename the publication completes: created = %v, err = %v", created, err)
	}
	if h.sched.Installs != 2 {
		t.Fatalf("installs = %d", h.sched.Installs)
	}
}

func TestPublishWhilePausedWaitsForResume(t *testing.T) {
	h := publishingService(t, &mock.Publisher{})
	setPaused(t, h.uc, true)
	if created, err := h.publish(newJob("new")); !created || err != nil {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	h.fire("new")
	setPaused(t, h.uc, false)
	if len(h.runner.Ran()) != 0 {
		t.Fatalf("the trigger missed while paused is not replayed: %v", h.runner.Ran())
	}
	h.fire("new")
	if !slices.Equal(h.runner.Ran(), []string{"new"}) {
		t.Fatalf("ran = %v", h.runner.Ran())
	}
}

func TestShutdownWaitsForTheCommitInProgressAndRefusesLaterOnes(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	inCommit, release := make(chan struct{}), make(chan struct{})
	publisher.OnCommit = func() { close(inCommit); <-release }
	published := make(chan error, 1)
	go func() { _, err := h.publish(newJob("new")); published <- err }()
	<-inCommit
	stopped := make(chan error, 1)
	go func() { stopped <- h.uc.Stop(context.Background()) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned in the middle of a commit")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	if err := <-published; err != nil {
		t.Fatal(err)
	}
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	publisher.OnCommit = nil
	if _, err := h.publish(newJob("late")); !errors.Is(err, scheduling.ErrStopping) {
		t.Fatalf("err = %v", err)
	}
}

func TestConcurrentPublications(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	const callers = 20
	var wg sync.WaitGroup
	results := make(chan bool, 2*callers)
	for i := range callers {
		wg.Add(2)
		for _, name := range []string{"shared", fmt.Sprintf("own-%d", i)} {
			go func() {
				defer wg.Done()
				created, err := h.publish(newJob(name))
				if err != nil {
					t.Error(err)
				}
				results <- created
			}()
		}
	}
	wg.Wait()
	close(results)
	created := 0
	for c := range results {
		if c {
			created++
		}
	}
	if created != callers+1 || len(publisher.Committed) != callers+1 || h.sched.Installs != callers+2 {
		t.Fatalf("created = %d, committed = %d, installs = %d", created, len(publisher.Committed), h.sched.Installs)
	}
}

func TestPublishKeepsItsOwnCopyOfTheDefinition(t *testing.T) {
	h := publishingService(t, &mock.Publisher{})
	j := newJob("new")
	j.Args, j.Env = []string{"ok"}, map[string]string{"A": "ok"}
	var ran scheduling.Job
	h.runner.Fn = func(_ context.Context, got scheduling.Job) (scheduling.Result, error) {
		ran = got
		return scheduling.Result{}, nil
	}
	if _, err := h.publish(j); err != nil {
		t.Fatal(err)
	}
	j.Args[0], j.Env["A"] = "changed", "changed"
	h.fire("new")
	if ran.Args[0] != "ok" || ran.Env["A"] != "ok" {
		t.Fatalf("a caller changed what runs after validation: %+v", ran)
	}
}

func TestPublishNeedsAPublisher(t *testing.T) {
	h := startService(t, &mock.Runner{}, "a")
	if _, err := h.publish(newJob("new")); !errors.Is(err, scheduling.ErrReadOnly) {
		t.Fatalf("err = %v", err)
	}
}

func TestShutdownDuringThePreparationRefusesTheCommit(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	publisher.OnStage = func() {
		if err := h.uc.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	}
	if created, err := h.publish(newJob("new")); created || !errors.Is(err, scheduling.ErrStopping) {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	if len(publisher.Committed) != 0 || publisher.Discarded != 1 || h.sched.Installs != 1 || degraded(h.uc) {
		t.Fatalf("committed = %v, discarded = %d, installs = %d", publisher.Committed, publisher.Discarded, h.sched.Installs)
	}
}
