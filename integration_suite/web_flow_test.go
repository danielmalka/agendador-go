//go:build integration && (linux || darwin)

package integration_suite

import (
	"bufio"
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The tests here drive the built program from outside: real port, job file, processes and signals.

const dailySeed = "# keep me\njobs:\n  - name: seed\n    schedule: \"@daily\"\n    type: command\n    command: echo\n"

type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// buildScheduler compiles the program, with the race detector when the machine can.
func buildScheduler(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "scheduler")
	if exec.Command("go", "build", "-race", "-o", bin, "../cmd/scheduler").Run() == nil {
		return bin
	}
	if out, err := exec.Command("go", "build", "-o", bin, "../cmd/scheduler").CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	return bin
}

type program struct {
	t              *testing.T
	cmd            *exec.Cmd
	exited         chan error
	stdout, stderr output
	config         string
	address        string // "127.0.0.1:port"
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

// launch starts the program over a job file; address "" turns the web interface off.
func launch(t *testing.T, bin, jobs, address string, args ...string) *program {
	t.Helper()
	return launchAt(t, bin, writeConfig(t, jobs), address, args...)
}

// launchAt is launch over a job file the test has already arranged.
func launchAt(t *testing.T, bin, config, address string, args ...string) *program {
	t.Helper()
	port := "0"
	if address != "" {
		_, port, _ = net.SplitHostPort(address)
	}
	p := &program{t: t, config: config, address: address, exited: make(chan error, 1)}
	p.cmd = exec.Command(bin, append([]string{"-config", p.config, "-web-port", port}, args...)...)
	p.cmd.Stdout, p.cmd.Stderr = &p.stdout, &p.stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.exited <- p.cmd.Wait() }()
	t.Cleanup(func() { _ = p.cmd.Process.Kill() })
	return p
}

// started launches the program with the web interface and waits until it answers.
func started(t *testing.T, bin, jobs string, args ...string) *program {
	t.Helper()
	p := launch(t, bin, jobs, freeAddress(t), args...)
	p.waitLog("web interface listening")
	return p
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (p *program) waitLog(text string) {
	p.t.Helper()
	eventually(p.t, text, func() bool { return strings.Contains(p.stdout.String(), text) })
}

func (p *program) signal() {
	p.t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		p.t.Fatal(err)
	}
}

// exit waits for the program to end and returns its exit code.
func (p *program) exit(within time.Duration) int {
	p.t.Helper()
	select {
	case err := <-p.exited:
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			return exit.ExitCode()
		}
		if err != nil {
			p.t.Fatal(err)
		}
		return 0
	case <-time.After(within):
		p.t.Fatalf("still running after %s\n%s\n%s", within, p.stdout.String(), p.stderr.String())
		return -1
	}
}

func (p *program) portClosed() {
	p.t.Helper()
	if conn, err := net.Dial("tcp4", p.address); err == nil {
		_ = conn.Close()
		p.t.Fatal("the port is still open")
	}
}

// call does one request as a local agent does and returns the status and body.
func (p *program) call(method, path, body string) (int, map[string]any) {
	p.t.Helper()
	r, err := http.NewRequest(method, "http://"+p.address+"/api/v1"+path, strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	if method != http.MethodGet {
		r.Header.Set("Origin", "http://"+p.address)
		r.Header.Set("X-Local-Request", "1")
		r.Header.Set("Content-Type", "application/json")
	}
	res, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}).Do(r)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	var out map[string]any
	if err := json.UnmarshalRead(res.Body, &out); err != nil {
		p.t.Fatal(err)
	}
	return res.StatusCode, out
}

// finishedRuns returns the IDs of the finished runs of job, newest first.
func (p *program) finishedRuns(job string) []string {
	p.t.Helper()
	_, body := p.call(http.MethodGet, "/runs?limit=100", "")
	var ids []string
	for _, item := range body["items"].([]any) {
		run := item.(map[string]any)
		if run["job"] == job && run["state"] == "finished" {
			ids = append(ids, run["id"].(string))
		}
	}
	return ids
}

func TestJobCreatedThroughTheAPIRunsInTheSameProcess(t *testing.T) {
	requireIntegration(t)
	p := started(t, buildScheduler(t), dailySeed)

	_, port, _ := net.SplitHostPort(p.address)
	for _, other := range []string{"127.0.0.2:" + port, "[::1]:" + port} {
		if conn, err := net.DialTimeout("tcp", other, time.Second); err == nil {
			_ = conn.Close()
			t.Fatalf("listening beyond 127.0.0.1: %s accepted", other)
		}
	}

	job := `{"name":"parent","schedule":"@every 1s","type":"command","command":"sh","args":["-c","echo $PPID"]}`
	if status, body := p.call(http.MethodPost, "/jobs", job); status != 201 {
		t.Fatalf("create: %d %v", status, body)
	}
	file, err := os.ReadFile(p.config)
	if err != nil || !strings.HasPrefix(string(file), dailySeed) || !strings.Contains(string(file), "- name: parent") {
		t.Fatalf("job file = %s %v", file, err)
	}
	eventually(t, "the first run", func() bool { return len(p.finishedRuns("parent")) > 0 })
	_, run := p.call(http.MethodGet, "/runs/"+p.finishedRuns("parent")[0], "")
	if run["stdout"] != strconv.Itoa(p.cmd.Process.Pid)+"\n" {
		t.Fatalf("run by %v, service is %d", run["stdout"], p.cmd.Process.Pid)
	}

	if status, body := p.call(http.MethodPut, "/scheduler/pause", `{"paused":true}`); status != 200 {
		t.Fatalf("pause: %d %v", status, body)
	}
	time.Sleep(200 * time.Millisecond) // a run admitted just before the pause may still end
	before := len(p.finishedRuns("parent"))
	time.Sleep(2200 * time.Millisecond)
	if after := len(p.finishedRuns("parent")); after != before {
		t.Fatalf("%d runs while paused", after-before)
	}
	if _, status := p.call(http.MethodGet, "/scheduler", ""); status["paused"] != true || status["jobs"] != 2.0 {
		t.Fatalf("status = %v", status)
	}
	p.call(http.MethodPut, "/scheduler/pause", `{"paused":false}`)
	eventually(t, "runs after resuming", func() bool { return len(p.finishedRuns("parent")) > before })

	_, log := p.call(http.MethodGet, "/logs?limit=100", "")
	if len(log["items"].([]any)) == 0 {
		t.Fatal("empty service log")
	}
	p.signal()
	if code := p.exit(10 * time.Second); code != 0 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	p.portClosed()
}

func TestBusyPortExitsBeforeTheFirstJob(t *testing.T) {
	requireIntegration(t)
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	marker := filepath.Join(t.TempDir(), "ran")
	jobs := "jobs:\n  - {name: m, schedule: '@every 1s', type: command, command: touch, args: ['" + marker + "']}\n"
	p := launch(t, buildScheduler(t), jobs, busy.Addr().String())
	if code := p.exit(10 * time.Second); code != 1 || !strings.Contains(p.stderr.String(), "address already in use") {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) || strings.Contains(p.stdout.String(), "scheduler started") {
		t.Fatalf("a job could run: %s", p.stdout.String())
	}
}

// withDescendant is a job file whose job leaves a grandchild running and records its PID.
func withDescendant(pidFile string) string {
	return "jobs:\n  - name: tree\n    schedule: \"@every 1s\"\n    type: command\n    command: sh\n" +
		"    args: [\"-c\", \"sleep 60 & echo $! > " + pidFile + "; wait\"]\n"
}

func descendant(t *testing.T, pidFile string) int {
	t.Helper()
	var pid int
	eventually(t, "the descendant", func() bool {
		data, err := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return err == nil && pid > 0
	})
	return pid
}

func dead(pid int) func() bool {
	return func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }
}

func TestDeadlineKillsDescendantsAndClosesThePort(t *testing.T) {
	requireIntegration(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := started(t, buildScheduler(t), withDescendant(pidFile), "-shutdown-timeout", "1s")
	pid := descendant(t, pidFile)
	p.signal()
	p.waitLog("shutting down")
	eventually(t, "the port to close while jobs are still awaited", func() bool {
		conn, err := net.Dial("tcp4", p.address)
		if err == nil {
			_ = conn.Close()
		}
		return err != nil
	})
	if code := p.exit(8 * time.Second); code != 1 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	eventually(t, "the grandchild to die", dead(pid))
	p.portClosed()
}

// slowChange opens a change and sends only the first half of its body, so the request stays in flight.
func slowChange(t *testing.T, p *program, method, path, body string) (finish func() (string, error)) {
	t.Helper()
	conn, err := net.Dial("tcp4", p.address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	head := method + " /api/v1" + path + " HTTP/1.1\r\nHost: " + p.address + "\r\nOrigin: http://" + p.address +
		"\r\nX-Local-Request: 1\r\nContent-Type: application/json\r\nExpect: 100-continue\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n"
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	// "100 Continue" is sent when the handler starts reading: the change is now being handled.
	if line, err := reader.ReadString('\n'); err != nil || !strings.Contains(line, "100") {
		t.Fatalf("%q %v", line, err)
	}
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, body[:len(body)/2]); err != nil {
		t.Fatal(err)
	}
	return func() (string, error) {
		_, _ = io.WriteString(conn, body[len(body)/2:])
		res, err := http.ReadResponse(reader, nil)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		answer, err := io.ReadAll(res.Body)
		return res.Status + " " + string(answer), err
	}
}

func TestChangesInFlightDuringShutdownAreRefused(t *testing.T) {
	requireIntegration(t)
	bin := buildScheduler(t)
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/jobs", `{"name":"late","schedule":"@every 1s","type":"command","command":"echo"}`},
		{"PUT", "/scheduler/pause", `{"paused":true}`},
	} {
		p := started(t, bin, dailySeed)
		finish := slowChange(t, p, c.method, c.path, c.body)
		p.signal()
		p.waitLog("shutting down")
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

func TestSecondSignalCutsASlowRequestAndKillsTheJobs(t *testing.T) {
	requireIntegration(t)
	pidFile := filepath.Join(t.TempDir(), "pid")
	p := started(t, buildScheduler(t), withDescendant(pidFile), "-shutdown-timeout", "1m")
	pid := descendant(t, pidFile)
	finish := slowChange(t, p, "PUT", "/scheduler/pause", `{"paused":true}`)
	p.signal()
	p.waitLog("shutting down")
	select {
	case err := <-p.exited:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	p.signal()
	if code := p.exit(5 * time.Second); code != 1 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	if got, err := finish(); err == nil && strings.HasPrefix(got, "200") {
		t.Fatalf("the cut request succeeded: %s", got)
	}
	eventually(t, "the grandchild to die", dead(pid))
	p.portClosed()
}

func TestWithoutWebNothingChanges(t *testing.T) {
	requireIntegration(t)
	bin := buildScheduler(t)
	p := launch(t, bin, dailySeed, "")
	p.waitLog("scheduler started")
	p.signal()
	if code := p.exit(10 * time.Second); code != 0 || strings.Contains(p.stdout.String(), "web interface") {
		t.Fatalf("exit %d: %s", code, p.stdout.String())
	}
	if _, err := os.Stat(p.config + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the job file was taken for publishing")
	}

	help, err := exec.Command(bin, "-h").CombinedOutput()
	if err != nil || !strings.Contains(string(help), "-web-port") || !strings.Contains(string(help), "(default 8899)") {
		t.Fatalf("help: %v %s", err, help)
	}
}
