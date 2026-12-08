//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/history"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
	"github.com/danielmalka/agendador-go/internal/scheduling/process"
)

func shell(name, script string) scheduling.Job {
	return scheduling.Job{Name: name, Schedule: "@daily", Type: scheduling.TypeCommand, Command: "sh", Args: []string{"-c", script},
		Env: map[string]string{"SECRET_TOKEN": "hush-" + name}}
}

// wired starts the real service and runner over the program's observation; the test fires the triggers.
// The job "boom" panics inside the runner.
func wired(t *testing.T, stdout io.Writer, jj ...scheduling.Job) (observation, map[string]func(context.Context)) {
	t.Helper()
	running := process.NewRunner(process.DefaultMaxOutput)
	runner := &mock.Runner{Fn: func(ctx context.Context, j scheduling.Job) (scheduling.Result, error) {
		if j.Name == "boom" {
			panic("kaboom")
		}
		return running.Run(ctx, j)
	}}
	sched := &mock.Scheduler{}
	out := newObservation(stdout, slog.LevelInfo)
	uc := scheduling.NewService(&mock.Loader{Jobs: jj}, runner, sched, out.observer)
	if err := uc.Start(context.Background(), "unused"); err != nil {
		t.Fatal(err)
	}
	return out, sched.Fns
}

// runsByJob returns the history keyed by job name, for tests where each job ran once.
func runsByJob(t *testing.T, out observation) map[string]history.Run {
	t.Helper()
	p, err := out.runs.Runs(context.Background(), 0, "")
	if err != nil {
		t.Fatal(err)
	}
	byJob := map[string]history.Run{}
	for _, r := range p.Items {
		got, err := out.runs.Run(context.Background(), r.ID)
		if err != nil || got != r {
			t.Fatalf("by ID = %+v, %v", got, err)
		}
		byJob[r.Job] = r
	}
	return byJob
}

func TestHistoryOfRealRuns(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	var stdout bytes.Buffer
	slow := shell("slow", "echo before-timeout; exec sleep 10")
	slow.Timeout = 200 * time.Millisecond
	out, fire := wired(t, &stdout,
		shell("long", "echo long-1; while [ ! -e "+release+" ]; do sleep 0.01; done; echo long-2; echo long-err >&2"),
		shell("short", "echo short-out"),
		shell("bad", "echo bad-out; echo bad-err >&2; exit 3"),
		slow,
		shell("boom", "true"),
	)

	done := make(chan struct{})
	go func() {
		defer close(done)
		fire["long"](context.Background())
	}()
	waitFor(t, func() bool { return runsByJob(t, out)["long"].State == history.RunRunning })
	for _, name := range []string{"short", "bad", "slow", "boom"} { // all inside the run of "long"
		fire[name](context.Background())
	}
	fire["long"](context.Background()) // an overlap, not a run
	if got := runsByJob(t, out)["long"]; got.State != history.RunRunning || got.Stdout != "" {
		t.Fatalf("long while running = %+v", got)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	<-done

	byJob := runsByJob(t, out)
	if len(byJob) != 5 {
		t.Fatalf("runs = %v", byJob)
	}
	for _, want := range []struct {
		job            string
		state          history.RunState
		stdout, stderr string
		exit           int
		hasExit        bool
		reason         string
	}{
		{job: "long", state: history.RunFinished, stdout: "long-1\nlong-2\n", stderr: "long-err\n", hasExit: true},
		{job: "short", state: history.RunFinished, stdout: "short-out\n", hasExit: true},
		{job: "bad", state: history.RunFailed, stdout: "bad-out\n", stderr: "bad-err\n", exit: 3, hasExit: true, reason: "exit status 3"},
		{job: "slow", state: history.RunFailed, stdout: "before-timeout\n", exit: -1, hasExit: true, reason: "deadline exceeded"},
		{job: "boom", state: history.RunPanicked, reason: "kaboom"},
	} {
		got := byJob[want.job]
		if got.State != want.state || got.Stdout != want.stdout || got.Stderr != want.stderr || got.ExitCode != want.exit ||
			got.HasExitCode != want.hasExit || !strings.Contains(got.Reason, want.reason) || (want.reason == "") != (got.Reason == "") ||
			got.EndedAt.Before(got.StartedAt) || got.StartedAt.Location() != time.UTC {
			t.Errorf("%s = %+v", want.job, got)
		}
	}

	if log := stdout.String(); strings.Contains(log, "short-out") || !strings.Contains(log, "job skipped") {
		t.Fatalf("stdout log changed: %s", log)
	}
	kept := serviceMessages(t, out)
	if want := writtenMessages(stdout.String()); !slices.Equal(kept, want) {
		t.Fatalf("service log differs from stdout:\n%v\n%v", kept, want)
	}
	p, err := out.log.Entries(context.Background(), 100, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range p.Items {
		if strings.Contains(e.Message+e.Attrs, "hush-") {
			t.Fatalf("env reached the service log: %+v", e)
		}
	}

	restarted := newObservation(io.Discard, slog.LevelInfo)
	if len(runsByJob(t, restarted)) != 0 || len(serviceMessages(t, restarted)) != 0 {
		t.Fatal("a restart must start with an empty history")
	}
}

// panicOn is a log destination that fails on one message.
type panicOn string

func (p panicOn) Write(b []byte) (int, error) {
	if strings.Contains(string(b), string(p)) {
		panic("log destination broke")
	}
	return len(b), nil
}

// The history records an end before it is logged, so a logging panic cannot replace the result.
func TestLoggingPanicKeepsTheRecordedResult(t *testing.T) {
	out, fire := wired(t, panicOn("job finished"), shell("a", "echo kept"))
	fire["a"](context.Background())
	if got := runsByJob(t, out)["a"]; got.State != history.RunFinished || got.Stdout != "kept\n" {
		t.Fatalf("run = %+v", got)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
	}
}

// serviceMessages returns the kept log messages, oldest first.
func serviceMessages(t *testing.T, out observation) []string {
	t.Helper()
	p, err := out.log.Entries(context.Background(), 100, "")
	if err != nil {
		t.Fatal(err)
	}
	var mm []string
	for _, e := range slices.Backward(p.Items) {
		mm = append(mm, e.Message)
	}
	return mm
}

// writtenMessages extracts the msg of each line of the text log.
func writtenMessages(log string) []string {
	var mm []string
	for line := range strings.Lines(log) {
		_, rest, _ := strings.Cut(strings.TrimSpace(line), " msg=")
		if quoted, ok := strings.CutPrefix(rest, `"`); ok {
			rest, _, _ = strings.Cut(quoted, `"`)
		} else {
			rest, _, _ = strings.Cut(rest, " ")
		}
		mm = append(mm, rest)
	}
	return mm
}
