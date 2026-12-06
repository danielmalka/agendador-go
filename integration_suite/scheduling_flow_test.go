//go:build integration

package integration_suite

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/jobfile"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
	"github.com/danielmalka/agendador-go/internal/scheduling/process"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

func requireIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("AGENDADOR_INTEGRATION") == "" {
		t.Skip("set AGENDADOR_INTEGRATION=1 to run integration tests")
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "jobs.yml")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func waitForEvent(t *testing.T, obs *mock.Observer, kind scheduling.EventKind, timeout time.Duration) scheduling.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, e := range obs.Events() {
			if e.Kind == kind {
				return e
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; events=%+v", kind, obs.Events())
	return scheduling.Event{}
}

func TestSchedulingFlowExecutesJobAndStopsGracefully(t *testing.T) {
	requireIntegration(t)

	cfg := writeConfig(t, `
jobs:
  - name: hello
    schedule: "@every 1s"
    type: command
    command: echo
    args: ["integration-ok"]
`)
	obs := &mock.Observer{}
	uc := scheduling.NewService(
		jobfile.NewLoader(trigger.NewValidator()),
		process.NewRunner(process.DefaultMaxOutput),
		trigger.NewScheduler(obs),
		obs,
	)

	if err := uc.Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	ev := waitForEvent(t, obs, scheduling.EventJobFinished, 3*time.Second)
	if ev.Result.ExitCode != 0 || strings.TrimSpace(ev.Result.Stdout) != "integration-ok" {
		t.Fatalf("unexpected finished event: %+v", ev)
	}

	stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := uc.Stop(stopCtx); err != nil {
		t.Fatalf("unexpected stop error: %v", err)
	}
}

func TestSchedulingFlowSkipsOverlapAndKillsOnStopTimeout(t *testing.T) {
	requireIntegration(t)

	cfg := writeConfig(t, `
jobs:
  - name: slow
    schedule: "@every 1s"
    type: command
    command: sleep
    args: ["30"]
`)
	obs := &mock.Observer{}
	uc := scheduling.NewService(
		jobfile.NewLoader(trigger.NewValidator()),
		process.NewRunner(process.DefaultMaxOutput),
		trigger.NewScheduler(obs),
		obs,
	)

	if err := uc.Start(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}

	waitForEvent(t, obs, scheduling.EventJobStarted, 3*time.Second)
	waitForEvent(t, obs, scheduling.EventJobSkipped, 3*time.Second)

	stopCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := uc.Stop(stopCtx); err == nil {
		t.Fatal("expected stop timeout error for still-running job")
	}
}
