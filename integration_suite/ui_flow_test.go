//go:build integration && (linux || darwin)

package integration_suite

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The screen is accepted against the real binary: the embedded assets behind the guard, and the three
// screens driven by a headless browser through the same /api/v1 as a local agent.

// playwright returns the node_modules directory that holds the playwright module, newest first.
func playwright(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is not installed: the browser acceptance needs Playwright")
	}
	var dirs []string
	if out, err := exec.Command("npm", "root", "-g").Output(); err == nil {
		dirs = append(dirs, strings.TrimSpace(string(out)))
	}
	if home, err := os.UserHomeDir(); err == nil {
		matches, _ := filepath.Glob(filepath.Join(home, ".npm", "_npx", "*", "node_modules"))
		dirs = append(dirs, matches...)
	}
	type candidate struct {
		dir, version string
	}
	var found []candidate
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, "playwright", "package.json"))
		if err != nil {
			continue
		}
		var pkg struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &pkg) != nil {
			continue
		}
		found = append(found, candidate{dir, pkg.Version})
	}
	if len(found) == 0 {
		t.Skip("the playwright module is not installed: run `npx playwright --version` or set NODE_PATH")
	}
	sort.Slice(found, func(i, j int) bool { return newerVersion(found[i].version, found[j].version) })
	return found[0].dir
}

// newerVersion compares dotted versions, including prereleases such as 1.63.0-alpha-2026-08-05.
func newerVersion(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		na, errA := strconv.Atoi(leadingDigits(pa[i]))
		nb, errB := strconv.Atoi(leadingDigits(pb[i]))
		if errA == nil && errB == nil && na != nb {
			return na > nb
		}
		if errA != nil || errB != nil {
			break
		}
	}
	release := func(v string) bool { return !strings.Contains(v, "-") }
	if release(a) != release(b) {
		return release(a)
	}
	return a > b
}

func leadingDigits(s string) string {
	for i, r := range s {
		if r < '0' || r > '9' {
			return s[:i]
		}
	}
	return s
}

// chromium returns the newest headless Chromium the Playwright cache holds, or "" for the default.
func chromium(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	patterns := []string{
		filepath.Join(home, ".cache", "ms-playwright", "chromium_headless_shell-*", "*", "chrome-headless-shell"),
		filepath.Join(home, ".cache", "ms-playwright", "chromium-*", "*", "chrome"),
	}
	var found []string
	for _, pattern := range patterns {
		matches, _ := filepath.Glob(pattern)
		found = append(found, matches...)
	}
	if len(found) == 0 {
		return "" // Playwright falls back to its own downloaded browser
	}
	sort.Slice(found, func(i, j int) bool { return buildNumber(found[i]) > buildNumber(found[j]) })
	return found[0]
}

func buildNumber(path string) int {
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if at := strings.LastIndex(part, "-"); at >= 0 {
			if n, err := strconv.Atoi(part[at+1:]); err == nil {
				return n
			}
		}
	}
	return 0
}

func TestScreenInAHeadlessBrowser(t *testing.T) {
	requireIntegration(t)
	module := playwright(t)
	browserPath := chromium(t)
	bin := buildScheduler(t)
	p := started(t, bin, dailySeed)
	marker := filepath.Join(t.TempDir(), "finished")

	cmd := exec.Command("node", filepath.Join("..", "scripts", "ui_e2e.cjs"))
	cmd.Env = append(os.Environ(), "BASE=http://"+p.address, "NODE_PATH="+module, "SHUTDOWN_MARKER="+marker)
	if browserPath != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_CHROMIUM="+browserPath)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser flow: %v\n%s", err, out)
	}
	t.Logf("browser flow:\n%s", out)

	// The screen writes through the API only: every job it created is in the YAML.
	file, err := os.ReadFile(p.config)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []string{"- name: pela-tela", "- name: do-agente", "- name: env-proto", "__proto__"} {
		if !strings.Contains(string(file), job) {
			t.Errorf("the job file lacks %q:\n%s", job, file)
		}
	}

	// The screen asked for the shutdown: the service left by itself, after the running job finished.
	if code := p.exit(15 * time.Second); code != 0 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the running job did not finish during the shutdown: %v", err)
	}
	if !strings.Contains(p.stdout.String(), "shutdown requested through the API") {
		t.Errorf("the shutdown did not come through the API:\n%s", p.stdout.String())
	}
	p.portClosed()
}

func TestScreenWithCreationOff(t *testing.T) {
	requireIntegration(t)
	module := playwright(t)
	browserPath := chromium(t)
	bin := buildScheduler(t)
	// A job file the service can read but not replace: read-only creation (card 401, Malka).
	jobsPath := writeConfig(t, dailySeed)
	if err := os.Chmod(jobsPath, 0o400); err != nil {
		t.Fatal(err)
	}
	p := launchAt(t, bin, jobsPath, freeAddress(t))
	p.waitLog("web interface listening")

	cmd := exec.Command("node", filepath.Join("..", "scripts", "ui_e2e.cjs"))
	cmd.Env = append(os.Environ(), "BASE=http://"+p.address, "NODE_PATH="+module, "SCENARIO=readonly")
	if browserPath != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_CHROMIUM="+browserPath)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("readonly flow: %v\n%s", err, out)
	} else {
		t.Logf("readonly flow:\n%s", out)
	}

	p.signal()
	if code := p.exit(10 * time.Second); code != 0 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	p.portClosed()
}

// TestShutdownErrorPaths covers the branches the screen cannot reach with a real shutdown: no answer
// at all (a clear error), 503 stopping, and a cut after the API was already up.
func TestShutdownErrorPaths(t *testing.T) {
	requireIntegration(t)
	module := playwright(t)
	browserPath := chromium(t)
	bin := buildScheduler(t)
	p := started(t, bin, dailySeed)

	cmd := exec.Command("node", filepath.Join("..", "scripts", "ui_e2e.cjs"))
	cmd.Env = append(os.Environ(), "BASE=http://"+p.address, "NODE_PATH="+module, "SCENARIO=down")
	if browserPath != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_CHROMIUM="+browserPath)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("down flow: %v\n%s", err, out)
	} else {
		t.Logf("down flow:\n%s", out)
	}

	p.signal()
	if code := p.exit(10 * time.Second); code != 0 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	p.portClosed()
}

// getAs sends a request to the running program with a chosen Host header.
func getAs(t *testing.T, address, path, host string) (*http.Response, string) {
	t.Helper()
	r, err := http.NewRequest(http.MethodGet, "http://"+address+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Host = host
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res, string(body)
}

func TestStaticAssetsKeepTheHostGuardAndTheHeaders(t *testing.T) {
	requireIntegration(t)
	p := started(t, buildScheduler(t), dailySeed)
	_, port, _ := strings.Cut(p.address, ":")

	for _, path := range []string{"/", "/app.js", "/styles.css", "/favicon.svg"} {
		res, body := getAs(t, p.address, path, p.address)
		if res.StatusCode != http.StatusOK || body == "" {
			t.Fatalf("%s with the right Host: %d %q", path, res.StatusCode, body)
		}
		for header, want := range map[string]string{
			"Content-Security-Policy": "default-src 'self'; object-src 'none'; frame-ancestors 'none'",
			"Cache-Control":           "private, no-store",
			"X-Content-Type-Options":  "nosniff",
		} {
			if got := res.Header.Get(header); got != want {
				t.Errorf("%s %s = %q", path, header, got)
			}
		}
		// A name that merely resolves to the loopback is refused on the assets too.
		res, body = getAs(t, p.address, path, "localhost:"+port)
		if res.StatusCode != http.StatusForbidden || !strings.Contains(body, `"code":"invalid_host"`) {
			t.Errorf("%s with a foreign Host: %d %s", path, res.StatusCode, body)
		}
	}

	// HEAD answers with the length and no body; POST is refused without touching the file.
	head, err := http.NewRequest(http.MethodHead, "http://"+p.address+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	head.Host = p.address
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(head)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Length") == "" {
		t.Fatalf("HEAD / = %d length %q", res.StatusCode, res.Header.Get("Content-Length"))
	}
	post, err := http.NewRequest(http.MethodPost, "http://"+p.address+"/", strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	post.Host = p.address
	res, err = (&http.Client{Timeout: 5 * time.Second}).Do(post)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusMethodNotAllowed || res.Header.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST / = %d Allow %q", res.StatusCode, res.Header.Get("Allow"))
	}

	p.signal()
	if code := p.exit(10 * time.Second); code != 0 {
		t.Fatalf("exit %d: %s", code, p.stderr.String())
	}
	p.portClosed()
}
