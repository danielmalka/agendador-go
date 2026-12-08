//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/http/server"
	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/jobfile"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
	"github.com/danielmalka/agendador-go/internal/scheduling/trigger"
)

const tickJob = "jobs:\n  - {name: tick, schedule: '@every 1h', type: command, command: echo}\n"

// lockedBuffer lets a test read the log while the program writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func jobsFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "jobs.yml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func loopbackListener(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// freePort returns a loopback port that was free a moment ago.
func freePort(t *testing.T) string {
	t.Helper()
	l := loopbackListener(t)
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func portIsFree(port string) bool {
	l, err := net.Listen("tcp4", "127.0.0.1:"+port)
	if err != nil {
		return false
	}
	return l.Close() == nil
}

func TestWebModeServesUntilTheSignal(t *testing.T) {
	cfg, port := jobsFile(t, tickJob), freePort(t)
	ctx, signal := context.WithCancel(context.Background())
	var stdout lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, context.Background(), []string{"-config", cfg, "-web-port", port}, &stdout, io.Discard)
	}()
	waitFor(t, func() bool { return strings.Contains(stdout.String(), "web interface listening") })

	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	res, err := client.Get("http://127.0.0.1:" + port + "/api/v1/scheduler")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil || res.Body.Close() != nil || string(body) != `{"paused":false,"jobs":1,"writable":true}` {
		t.Fatalf("status = %s %v", body, err)
	}

	signal()
	if err := <-done; err != nil {
		t.Fatalf("a normal shutdown must succeed: %v", err)
	}
	if !portIsFree(port) {
		t.Fatal("the port is still open")
	}
	// The job file lock was released.
	w, err := jobfile.OpenWriter(jobfile.NewLoader(trigger.NewValidator()), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWebStartupFailuresHappenBeforeAnyJob(t *testing.T) {
	busy := loopbackListener(t)
	busyPort := strconv.Itoa(busy.Addr().(*net.TCPAddr).Port)
	link := filepath.Join(t.TempDir(), "jobs.yml")
	if err := os.Symlink(jobsFile(t, tickJob), link); err != nil {
		t.Fatal(err)
	}
	free := freePort(t)
	for name, c := range map[string]struct{ config, port, want string }{
		"busy port":       {jobsFile(t, tickJob), busyPort, "web interface: listen tcp4"},
		"not replaceable": {link, free, "-web-port 0"},
		"invalid file":    {jobsFile(t, "jobs:\n  - {name: a, schedule: nope, type: command, command: echo}\n"), free, `job "a"`},
	} {
		var stdout lockedBuffer
		err := run(context.Background(), context.Background(), []string{"-config", c.config, "-web-port", c.port}, &stdout, io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if strings.Contains(stdout.String(), "scheduler started") || strings.Contains(stdout.String(), "listening") {
			t.Errorf("%s: the scheduler started: %s", name, stdout.String())
		}
	}
	if !portIsFree(free) {
		t.Error("a failed start left the port open")
	}
}

// started builds the parts that serve needs over a use case with a fake job file.
func started(t *testing.T, publisher *mock.Publisher, l net.Listener) (scheduling.UseCase, *server.Server, *slog.Logger) {
	t.Helper()
	out := newObservation(io.Discard, slog.LevelInfo)
	job := scheduling.Job{Name: "seed", Schedule: "@daily", Type: scheduling.TypeCommand, Command: "echo"}
	uc := scheduling.NewService(&mock.Loader{Jobs: []scheduling.Job{job}}, &mock.Runner{}, &mock.Scheduler{}, out.observer,
		scheduling.WithPublisher(publisher))
	if err := uc.Start(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	web := server.New(server.Config{
		Host: l.Addr().String(), Scheduler: uc, Jobs: jobfile.NewLoader(trigger.NewValidator()),
		Runs: out.runs, Log: out.log, Logger: out.logger,
	})
	return uc, web, out.logger
}

type brokenListener struct{ net.Listener }

func (brokenListener) Accept() (net.Conn, error) { return nil, errors.New("accept broke") }

func TestFatalHTTPErrorShutsEverythingDown(t *testing.T) {
	l := brokenListener{loopbackListener(t)}
	uc, web, logger := started(t, &mock.Publisher{}, l)
	err := serve(context.Background(), context.Background(), uc, web, l, logger, time.Second)
	if err == nil || !strings.Contains(err.Error(), "web interface failed: accept broke") {
		t.Fatalf("err = %v", err)
	}
	if uc.State(context.Background()) != scheduling.StateStopping {
		t.Fatal("the scheduler kept running")
	}
}

func TestUncertainPublicationShutsDownWithAnError(t *testing.T) {
	l := loopbackListener(t)
	uc, web, logger := started(t, &mock.Publisher{CommitErr: scheduling.ErrCommitUncertain}, l)
	done := make(chan error, 1)
	go func() {
		done <- serve(context.Background(), context.Background(), uc, web, l, logger, 5*time.Second)
	}()

	address := "http://" + l.Addr().String()
	r, err := http.NewRequest(http.MethodPost, address+"/api/v1/jobs",
		strings.NewReader(`{"name":"n","schedule":"@daily","type":"command","command":"echo"}`))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", address)
	r.Header.Set("X-Local-Request", "1")
	r.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(r)
	if err != nil {
		t.Fatalf("the caller must receive the answer before the shutdown: %v", err)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil || res.Body.Close() != nil || res.StatusCode != 503 || !strings.Contains(string(body), "commit_uncertain") {
		t.Fatalf("%d %s %v", res.StatusCode, body, err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errDegraded) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not shut down")
	}
}

// stopOrder records the state of the service at the moment Stop is asked for.
type stopOrder struct {
	scheduling.UseCase
	stateAtStop scheduling.State
}

func (o *stopOrder) Stop(ctx context.Context) error {
	o.stateAtStop = o.State(ctx)
	return o.UseCase.Stop(ctx)
}

// Admission is closed before anything else shuts down, not whenever the stopping goroutine gets to it.
func TestSignalClosesAdmissionBeforeTheShutdownStarts(t *testing.T) {
	l := loopbackListener(t)
	uc, web, logger := started(t, &mock.Publisher{}, l)
	order := &stopOrder{UseCase: uc}
	signaled, signal := context.WithCancel(context.Background())
	signal()
	if err := serve(signaled, context.Background(), order, web, l, logger, time.Second); err != nil {
		t.Fatal(err)
	}
	if order.stateAtStop != scheduling.StateStopping {
		t.Fatalf("state when Stop started = %s", order.stateAtStop)
	}
}
