package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/danielmalka/agendador-go/internal/scheduling/history"
)

// slowLog is a log history whose answer waits for release; a nil release channel panics instead.
type slowLog struct{ entered, release chan struct{} }

func (l slowLog) Entries(context.Context, int, string) (history.LogPage, error) {
	if l.release == nil {
		panic("broken history")
	}
	close(l.entered)
	<-l.release
	return history.LogPage{}, nil
}

// listening serves a on a real loopback port.
func listening(t *testing.T, log LogHistory) (*Server, string) {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(t)
	cfg := a.cfg
	cfg.Host, cfg.Log = l.Addr().String(), log
	s := New(cfg)
	served := make(chan error, 1)
	go func() { served <- s.Serve(l) }()
	t.Cleanup(func() {
		_ = s.http.Close()
		if err := <-served; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return s, l.Addr().String()
}

func fetch(address, path string) <-chan error {
	done := make(chan error, 1)
	go func() {
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
		res, err := client.Get("http://" + address + path)
		if err == nil {
			_, err = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
		done <- err
	}()
	return done
}

func TestShutdownWaitsForARequestAndForcingCutsIt(t *testing.T) {
	for _, forced := range []bool{false, true} {
		log := slowLog{entered: make(chan struct{}), release: make(chan struct{})}
		s, address := listening(t, log)
		client := fetch(address, "/api/v1/logs")
		<-log.entered

		ctx, cancel := context.WithCancel(context.Background())
		stopped := make(chan error, 1)
		go func() { stopped <- s.Shutdown(ctx) }()
		select {
		case err := <-stopped:
			t.Fatalf("returned with a request in flight: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
		if forced {
			cancel() // the second signal
			if err := <-stopped; !errors.Is(err, context.Canceled) {
				t.Fatalf("forced: %v", err)
			}
			select {
			case err := <-client:
				if err == nil {
					t.Fatal("the slow response was not cut")
				}
			case <-time.After(2 * time.Second): // well before the client's own timeout
				t.Fatal("the connection stayed open")
			}
			close(log.release)
			continue
		}
		close(log.release)
		if err := <-stopped; err != nil {
			t.Fatalf("graceful: %v", err)
		}
		if err := <-client; err != nil {
			t.Fatalf("the response in flight was lost: %v", err)
		}
		cancel()
	}
}

func TestPanicBecomesAnInternalError(t *testing.T) {
	_, address := listening(t, slowLog{})
	res, err := http.Get("http://" + address + "/api/v1/logs")
	if err != nil {
		t.Fatal(err)
	}
	expectProblem(t, "panic", readAnswer(t, res), 500, "internal")
}

// raw sends bytes exactly as written, for what net/http's client would not send.
func raw(t *testing.T, address, request string) string {
	t.Helper()
	conn, err := net.Dial("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestProtocolLevelRequests(t *testing.T) {
	_, address := listening(t, history.NewLog())
	for name, c := range map[string]struct{ request, status string }{
		"options asterisk, foreign host": {"OPTIONS * HTTP/1.1\r\nHost: evil.example\r\n\r\n", "403"},
		"absolute form":                  {"GET http://evil.example/api/v1/scheduler HTTP/1.1\r\nHost: " + address + "\r\n\r\n", "403"},
		"two hosts":                      {"GET / HTTP/1.1\r\nHost: " + address + "\r\nHost: evil.example\r\n\r\n", "400"},
		"huge header":                    {"GET / HTTP/1.1\r\nHost: " + address + "\r\nX-Big: " + strings.Repeat("a", 2*maxHeaderBytes) + "\r\n\r\n", "431"},
	} {
		if got := raw(t, address, c.request); !strings.Contains(got, " "+c.status+" ") {
			t.Errorf("%s: %q, want %s", name, got, c.status)
		}
	}
}

func TestADNSNameForTheLoopbackIsRefused(t *testing.T) {
	_, address := listening(t, history.NewLog())
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get(fmt.Sprintf("http://localhost:%s/api/v1/scheduler", port)) // really resolved
	if err != nil {
		t.Fatal(err)
	}
	expectProblem(t, "localhost", readAnswer(t, res), 403, "invalid_host")
}

func TestServerLimitsAreSet(t *testing.T) {
	s := newAPI(t).http
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.WriteTimeout <= 0 || s.IdleTimeout <= 0 || s.MaxHeaderBytes != maxHeaderBytes {
		t.Fatalf("server = %+v", s)
	}
}
