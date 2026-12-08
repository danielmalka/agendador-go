package trigger

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
)

func TestValidator(t *testing.T) {
	v := NewValidator()
	for _, spec := range []scheduling.Schedule{"* * * * *", "0 * * * * *", "@every 1s"} {
		if err := v.Validate(context.Background(), spec); err != nil {
			t.Errorf("%q rejected: %v", spec, err)
		}
	}
	if v.Validate(context.Background(), "nope") == nil {
		t.Error(`"nope" accepted`)
	}
}

func install(t *testing.T, s *Scheduler, j scheduling.Job, fn func(context.Context)) scheduling.EntryID {
	t.Helper()
	add, err := s.Prepare(context.Background(), j, fn)
	if err != nil {
		t.Fatal(err)
	}
	return add()
}

func TestPrepareInvalidSchedule(t *testing.T) {
	s := NewScheduler(nil)
	add, err := s.Prepare(context.Background(), scheduling.Job{Name: "j", Schedule: "nope"}, func(context.Context) {})
	if add != nil || err == nil || !strings.Contains(err.Error(), `"j"`) || len(s.cron.Entries()) != 0 {
		t.Fatalf("add = %v, err = %v, entries = %d", add != nil, err, len(s.cron.Entries()))
	}
}

func TestInstallIntoRunningCronKeepsTheOtherEntries(t *testing.T) {
	s := NewScheduler(nil)
	noop := func(context.Context) {}
	first := install(t, s, scheduling.Job{Name: "first", Schedule: "@every 1h"}, noop)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Stop(context.Background()) }()
	running, before := s.cron, s.cron.Entry(cron.EntryID(first)).Next

	add, err := s.Prepare(context.Background(), scheduling.Job{Name: "late", Schedule: "@every 2h"}, noop)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s.cron.Entries()); n != 1 {
		t.Fatalf("preparing must not register: entries = %d", n)
	}
	late := add()
	entries := s.cron.Entries()
	if s.cron != running || len(entries) != 2 || late == first || s.cron.Entry(cron.EntryID(late)).Next.IsZero() {
		t.Fatalf("late entry not installed in the running cron: %+v", entries)
	}
	if got := s.cron.Entry(cron.EntryID(first)).Next; before.IsZero() || !got.Equal(before) {
		t.Fatalf("next @every moved: %v -> %v", before, got)
	}
}

func TestPauseAndResumeDoNotTouchTheCronEntries(t *testing.T) {
	s := NewScheduler(nil)
	jobs := []scheduling.Job{{Name: "a", Schedule: "@every 1h"}, {Name: "b", Schedule: "@every 2h"}}
	uc := scheduling.NewService(&mock.Loader{Jobs: jobs}, &mock.Runner{}, s, nil)
	ctx := context.Background()
	if err := uc.Start(ctx, "x.yml"); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = uc.Stop(ctx) }()
	snapshot := func() (out []string) {
		for _, e := range s.cron.Entries() {
			out = append(out, e.Next.String())
		}
		slices.Sort(out)
		return out
	}
	before := snapshot()
	for _, paused := range []bool{true, false, false} {
		if err := uc.SetPaused(ctx, paused); err != nil {
			t.Fatal(err)
		}
	}
	if after := snapshot(); len(after) != 2 || !slices.Equal(before, after) {
		t.Fatalf("entries changed: %v -> %v", before, after)
	}
}

func TestCronTriggersAndStops(t *testing.T) {
	s := NewScheduler(nil)
	ran := make(chan struct{}, 1)
	install(t, s, scheduling.Job{Name: "tick", Schedule: "@every 1s"}, func(context.Context) {
		select {
		case ran <- struct{}{}:
		default:
		}
	})
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
	case <-time.After(3 * time.Second):
		t.Fatal("job never triggered")
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStopCancelsJobContextWhenWaitExpires(t *testing.T) {
	s := NewScheduler(nil)
	started, canceled := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	install(t, s, scheduling.Job{Name: "hang", Schedule: "@every 1s"}, func(ctx context.Context) {
		if once.CompareAndSwap(false, true) {
			close(started)
			<-ctx.Done()
			close(canceled)
		}
	})
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("job never started")
	}
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel() // wait budget already exhausted
	if err := s.Stop(stopCtx); err == nil {
		t.Fatal("want error when running job outlives ctx")
	}
	select {
	case <-canceled:
	default:
		t.Fatal("job context was not canceled by Stop")
	}
}

// The service recovers its own runs; the adapter still keeps a panicking callback from taking the process down.
func TestPanicInCallbackIsRecoveredAndObserved(t *testing.T) {
	obs := &mock.Observer{}
	s := NewScheduler(obs)
	id := install(t, s, scheduling.Job{Name: "boom", Schedule: "@every 1h"}, func(context.Context) { panic("kaboom") })
	s.cron.Entry(cron.EntryID(id)).WrappedJob.Run() // must not panic
	ee := obs.Events()
	if len(ee) != 1 || ee[0].Kind != scheduling.EventJobPanicked || ee[0].Job.Name != "boom" || ee[0].RunID != "" || ee[0].At.IsZero() ||
		!errors.Is(ee[0].Err, scheduling.ErrJobPanicked) || !strings.Contains(ee[0].Err.Error(), "kaboom") {
		t.Fatalf("panic event not recorded: %+v", ee)
	}
}

// robfig/cron v3.0.1 slices past the end of a time zone prefix that has no expression after it.
func TestTimeZonePrefixWithoutExpressionIsAnError(t *testing.T) {
	for _, spec := range []scheduling.Schedule{"TZ=UTC", "CRON_TZ=UTC", "TZ=", "CRON_TZ=America/Sao_Paulo"} {
		if err := NewValidator().Validate(context.Background(), spec); err == nil {
			t.Errorf("Validate accepted %q", spec)
		}
		add, err := NewScheduler(nil).Prepare(context.Background(), scheduling.Job{Name: "j", Schedule: spec}, func(context.Context) {})
		if add != nil || err == nil || !strings.Contains(err.Error(), `"j"`) {
			t.Errorf("Prepare(%q): err = %v", spec, err)
		}
	}
	if err := NewValidator().Validate(context.Background(), "TZ=UTC @daily"); err != nil {
		t.Errorf("a prefix with an expression stays valid: %v", err)
	}
}
