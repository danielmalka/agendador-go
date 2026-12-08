//go:build integration && (linux || darwin)

package integration_suite

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/jobfile"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
	"github.com/danielmalka/agendador-go/internal/scheduling/process"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

// startPublishing runs the real adapters with publishing enabled over the job file at path.
func startPublishing(t *testing.T, path string) (scheduling.UseCase, *jobfile.Loader, *mock.Observer, func()) {
	t.Helper()
	loader := jobfile.NewLoader(trigger.NewValidator())
	writer, err := jobfile.OpenWriter(loader, path)
	if err != nil {
		t.Fatal(err)
	}
	obs := &mock.Observer{}
	uc := scheduling.NewService(writer, process.NewRunner(process.DefaultMaxOutput), trigger.NewScheduler(obs), obs, scheduling.WithPublisher(writer))
	if err := uc.Start(context.Background(), path); err != nil {
		t.Fatal(err)
	}
	return uc, loader, obs, func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := uc.Stop(stopCtx); err != nil {
			t.Error(err)
		}
		if err := writer.Close(); err != nil {
			t.Error(err)
		}
	}
}

func count(obs *mock.Observer, kind scheduling.EventKind, job string) (n int) {
	for _, e := range obs.Events() {
		if e.Kind == kind && e.Job.Name == job {
			n++
		}
	}
	return n
}

func TestPublicationRunsOnScheduleWaitsOutAPauseAndSurvivesARestart(t *testing.T) {
	requireIntegration(t)
	path := writeConfig(t, "# kept\njobs:\n  - name: seed\n    schedule: \"@daily\"\n    type: command\n    command: echo\n")
	uc, loader, obs, stop := startPublishing(t, path)
	if err := uc.SetPaused(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	job, err := loader.DecodeDefinition(context.Background(), []byte(`{"name":"new","schedule":"@every 1s","type":"command","command":"echo","args":["published-ok"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if created, err := uc.Publish(context.Background(), job); !created || err != nil {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	time.Sleep(2500 * time.Millisecond) // at least two triggers fall inside the pause
	if n := count(obs, scheduling.EventJobStarted, "new"); n != 0 {
		t.Fatalf("%d runs while paused", n)
	}
	if err := uc.SetPaused(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if n := count(obs, scheduling.EventJobStarted, "new"); n != 0 {
		t.Fatalf("%d missed triggers replayed on resume", n)
	}
	ev := waitForEvent(t, obs, scheduling.EventJobFinished, 3*time.Second)
	if ev.Job.Name != "new" || strings.TrimSpace(ev.Result.Stdout) != "published-ok" {
		t.Fatalf("unexpected run: %+v", ev)
	}
	stop()

	uc, _, obs, stop = startPublishing(t, path)
	defer stop()
	if count(obs, scheduling.EventJobRegistered, "new") != 1 || count(obs, scheduling.EventJobRegistered, "seed") != 1 {
		t.Fatalf("a restart loads each job once: %+v", obs.Events())
	}
	if created, err := uc.Publish(context.Background(), job); created || err != nil {
		t.Fatalf("repeating after a restart: created = %v, err = %v", created, err)
	}
}
