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
// and the port is opened before the first job can fire.
func runWeb(ctx, forceCtx context.Context, cfg config.Config, stdout io.Writer) (err error) {
	loader := jobfile.NewLoader(trigger.NewValidator())
	writer, err := jobfile.OpenWriter(loader, cfg.JobsPath)
	if err != nil {
		return fmt.Errorf("the web interface needs a job file it can replace (-web-port 0 runs without it): %w", err)
	}
	defer func() { err = errors.Join(err, writer.Close()) }()

	listener, err := net.Listen("tcp4", net.JoinHostPort(loopback, strconv.Itoa(cfg.WebPort)))
	if err != nil {
		return fmt.Errorf("web interface: %w", err)
	}
	defer listener.Close() // Serve closes it too; this covers a failed start

	out := newObservation(stdout, cfg.LogLevel)
	uc := newService(writer, out.observer, scheduling.WithPublisher(writer))
	if err := uc.Start(ctx, cfg.JobsPath); err != nil {
		return err
	}
	web := server.New(server.Config{
		Host: listener.Addr().String(), Scheduler: uc, Jobs: loader, Runs: out.runs, Log: out.log, Logger: out.logger,
	})
	return serve(ctx, forceCtx, uc, web, listener, out.logger, cfg.ShutdownTimeout)
}

// serve answers on l until the first signal, a fatal HTTP error or an uncertain publication. It then
// closes admission and shuts the scheduler and the web interface down together, under one deadline that
// a second signal (forceCtx) cuts short.
func serve(ctx, forceCtx context.Context, uc scheduling.UseCase, web *server.Server, l net.Listener, logger *slog.Logger, timeout time.Duration) error {
	served := make(chan error, 1)
	go func() { served <- web.Serve(l) }()
	logger.Info("web interface listening", "url", "http://"+l.Addr().String())

	var err error
	select {
	case <-ctx.Done():
	case <-uc.Degraded():
	case failure := <-served:
		err = fmt.Errorf("web interface failed: %w", failure)
	}

	uc.CloseAdmission() // first: from here on no run starts and no change is applied
	logger.Info("shutting down")
	stopCtx, cancel := context.WithTimeout(forceCtx, timeout)
	defer cancel()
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
