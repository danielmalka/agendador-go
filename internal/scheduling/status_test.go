package scheduling_test

import (
	"context"
	"errors"
	"testing"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
)

func TestStatusReportsJobsAndTheLastKnownWritability(t *testing.T) {
	ctx := context.Background()
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	expect := func(step string, want scheduling.Status) {
		t.Helper()
		if got := h.uc.Status(ctx); got != want {
			t.Fatalf("%s: status = %+v, want %+v", step, got, want)
		}
	}
	expect("start", scheduling.Status{State: scheduling.StateActive, Jobs: 1, Writable: true})

	publisher.VerifyErr = scheduling.ErrConfigChanged
	_, _ = h.publish(newJob("a"))
	expect("manual edit", scheduling.Status{State: scheduling.StateActive, Jobs: 1})

	publisher.VerifyErr = nil
	if _, err := h.publish(scheduling.Job{Name: "seed", Schedule: "@hourly", Type: scheduling.TypeCommand, Command: "echo"}); !errors.Is(err, scheduling.ErrNameConflict) {
		t.Fatal(err)
	}
	expect("the file verified again", scheduling.Status{State: scheduling.StateActive, Jobs: 1, Writable: true})

	publisher.StageErr = scheduling.ErrWriteFailed
	_, _ = h.publish(newJob("a"))
	expect("write failure", scheduling.Status{State: scheduling.StateActive, Jobs: 1})

	publisher.StageErr = nil
	if _, err := h.publish(newJob("a")); err != nil {
		t.Fatal(err)
	}
	if err := h.uc.SetPaused(ctx, true); err != nil {
		t.Fatal(err)
	}
	expect("published and paused", scheduling.Status{State: scheduling.StatePaused, Jobs: 2, Writable: true})

	if err := h.uc.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	expect("stopping", scheduling.Status{State: scheduling.StateStopping, Jobs: 2})
}

func TestStatusIsNotWritableWithoutAPublisher(t *testing.T) {
	uc := scheduling.NewService(&mock.Loader{}, &mock.Runner{}, &mock.Scheduler{}, nil)
	if uc.Status(context.Background()).Writable {
		t.Fatal("read-only service reported writable")
	}
}

func TestValidationErrorsNameTheirField(t *testing.T) {
	valid := newJob("a")
	for want, change := range map[string]func(*scheduling.Job){
		"name":        func(j *scheduling.Job) { j.Name = " a" },
		"schedule":    func(j *scheduling.Job) { j.Schedule = "" },
		"type":        func(j *scheduling.Job) { j.Type = "shell" },
		"command":     func(j *scheduling.Job) { j.Command = "a\nb" },
		"args":        func(j *scheduling.Job) { j.Args = []string{"\x00"} },
		"interpreter": func(j *scheduling.Job) { j.Interpreter = "\t" },
		"workdir":     func(j *scheduling.Job) { j.WorkDir = "\x01" },
		"timeout":     func(j *scheduling.Job) { j.Timeout = -1 },
		"env":         func(j *scheduling.Job) { j.Env = map[string]string{"A=B": ""} },
	} {
		j := valid
		change(&j)
		if got := scheduling.FieldOf(j.ValidateNew()); got != want {
			t.Errorf("field = %q, want %q", got, want)
		}
	}
	j := valid
	j.Env = map[string]string{"A": "\x00"}
	if got := scheduling.FieldOf(j.ValidateNew()); got != "env" {
		t.Errorf("env value: field = %q", got)
	}
	if got := scheduling.FieldOf(scheduling.ErrNameConflict); got != "" {
		t.Errorf("unrelated error has field %q", got)
	}
}

func TestNothingChangesAfterAdmissionIsClosed(t *testing.T) {
	publisher := &mock.Publisher{}
	h := publishingService(t, publisher)
	h.uc.CloseAdmission()
	h.fire("seed")
	if _, err := h.publish(newJob("late")); !errors.Is(err, scheduling.ErrStopping) {
		t.Fatalf("publish: %v", err)
	}
	if err := h.uc.SetPaused(context.Background(), true); !errors.Is(err, scheduling.ErrStopping) {
		t.Fatalf("pause: %v", err)
	}
	if len(h.runner.Ran()) != 0 || len(publisher.Staged) != 0 {
		t.Fatalf("ran %v, staged %v", h.runner.Ran(), publisher.Staged)
	}
}
