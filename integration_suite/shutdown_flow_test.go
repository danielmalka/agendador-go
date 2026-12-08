//go:build integration && (linux || darwin)

package integration_suite

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// askShutdown is what the screen button and local agents send.
func (p *program) askShutdown(body string) {
	p.t.Helper()
	if status, got := p.call(http.MethodPost, "/shutdown", body); status != 202 || got["stopping"] != true {
		p.t.Fatalf("shutdown: %d %v", status, got)
	}
}

// stillRunning fails if the program ends within d.
func (p *program) stillRunning(d time.Duration) {
	p.t.Helper()
	select {
	case err := <-p.exited:
		p.t.Fatalf("did not wait: %v\n%s", err, p.stdout.String())
	case <-time.After(d):
	}
}

func TestShutdownThroughTheAPIAnswersThenExitsZero(t *testing.T) {
	requireIntegration(t)
	bin := buildScheduler(t)
	for _, body := range []string{"", "{}"} {
		p := started(t, bin, dailySeed)
		p.askShutdown(body)
		if code := p.exit(10 * time.Second); code != 0 || p.stderr.String() != "" {
			t.Fatalf("exit %d: %s", code, p.stderr.String())
		}
		p.portClosed()
		out := p.stdout.String()
		asked, stopping := strings.Index(out, "shutdown requested through the API"), strings.Index(out, `msg="shutting down"`)
		if asked < 0 || stopping < asked {
			t.Fatalf("log = %s", out)
		}
	}
}

func TestShutdownThroughTheAPIWaitsForTheRunningJob(t *testing.T) {
	requireIntegration(t)
	dir := t.TempDir()
	begun, finished := filepath.Join(dir, "begun"), filepath.Join(dir, "finished")
	jobs := "jobs:\n  - name: slow\n    schedule: \"@every 1s\"\n    type: command\n    command: sh\n" +
		"    args: [\"-c\", \"echo > " + begun + "; sleep 1.5; echo > " + finished + "\"]\n"
	p := started(t, buildScheduler(t), jobs, "-shutdown-timeout", "20s")
	eventually(t, "the job to begin", func() bool { _, err := os.Stat(begun); return err == nil })
	p.askShutdown("")
	if _, err := os.Stat(finished); err == nil {
		t.Fatal("the job ended before the shutdown was asked: nothing was proven")
	}
	if code := p.exit(15 * time.Second); code != 0 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	if _, err := os.Stat(finished); err != nil {
		t.Fatalf("the running job was cut: %v", err)
	}
	p.portClosed()
}

func TestShutdownThroughTheAPIPastTheDeadlineKillsDescendants(t *testing.T) {
	requireIntegration(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := started(t, buildScheduler(t), withDescendant(pidFile), "-shutdown-timeout", "1s")
	pid := descendant(t, pidFile)
	p.askShutdown("")
	if code := p.exit(8 * time.Second); code != 1 || !strings.Contains(p.stderr.String(), "deadline exceeded") {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	eventually(t, "the grandchild to die", dead(pid))
	p.portClosed()
}

func TestChangesInFlightDuringAnAPIShutdownAreRefused(t *testing.T) {
	requireIntegration(t)
	bin := buildScheduler(t)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/jobs", `{"name":"late","schedule":"@every 1s","type":"command","command":"echo"}`},
		{"PUT", "/scheduler/pause", `{"paused":true}`},
	} {
		p := started(t, bin, dailySeed)
		finish := slowChange(t, p, c.method, c.path, c.body)
		p.askShutdown("")
		p.waitLog(`msg="shutting down"`)
		got, err := finish()
		if err != nil || !strings.HasPrefix(got, "503") || !strings.Contains(got, `"code":"stopping"`) {
			t.Fatalf("%s: %q %v", c.path, got, err)
		}
		if code := p.exit(10 * time.Second); code != 0 {
			t.Fatalf("exit %d: %s", code, p.stderr.String())
		}
		if file, err := os.ReadFile(p.config); err != nil || string(file) != dailySeed {
			t.Fatalf("the job file changed: %s %v", file, err)
		}
		p.portClosed()
	}
}

// opened is a connection accepted before the shutdown, to send a request on it during the shutdown.
func opened(t *testing.T, p *program) func() (string, error) {
	t.Helper()
	conn, err := net.Dial("tcp4", p.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return func() (string, error) {
		r, err := http.NewRequest(http.MethodPost, "http://"+p.address+"/api/v1/shutdown", http.NoBody)
		if err != nil {
			return "", err
		}
		r.Header.Set("Origin", "http://"+p.address)
		r.Header.Set("X-Local-Request", "1")
		r.Header.Set("Content-Type", "application/json")
		if err := r.Write(conn); err != nil {
			return "", err
		}
		res, err := http.ReadResponse(bufio.NewReader(conn), r)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		answer, err := io.ReadAll(res.Body)
		return res.Status + " " + string(answer), err
	}
}

// Asking again, or asking while a signal shutdown is under way, cuts nothing. A call already being
// handled answers 202; one sent later is refused: no answer (net/http drops it) or "stopping".
func TestShutdownAskedAgainCutsNothing(t *testing.T) {
	requireIntegration(t)
	bin := buildScheduler(t)
	for name, first := range map[string]func(*program){
		"after the API":  func(p *program) { p.askShutdown("") },
		"after a signal": (*program).signal,
	} {
		t.Run(name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "pid")
			p := started(t, bin, withDescendant(pidFile), "-shutdown-timeout", "1m")
			pid := descendant(t, pidFile)
			handled := slowChange(t, p, "POST", "/shutdown", `{}`)
			later := opened(t, p)

			first(p)
			p.waitLog(`msg="shutting down"`)
			if got, err := handled(); err != nil || got != `202 Accepted {"stopping":true}` {
				t.Errorf("being handled: %q %v", got, err)
			}
			if got, err := later(); err == nil && !strings.HasPrefix(got, "503") {
				t.Errorf("sent during the shutdown: %q", got)
			}
			p.stillRunning(500 * time.Millisecond)
			p.portClosed() // new connections are refused while the jobs are awaited

			p.signal()
			if code := p.exit(5 * time.Second); code != 1 {
				t.Fatalf("exit %d: %s", code, p.stderr.String())
			}
			eventually(t, "the grandchild to die", dead(pid))
		})
	}
}

func TestOneSIGINTAfterAnAPIShutdownCutsEverything(t *testing.T) {
	requireIntegration(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := started(t, buildScheduler(t), withDescendant(pidFile), "-shutdown-timeout", "1m")
	pid := descendant(t, pidFile)
	finish := slowChange(t, p, "PUT", "/scheduler/pause", `{"paused":true}`)
	p.askShutdown("")
	p.waitLog(`msg="shutting down"`)
	p.stillRunning(500 * time.Millisecond)
	if err := p.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if code := p.exit(5 * time.Second); code != 1 || !strings.Contains(p.stderr.String(), "context canceled") {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	if got, err := finish(); err == nil && strings.HasPrefix(got, "200") {
		t.Fatalf("the cut request succeeded: %s", got)
	}
	eventually(t, "the grandchild to die", dead(pid))
	p.portClosed()
}
