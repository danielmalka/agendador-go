// Command scheduler runs the jobs defined in a YAML file on their cron schedules.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"unicode/utf8"

	"github.com/danielmalka/agendador-go/config"
	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/history"
	"github.com/danielmalka/agendador-go/internal/scheduling/jobfile"
	"github.com/danielmalka/agendador-go/internal/scheduling/process"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	forceCtx, forceCancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	go escalate(sigs, cancel, forceCancel)

	err := run(ctx, forceCtx, os.Args[1:], os.Stdout, os.Stderr)
	cancel()
	forceCancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// escalate turns the first signal into a graceful shutdown and the second into
// a forced one. Jobs run in their own process groups and do not receive the
// terminal's Ctrl+C, so the second signal must kill them via forceCancel
// instead of letting the process die and orphan them.
func escalate(sigs <-chan os.Signal, graceful, force context.CancelFunc) {
	<-sigs
	graceful()
	<-sigs
	force()
}

// run is the composition root: it wires adapters into the use case.
func run(ctx, forceCtx context.Context, args []string, stdout, stderr io.Writer) error {
	cfg, err := config.Load(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil // usage was already printed
		}
		return err
	}

	if cfg.WebPort != 0 {
		return runWeb(ctx, forceCtx, cfg, stdout)
	}
	return runHeadless(ctx, forceCtx, cfg, stdout)
}

// runHeadless runs the scheduler alone (-web-port 0): the job file is only read and no history is kept.
func runHeadless(ctx, forceCtx context.Context, cfg config.Config, stdout io.Writer) error {
	logger := slog.New(slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))
	obs := newLogObserver(logger)
	uc := newService(jobfile.NewLoader(trigger.NewValidator()), obs)
	if err := uc.Start(ctx, cfg.JobsPath); err != nil {
		return err
	}
	<-ctx.Done()

	logger.Info("shutting down")
	stopCtx, cancel := context.WithTimeout(forceCtx, cfg.ShutdownTimeout)
	defer cancel()
	return uc.Stop(stopCtx)
}

func newService(loader scheduling.JobLoader, obs scheduling.Observer, opts ...scheduling.Option) scheduling.UseCase {
	return scheduling.NewService(loader, process.NewRunner(process.DefaultMaxOutput), trigger.NewScheduler(obs), obs, opts...)
}

// observation is where events and log lines go with the web interface on: the log on stdout, and an
// in-memory history of both for the API to serve.
type observation struct {
	logger   *slog.Logger
	observer scheduling.Observer
	runs     *history.Store
	log      *history.Log
}

func newObservation(stdout io.Writer, level slog.Level) observation {
	runs, serviceLog := history.NewStore(), history.NewLog()
	written := slog.NewTextHandler(stdout, &slog.HandlerOptions{Level: level})
	logger := slog.New(slog.NewMultiHandler(written, serviceLog.Handler(level)))
	logged := newLogObserver(logger)
	observer := scheduling.ObserverFunc(func(ctx context.Context, e scheduling.Event) {
		runs.Observe(ctx, e) // first: a failure while logging must not lose the result
		logged.Observe(ctx, e)
	})
	return observation{logger: logger, observer: observer, runs: runs, log: serviceLog}
}

func newLogObserver(logger *slog.Logger) scheduling.Observer {
	return scheduling.ObserverFunc(func(_ context.Context, e scheduling.Event) {
		switch e.Kind {
		case scheduling.EventJobRegistered:
			logger.Info("job registered", "job", e.Job.Name, "schedule", e.Job.Schedule)
		case scheduling.EventSchedulerStarted:
			logger.Info("scheduler started", "jobs", e.JobCount)
		case scheduling.EventJobStarted:
			logger.Info("job started", "job", e.Job.Name)
		case scheduling.EventJobFinished:
			logger.Debug("job output", "job", e.Job.Name, "stdout", truncateForLog(e.Result.Stdout), "stderr", truncateForLog(e.Result.Stderr))
			logger.Info("job finished", "job", e.Job.Name, "exit_code", e.Result.ExitCode, "duration", e.Result.Duration)
		case scheduling.EventJobFailed:
			logger.Debug("job output", "job", e.Job.Name, "stdout", truncateForLog(e.Result.Stdout))
			logger.Error("job failed", "job", e.Job.Name, "exit_code", e.Result.ExitCode, "duration", e.Result.Duration, "error", e.Err, "stderr", truncateForLog(e.Result.Stderr))
		case scheduling.EventJobSkipped:
			logger.Warn("job skipped: previous run still in progress", "job", e.Job.Name)
		case scheduling.EventJobPanicked:
			logger.Error("job panicked", "job", e.Job.Name, "panic", e.Err)
		case scheduling.EventSchedulerDegraded:
			logger.Error("scheduler degraded: the job file may have changed without the schedule", "job", e.Job.Name, "error", e.Err)
		}
	})
}

const (
	maxLoggedOutput = 4 * 1024
	truncatedMark   = "...(truncated)"
)

// truncateForLog caps s at maxLoggedOutput bytes (on a rune boundary) and marks the cut.
func truncateForLog(s string) string {
	if len(s) <= maxLoggedOutput {
		return s
	}
	n := maxLoggedOutput
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + truncatedMark
}
