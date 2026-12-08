// Package server is the local HTTP API (/api/v1) of the scheduler, used by the web screen and by local
// agents alike. Whoever can call it can create jobs, that is, run commands as the service: it answers
// only to its own loopback address, and changes need the headers a foreign web page cannot send.
package server

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/history"
)

const (
	maxBodyBytes      = 64 * 1024
	maxHeaderBytes    = 16 * 1024
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 60 * time.Second
	// mutationTimeout bounds a change until the job file starts being replaced.
	mutationTimeout = 15 * time.Second
	// mutationDrain is how long Shutdown lets cut changes clean up after their connections are closed.
	mutationDrain = 2 * time.Second
)

// JobDecoder reads a job definition sent by a caller.
type JobDecoder interface {
	DecodeDefinition(ctx context.Context, data []byte) (scheduling.Job, error)
}

// RunHistory answers queries about runs.
type RunHistory interface {
	Runs(ctx context.Context, limit int, before string) (history.RunPage, error)
	Run(ctx context.Context, id string) (history.Run, error)
}

// LogHistory answers queries about the service log.
type LogHistory interface {
	Entries(ctx context.Context, limit int, before string) (history.LogPage, error)
}

// Config holds what the API serves. All fields are required.
type Config struct {
	Host      string // the listening address, "127.0.0.1:port"
	Scheduler scheduling.UseCase
	Jobs      JobDecoder
	Runs      RunHistory
	Log       LogHistory
	Logger    *slog.Logger
}

// Server serves the API.
type Server struct {
	cfg  Config
	http *http.Server

	mu      sync.Mutex // guards closing and the Add of changes
	closing bool
	changes sync.WaitGroup // changes being handled

	shutdownRequested <-chan struct{}
	askShutdown       func() // closes shutdownRequested, once
}

// New builds a Server.
func New(cfg Config) *Server {
	requested := make(chan struct{})
	s := &Server{cfg: cfg, shutdownRequested: requested, askShutdown: sync.OnceFunc(func() { close(requested) })}
	s.http = &http.Server{
		Handler:           s.guard(s.routes()),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(cfg.Logger.Handler(), slog.LevelWarn),
		// Otherwise net/http answers "OPTIONS *" itself, without the Host check.
		DisableGeneralOptionsHandler: true,
	}
	return s
}

func (s *Server) routes() *http.ServeMux {
	mux := http.NewServeMux()
	route := func(method, path string, h http.HandlerFunc) {
		mux.HandleFunc(method+" "+path, h)
		// The same path with any other method, preflights included.
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Allow", method)
			writeProblem(w, problemMethodNotAllowed)
		})
	}
	route(http.MethodPost, "/api/v1/jobs", s.change(s.createJob))
	route(http.MethodGet, "/api/v1/scheduler", s.schedulerStatus)
	route(http.MethodPut, "/api/v1/scheduler/pause", s.change(s.setPause))
	route(http.MethodPost, "/api/v1/shutdown", s.change(s.requestShutdown))
	route(http.MethodGet, "/api/v1/logs", s.listLog)
	route(http.MethodGet, "/api/v1/runs", s.listRuns)
	route(http.MethodGet, "/api/v1/runs/{id}", s.showRun)
	// The embedded screen answers "/" and its assets; unknown paths keep the API 404.
	mux.HandleFunc("/", s.screen)
	return mux
}

// Serve answers requests on l until Shutdown, when it returns http.ErrServerClosed.
func (s *Server) Serve(l net.Listener) error {
	return s.http.Serve(l)
}

// closeChanges makes every later change answer "stopping". Reads keep working.
func (s *Server) closeChanges() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closing = true
}

// Shutdown stops accepting, waits for the requests in flight until ctx is done and then cuts them.
func (s *Server) Shutdown(ctx context.Context) error {
	s.closeChanges()
	err := s.http.Shutdown(ctx)
	if err == nil {
		return nil
	}
	_ = s.http.Close() // the error that matters is already in err
	drained := make(chan struct{})
	go func() {
		s.changes.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(mutationDrain):
	}
	return fmt.Errorf("closing web connections: %w", err)
}

// beginChange counts a change in, unless the server is closing.
func (s *Server) beginChange() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.changes.Add(1)
	return true
}
