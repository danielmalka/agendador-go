package history

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

var epoch = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func at(second int) time.Time { return epoch.Add(time.Duration(second) * time.Second) }

func event(kind scheduling.EventKind, id, job string, second int) scheduling.Event {
	return scheduling.Event{Kind: kind, RunID: id, At: at(second), Job: scheduling.Job{Name: job, Env: map[string]string{"TOKEN": "hush"}}}
}

func started(id, job string, second int) scheduling.Event {
	return event(scheduling.EventJobStarted, id, job, second)
}

func finished(id, job, stdout string, second int) scheduling.Event {
	e := event(scheduling.EventJobFinished, id, job, second)
	e.Result = scheduling.Result{Stdout: stdout, Duration: time.Second}
	return e
}

func observe(s *Store, ee ...scheduling.Event) {
	for _, e := range ee {
		s.Observe(context.Background(), e)
	}
}

func mustRun(t *testing.T, s *Store, id string) Run {
	t.Helper()
	r, err := s.Run(context.Background(), id)
	if err != nil {
		t.Fatalf("run %s: %v", id, err)
	}
	return r
}

func ids(rr []Run) []string {
	out := make([]string, len(rr))
	for i, r := range rr {
		out[i] = r.ID
	}
	return out
}

func TestInterleavedRunsKeepTheirOwnOutput(t *testing.T) {
	s := NewStore()
	observe(s, started("x1", "a", 0), started("x2", "b", 1))

	want := Run{ID: "x1", Job: "a", State: RunRunning, StartedAt: at(0)}
	if got := mustRun(t, s, "x1"); got != want {
		t.Fatalf("running = %+v", got)
	}

	observe(s, finished("x2", "b", "from b", 2), finished("x1", "a", "from a", 3))
	want = Run{ID: "x1", Job: "a", State: RunFinished, StartedAt: at(0),
		RunEnd: RunEnd{EndedAt: at(3), Duration: time.Second, HasExitCode: true, Stdout: "from a"}}
	if got := mustRun(t, s, "x1"); got != want {
		t.Fatalf("finished = %+v", got)
	}
	if got := mustRun(t, s, "x2"); got.Job != "b" || got.Stdout != "from b" || !got.EndedAt.Equal(at(2)) {
		t.Fatalf("b = %+v", got)
	}

	// The next run of a job starts with nothing from the previous one.
	observe(s, started("x3", "a", 4))
	if got := mustRun(t, s, "x3"); got.Stdout != "" || got.HasExitCode || !got.EndedAt.IsZero() {
		t.Fatalf("new run inherited something: %+v", got)
	}
	observe(s, finished("x3", "a", "", 5))
	if got := mustRun(t, s, "x3"); got.Stdout != "" {
		t.Fatalf("stdout leaked: %q", got.Stdout)
	}
	if got := mustRun(t, s, "x1"); got.Stdout != "from a" {
		t.Fatalf("older run changed: %q", got.Stdout)
	}
}

func TestFailureAndPanicEnds(t *testing.T) {
	s := NewStore()
	failed := event(scheduling.EventJobFailed, "f", "a", 2)
	failed.Result = scheduling.Result{ExitCode: -1, Duration: 2 * time.Second, Stderr: "boom"}
	failed.Err = fmt.Errorf("job interrupted: %w", context.DeadlineExceeded)
	panicked := event(scheduling.EventJobPanicked, "p", "b", 7)
	panicked.Err = fmt.Errorf("%w: kaboom", scheduling.ErrJobPanicked)
	observe(s, started("f", "a", 0), started("p", "b", 4), failed, panicked)

	f := mustRun(t, s, "f")
	if f.State != RunFailed || !f.HasExitCode || f.ExitCode != -1 || f.Duration != 2*time.Second ||
		f.Stderr != "boom" || !strings.Contains(f.Reason, "deadline exceeded") {
		t.Fatalf("failed = %+v", f)
	}
	p := mustRun(t, s, "p")
	if p.State != RunPanicked || p.HasExitCode || p.Duration != 3*time.Second || !strings.Contains(p.Reason, "kaboom") {
		t.Fatalf("panicked = %+v", p)
	}
}

func TestOnlyRunsAreRecordedAndTheFirstEndWins(t *testing.T) {
	s := NewStore()
	late := event(scheduling.EventJobPanicked, "x", "a", 9)
	late.Err = scheduling.ErrJobPanicked
	observe(s,
		event(scheduling.EventJobPanicked, "", "a", 0), // the trigger adapter's safety net
		event(scheduling.EventJobSkipped, "", "a", 0),  // an overlap is not a run
		started("", "a", 0),                            // no RunID, no run
		event(scheduling.EventSchedulerStarted, "", "", 0),
		finished("never-started", "a", "?", 1),
		started("x", "a", 1),
		finished("x", "a", "kept", 2),
		late, // observing the end panicked, so the service reported a second one
		started("x", "other", 3),
	)
	page, err := s.Runs(context.Background(), 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(page.Items); !slices.Equal(got, []string{"x"}) {
		t.Fatalf("runs = %v", got)
	}
	if r := page.Items[0]; r.State != RunFinished || r.Stdout != "kept" || r.Job != "a" {
		t.Fatalf("run = %+v", r)
	}
	if strings.Contains(fmt.Sprintf("%+v", page), "hush") {
		t.Fatal("the job env reached the history")
	}
}

func TestStreamsAreBoundedAndValidUTF8(t *testing.T) {
	cases := map[string]struct {
		in        string
		flagged   bool // what the runner reported
		wantLen   int
		wantTrunc bool
	}{
		"exactly the limit":        {in: strings.Repeat("a", MaxStreamBytes), wantLen: MaxStreamBytes},
		"one byte over":            {in: strings.Repeat("a", MaxStreamBytes+1), wantLen: MaxStreamBytes, wantTrunc: true},
		"cut by the runner":        {in: "short", flagged: true, wantLen: 5, wantTrunc: true},
		"rune across the limit":    {in: strings.Repeat("a", MaxStreamBytes-1) + "é", wantLen: MaxStreamBytes - 1, wantTrunc: true},
		"invalid bytes":            {in: "a\xff\xfeb\xc3", wantLen: len("a�b�")},
		"replacement grows beyond": {in: strings.Repeat("a\xff", MaxStreamBytes/2), wantLen: MaxStreamBytes, wantTrunc: true},
	}
	for name, c := range cases {
		s := NewStore()
		e := finished("x", "a", c.in, 1)
		e.Result.Stderr, e.Result.StderrTruncated = c.in, c.flagged
		e.Result.StdoutTruncated = c.flagged
		observe(s, started("x", "a", 0), e)
		r := mustRun(t, s, "x")
		for stream, got := range map[string]string{"stdout": r.Stdout, "stderr": r.Stderr} {
			if len(got) != c.wantLen || !utf8.ValidString(got) {
				t.Errorf("%s %s: len %d, valid %v", name, stream, len(got), utf8.ValidString(got))
			}
		}
		if r.StdoutTruncated != c.wantTrunc || r.StderrTruncated != c.wantTrunc {
			t.Errorf("%s: truncated = %v/%v", name, r.StdoutTruncated, r.StderrTruncated)
		}
	}
}

func TestReasonIsBounded(t *testing.T) {
	s := NewStore()
	e := event(scheduling.EventJobPanicked, "x", "a", 1)
	e.Err = errors.New(strings.Repeat("r", 100_000))
	observe(s, started("x", "a", 0), e)
	if got := len(mustRun(t, s, "x").Reason); got != maxReasonBytes {
		t.Fatalf("reason = %d bytes", got)
	}
}

func TestTheOldestEndLeavesAndRunningRunsStay(t *testing.T) {
	s := NewStore()
	observe(s, started("long", "slow", 0), started("first", "a", 1), started("second", "a", 2))
	observe(s, finished("second", "a", "", 3), finished("first", "a", "", 4)) // end order, not start order
	for i := range MaxEndedRuns - 1 {
		id := fmt.Sprint("n", i)
		observe(s, started(id, "a", 5), finished(id, "a", "", 6))
	}
	if _, err := s.Run(context.Background(), "second"); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("the 101st end must expel the oldest end: %v", err)
	}
	mustRun(t, s, "first")
	if r := mustRun(t, s, "long"); r.State != RunRunning {
		t.Fatalf("long = %+v", r)
	}
	observe(s, finished("long", "slow", "", 7))
	mustRun(t, s, "long") // newest end, although the oldest start
	if _, err := s.Run(context.Background(), "first"); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("first: %v", err)
	}
	if len(s.runs) != MaxEndedRuns || len(s.ended) != MaxEndedRuns {
		t.Fatalf("kept %d runs, %d ends", len(s.runs), len(s.ended))
	}
}

// numbered returns a store with n running runs, x1 started first.
func numbered(n int) *Store {
	s := NewStore()
	for i := 1; i <= n; i++ {
		observe(s, started(fmt.Sprint("x", i), "a", i))
	}
	return s
}

func TestRunPages(t *testing.T) {
	ctx := context.Background()
	s := numbered(120)
	for limit, want := range map[int]int{0: DefaultPageSize, -1: DefaultPageSize, 7: 7, 100: 100, 5000: MaxPageSize} {
		p, err := s.Runs(ctx, limit, "")
		if err != nil || len(p.Items) != want || p.Next == "" || p.Items[0].ID != "x120" {
			t.Fatalf("limit %d: %d items, next %q, %v", limit, len(p.Items), p.Next, err)
		}
	}

	var seen []string
	next := ""
	for {
		p, err := s.Runs(ctx, 40, next)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ids(p.Items)...)
		observe(s, started(fmt.Sprint("late", len(seen)), "a", 999)) // a new start does not shift older pages
		if next = p.Next; next == "" {
			break
		}
	}
	if len(seen) != 120 || seen[0] != "x120" || seen[119] != "x1" || len(slices.Compact(slices.Sorted(slices.Values(seen)))) != 120 {
		t.Fatalf("paged %d: first %s last %s", len(seen), seen[0], seen[len(seen)-1])
	}

	if p, err := NewStore().Runs(ctx, 0, ""); err != nil || len(p.Items) != 0 || p.Next != "" {
		t.Fatalf("empty = %+v %v", p, err)
	}
}

func TestRunCursorExpiryAndValidity(t *testing.T) {
	ctx := context.Background()
	s := numbered(3)
	p, err := s.Runs(ctx, 1, "")
	if err != nil {
		t.Fatal(err)
	}
	cursor := p.Next // points at x3

	for name, bad := range map[string]string{
		"garbage": "nope", "other list": "l." + s.cursors.session + ".1", "zero": s.cursors.encode(0),
		"never issued": s.cursors.encode(99), "not a number": "r." + s.cursors.session + ".x", "short session": "r.abc.1",
	} {
		if _, err := s.Runs(ctx, 1, bad); !errors.Is(err, ErrInvalidCursor) {
			t.Errorf("%s: %v", name, err)
		}
	}

	restarted := numbered(3)
	if _, err := restarted.Runs(ctx, 1, cursor); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("cursor from before a restart: %v", err)
	}
	if _, err := restarted.Run(ctx, "x9"); !errors.Is(err, ErrRunNotFound) {
		t.Fatalf("unknown run: %v", err)
	}
	if p, err := NewStore().Runs(ctx, 0, ""); err != nil || len(p.Items) != 0 {
		t.Fatalf("a new store must start empty: %+v %v", p, err)
	}

	observe(s, finished("x3", "a", "", 4))
	for i := range MaxEndedRuns {
		id := fmt.Sprint("n", i)
		observe(s, started(id, "a", 5), finished(id, "a", "", 6))
	}
	if _, err := s.Runs(ctx, 1, cursor); !errors.Is(err, ErrCursorExpired) {
		t.Fatalf("expired cursor: %v", err)
	}
}

func TestConcurrentObserveAndQueries(t *testing.T) {
	ctx := context.Background()
	s := NewStore()
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			job := fmt.Sprint("job", w)
			for i := range 60 {
				id := fmt.Sprint(job, "-", i)
				for _, e := range []scheduling.Event{started(id, job, i), event(scheduling.EventJobSkipped, "", job, i), finished(id, job, id, i)} {
					s.Observe(ctx, e)
				}
				p, err := s.Runs(ctx, 10, "")
				if err != nil {
					t.Error(err)
					return
				}
				for _, r := range p.Items {
					if r.State == RunFinished && (r.Stdout != r.ID || !strings.HasPrefix(r.ID, r.Job+"-")) {
						t.Errorf("run %s of %s holds %q", r.ID, r.Job, r.Stdout)
					}
				}
			}
		})
	}
	wg.Wait()
	if len(s.runs) != MaxEndedRuns {
		t.Fatalf("kept %d", len(s.runs))
	}
}
