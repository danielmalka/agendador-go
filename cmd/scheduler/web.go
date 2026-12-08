package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"time"

	"github.com/danielmalka/agendador-go/config"
	"github.com/danielmalka/agendador-go/internal/http/server"
	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/jobfile"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

// loopback is the only address the web interface listens on.
const loopback = "127.0.0.1"

var errDegraded = errors.New("a publication ended uncertain: check the job file and restart")

// runWeb runs the scheduler and the web interface in one process. The job file is taken for publishing
// and the port is opened before the first job can fire. A file that cannot be replaced does not stop the
// program: everything works except creating jobs (card 401, decided by Malka on 2026-12-07).
func runWeb(ctx, forceCtx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	loader := jobfile.NewLoader(trigger.NewValidator())
	var source scheduling.JobLoader = loader
	var publishing []scheduling.Option
	writer, refusal := jobfile.OpenWriter(loader, cfg.JobsPath)
	if errors.Is(refusal, jobfile.ErrLocked) {
		return refusal
	}
	if refusal == nil {
		defer func() { err = errors.Join(err, writer.Close()) }()
		source, publishing = writer, []scheduling.Option{scheduling.WithPublisher(writer)}
	}

	var lc net.ListenConfig
	// WithoutCancel: binding never depended on ctx, so a canceled ctx must not start failing it.
	listener, err := lc.Listen(context.WithoutCancel(ctx), "tcp4", net.JoinHostPort(loopback, strconv.Itoa(cfg.WebPort)))
	if err != nil {
		return fmt.Errorf("web interface: %w", err)
	}
	defer listener.Close() //nolint:errcheck // Serve closes it too; this covers a failed start; close error is irrelevant

	out := newObservation(stdout, cfg.LogLevel)
	uc := newService(source, out.observer, publishing...)
	if err := uc.Start(ctx, cfg.JobsPath); err != nil {
		return err
	}
	if refusal != nil {
		// The log is served by the API, so the reason carries no path.
		out.logger.Warn("job creation is off: the job file cannot be replaced", "reason", jobfile.PublicReason(refusal))
	}
	web := server.New(server.Config{
		Host: listener.Addr().String(), Scheduler: uc, Jobs: loader, Runs: out.runs, Log: out.log, Logger: out.logger,
	})
	return serve(ctx, forceCtx, uc, web, listener, out.logger, cfg.ShutdownTimeout)
}

// serve answers on l until the first signal, a shutdown asked through the API, a fatal HTTP error or an
// uncertain publication. It then closes admission and shuts the scheduler and the web interface down
// together, under one deadline that a second signal (forceCtx) cuts short.
func serve(ctx, forceCtx context.Context, uc scheduling.UseCase, web *server.Server, l net.Listener, logger *slog.Logger, timeout time.Duration) error {
	served := make(chan error, 1)
	go func() { served <- web.Serve(l) }()
	logger.Info("web interface listening", "url", "http://"+l.Addr().String())

	var err error
	byAPI := false
	select {
	case <-ctx.Done():
	case <-web.ShutdownRequested():
		byAPI = ctx.Err() == nil // a signal that is already here stays the first order, not the second
	case <-uc.Degraded():
	case failure := <-served:
		err = fmt.Errorf("web interface failed: %w", failure)
	}

	uc.CloseAdmission() // first: from here on no run starts and no change is applied
	logger.Info("shutting down")
	stopCtx, cancel := context.WithTimeout(forceCtx, timeout)
	defer cancel()
	if byAPI {
		// The request took the place of the first signal, so the first one to arrive now cuts the wait.
		defer context.AfterFunc(ctx, cancel)()
	}
	stopped := make(chan error, 1)
	go func() { stopped <- uc.Stop(stopCtx) }()
	err = errors.Join(err, web.Shutdown(stopCtx), <-stopped)

	select {
	case <-uc.Degraded(): // it can also happen while shutting down
		return errors.Join(errDegraded, err)
	default:
		return err
	}
}
