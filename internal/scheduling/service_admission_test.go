package scheduling_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
)

// fixedNow is deliberately not UTC: events must be.
var fixedNow = time.Date(2026, 12, 7, 9, 0, 0, 0, time.FixedZone("BRT", -3*60*60))

type harness struct {
	uc     scheduling.UseCase
	sched  *mock.Scheduler
	runner *mock.Runner
	obs    *mock.Observer
}

func startService(t *testing.T, runner *mock.Runner, names ...string) harness {
	t.Helper()
	jj := make([]scheduling.Job, len(names))
	for i, name := range names {
		jj[i] = scheduling.Job{Name: name}
	}
	h := harness{sched: &mock.Scheduler{}, runner: runner, obs: &mock.Observer{}}
	h.uc = scheduling.NewService(&mock.Loader{Jobs: jj}, runner, h.sched, h.obs, scheduling.WithClock(func() time.Time { return fixedNow }))
	if err := h.uc.Start(context.Background(), "x.yml"); err != nil {
		t.Fatal(err)
	}
	return h
}

// fire simulates one trigger of the named job and returns when its callback does.
func (h harness) fire(name string) { h.sched.Fns[name](context.Background()) }

// runEvents drops the setup events.
func (h harness) runEvents() []scheduling.Event {
	return slices.DeleteFunc(h.obs.Events(), func(e scheduling.Event) bool {
		return e.Kind == scheduling.EventJobRegistered || e.Kind == scheduling.EventSchedulerStarted
	})
}

func kinds(ee []scheduling.Event) (kk []scheduling.EventKind) {
	for _, e := range ee {
		kk = append(kk, e.Kind)
	}
	return kk
}

// heldRunner keeps the first run open until release is closed and sends its context on entered. Later
// runs return at once, so a run that should have been discarded fails an assertion instead of hanging.
func heldRunner() (r *mock.Runner, entered chan context.Context, release chan struct{}) {
	entered, release = make(chan context.Context, 1), make(chan struct{})
	var held atomic.Bool
	r = &mock.Runner{Fn: func(ctx context.Context, _ scheduling.Job) (scheduling.Result, error) {
		if held.CompareAndSwap(false, true) {
			entered <- ctx
			<-release
		}
		return scheduling.Result{Stdout: "done"}, nil
	}}
	return r, entered, release
}

func setPaused(t *testing.T, uc scheduling.UseCase, paused bool) {
	t.Helper()
	if err := uc.SetPaused(context.Background(), paused); err != nil {
		t.Fatal(err)
	}
}

func TestLongRunFinishesWhilePaused(t *testing.T) {
	runner, entered, release := heldRunner()
	h := startService(t, runner, "long", "other")
	done := make(chan struct{})
	go func() { h.fire("long"); close(done) }()
	runCtx := <-entered

	setPaused(t, h.uc, true)
	h.fire("long")  // discarded by the pause, not reported as an overlap
	h.fire("other") // a free job is discarded too
	if runCtx.Err() != nil || h.sched.Stopped {
		t.Fatalf("pausing must not cancel or stop: ctx=%v stopped=%v", runCtx.Err(), h.sched.Stopped)
	}
	close(release)
	<-done

	ee := h.runEvents()
	if !slices.Equal(kinds(ee), []scheduling.EventKind{scheduling.EventJobStarted, scheduling.EventJobFinished}) || ee[1].Result.Stdout != "done" {
		t.Fatalf("events = %+v", ee)
	}
	if got := h.runner.Ran(); !slices.Equal(got, []string{"long"}) {
		t.Fatalf("ran = %v", got)
	}
}

func TestTriggerThatLosesTheRaceIsDiscarded(t *testing.T) {
	runner, entered, release := heldRunner()
	h := startService(t, runner, "a")
	const triggers = 50
	gate := make(chan struct{})
	var returned sync.WaitGroup
	losers := make(chan struct{}, triggers)
	returned.Add(triggers)
	for range triggers {
		go func() {
			defer returned.Done()
			<-gate
			h.fire("a")
			losers <- struct{}{}
		}()
	}
	close(gate)
	<-entered
	for range triggers - 1 {
		<-losers // every loser returns while the winner is still running
	}
	close(release)
	returned.Wait()

	skipped := 0
	for _, e := range h.runEvents() {
		if e.Kind == scheduling.EventJobSkipped {
			skipped++
			if e.RunID != "" || !errors.Is(e.Err, scheduling.ErrJobSkipped) {
				t.Fatalf("a skipped trigger is not a run: %+v", e)
			}
		}
	}
	if skipped != triggers-1 || len(h.runner.Ran()) != 1 {
		t.Fatalf("skipped = %d, runs = %d; want %d and 1 (no queue)", skipped, len(h.runner.Ran()), triggers-1)
	}
	h.fire("a") // the name is free again
	if len(h.runner.Ran()) != 2 {
		t.Fatalf("runs = %d, want 2 after release", len(h.runner.Ran()))
	}
}

func TestPauseAndResumeAreIdempotentAndKeepTheEntries(t *testing.T) {
	h := startService(t, &mock.Runner{}, "a", "b")
	ctx := context.Background()
	if got := h.uc.State(ctx); got != scheduling.StateActive {
		t.Fatalf("state at start = %q, want active", got)
	}
	setPaused(t, h.uc, false) // resuming an active service does nothing
	setPaused(t, h.uc, true)
	setPaused(t, h.uc, true)
	if got := h.uc.State(ctx); got != scheduling.StatePaused {
		t.Fatalf("state = %q, want paused", got)
	}
	h.fire("a")
	setPaused(t, h.uc, false)
	setPaused(t, h.uc, false)
	if len(h.runner.Ran()) != 0 {
		t.Fatalf("a trigger missed while paused must not be replayed: %v", h.runner.Ran())
	}
	h.fire("a")
	if got := h.runner.Ran(); !slices.Equal(got, []string{"a"}) || h.sched.Installs != 2 || h.uc.State(ctx) != scheduling.StateActive {
		t.Fatalf("ran = %v, installs = %d, state = %q", got, h.sched.Installs, h.uc.State(ctx))
	}
}

func TestStoppingIsIrreversible(t *testing.T) {
	runner, entered, release := heldRunner()
	h := startService(t, runner, "a", "b")
	done := make(chan struct{})
	go func() { h.fire("a"); close(done) }()
	<-entered
	if err := h.uc.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, paused := range []bool{false, true} {
		if err := h.uc.SetPaused(context.Background(), paused); !errors.Is(err, scheduling.ErrStopping) {
			t.Fatalf("SetPaused(%v) while stopping = %v, want ErrStopping", paused, err)
		}
	}
	h.fire("b") // a callback that had not reserved its name is discarded
	if got := h.uc.State(context.Background()); got != scheduling.StateStopping {
		t.Fatalf("state = %q", got)
	}
	close(release)
	<-done
	if got := h.runner.Ran(); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("ran = %v", got)
	}
}

func TestRunEventsShareOneIDAndCarryUTCTime(t *testing.T) {
	outcome := errors.New("exit status 3")
	runner := &mock.Runner{}
	runner.Fn = func(context.Context, scheduling.Job) (scheduling.Result, error) {
		switch len(runner.Ran()) {
		case 1:
			return scheduling.Result{}, nil
		case 2:
			return scheduling.Result{ExitCode: 3}, outcome
		}
		panic("kaboom")
	}
	h := startService(t, runner, "a")
	for range 3 {
		h.fire("a")
	}
	h.fire("a") // the name was released after the panic

	ee := h.runEvents()
	want := []scheduling.EventKind{
		scheduling.EventJobStarted, scheduling.EventJobFinished, scheduling.EventJobStarted, scheduling.EventJobFailed,
		scheduling.EventJobStarted, scheduling.EventJobPanicked, scheduling.EventJobStarted, scheduling.EventJobPanicked,
	}
	if !slices.Equal(kinds(ee), want) {
		t.Fatalf("kinds = %v", kinds(ee))
	}
	seen := map[string]bool{}
	for i := 0; i < len(ee); i += 2 {
		id := ee[i].RunID
		if id == "" || seen[id] || ee[i+1].RunID != id {
			t.Fatalf("run %d: started=%q terminal=%q", i/2, id, ee[i+1].RunID)
		}
		seen[id] = true
	}
	if p := ee[5]; !errors.Is(p.Err, scheduling.ErrJobPanicked) || !strings.Contains(p.Err.Error(), "kaboom") {
		t.Fatalf("panic event = %+v", p)
	}
	for _, e := range h.obs.Events() {
		if !e.At.Equal(fixedNow) || e.At.Location() != time.UTC {
			t.Fatalf("%s: At = %v, want %v in UTC", e.Kind, e.At, fixedNow)
		}
	}
}

func TestNilClockKeepsTheRealOne(t *testing.T) {
	obs := &mock.Observer{}
	uc := scheduling.NewService(&mock.Loader{Jobs: []scheduling.Job{{Name: "a"}}}, &mock.Runner{}, &mock.Scheduler{}, obs, scheduling.WithClock(nil))
	if err := uc.Start(context.Background(), "x.yml"); err != nil {
		t.Fatal(err)
	}
	if ee := obs.Events(); len(ee) == 0 || ee[0].At.IsZero() {
		t.Fatalf("events = %+v", ee)
	}
}
