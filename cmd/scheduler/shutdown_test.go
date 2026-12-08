//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling"
	"github.com/danielmalka/agendador-go/internal/scheduling/mock"
)

// neverDrains is a use case whose running jobs do not end by themselves.
type neverDrains struct{ scheduling.UseCase }

func (n neverDrains) Stop(ctx context.Context) error {
	n.CloseAdmission()
	<-ctx.Done()
	return ctx.Err()
}

func port(l net.Listener) string { return strconv.Itoa(l.Addr().(*net.TCPAddr).Port) }

func askShutdown(t *testing.T, l net.Listener) {
	t.Helper()
	if status, body := agent(t, port(l), http.MethodPost, "/shutdown", ""); status != http.StatusAccepted || body != `{"stopping":true}` {
		t.Fatalf("shutdown: %d %s", status, body)
	}
}

func TestShutdownAskedThroughTheAPIEndsServeCleanly(t *testing.T) {
	l := loopbackListener(t)
	uc, web, logger := started(t, &mock.Publisher{}, l)
	done := make(chan error, 1)
	go func() {
		done <- serve(context.Background(), context.Background(), uc, web, l, logger, 5*time.Second)
	}()
	askShutdown(t, l)
	select {
	case err := <-done:
		if err != nil || uc.State(context.Background()) != scheduling.StateStopping || !portIsFree(port(l)) {
			t.Fatalf("err = %v, state = %s", err, uc.State(context.Background()))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not shut down")
	}
}

// ctx is what the first signal cancels: after a shutdown through the API it is the second order.
func TestFirstSignalAfterAnAPIShutdownCutsTheWait(t *testing.T) {
	l := loopbackListener(t)
	uc, web, logger := started(t, &mock.Publisher{}, l)
	ctx, signal := context.WithCancel(context.Background())
	defer signal()
	done := make(chan error, 1)
	go func() { done <- serve(ctx, context.Background(), neverDrains{uc}, web, l, logger, time.Hour) }()
	askShutdown(t, l)
	select {
	case err := <-done:
		t.Fatalf("did not wait for the jobs: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	signal()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signal did not cut the wait")
	}
}

// When both are already there, the signal stays the first order. The choice between two ready channels
// is random, hence the repetitions.
func TestSignalAlreadyThereIsNotTurnedIntoTheSecondOrder(t *testing.T) {
	for range 20 {
		l := loopbackListener(t)
		uc, web, logger := started(t, &mock.Publisher{}, l)
		early := loopbackListener(t) // asks before serve runs, under the host the server expects
		go func() { _ = web.Serve(early) }()
		r, err := http.NewRequest(http.MethodPost, "http://"+early.Addr().String()+"/api/v1/shutdown", strings.NewReader(""))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = l.Addr().String()
		r.Header.Set("Origin", "http://"+r.Host)
		r.Header.Set("X-Local-Request", "1")
		r.Header.Set("Content-Type", "application/json")
		res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(r)
		if err != nil || res.StatusCode != http.StatusAccepted {
			t.Fatalf("%v %v", res, err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		select {
		case <-web.ShutdownRequested():
		case <-time.After(5 * time.Second): // fail here instead of hanging
			t.Fatal("the request was never signaled")
		}

		signaled, signal := context.WithCancel(context.Background())
		signal()
		err = serve(signaled, context.Background(), neverDrains{uc}, web, l, logger, 20*time.Millisecond)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want the deadline, not a cut", err)
		}
	}
}
