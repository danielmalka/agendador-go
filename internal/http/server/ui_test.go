package server

import (
	"net/http"
	"strings"
	"testing"
)

// The screen and its assets are part of the guarded contract: same 403 for a foreign Host, same CSP
// and nosniff headers, no inline code that the CSP would refuse.
func TestScreenIsServedBehindTheGuard(t *testing.T) {
	a := newAPI(t)
	pages := map[string]string{
		"/":            "text/html",
		"/app.js":      "text/javascript",
		"/core.js":     "text/javascript",
		"/views.js":    "text/javascript",
		"/styles.css":  "text/css",
		"/favicon.svg": "image/svg+xml",
	}
	for path, wantType := range pages {
		got := a.get(t, path)
		if got.status != 200 || !strings.HasPrefix(got.header.Get("Content-Type"), wantType) {
			t.Errorf("%s = %d %q", path, got.status, got.header.Get("Content-Type"))
		}
		expectSecurityHeaders(t, path, got.header)
	}
}

func TestScreenCarriesNoInlineCode(t *testing.T) {
	a := newAPI(t)
	page := a.get(t, "/").raw
	for _, forbidden := range []string{"<script>", "javascript:", "onclick=", "onload=", " style="} {
		if strings.Contains(page, forbidden) {
			t.Errorf("the page carries %q, which the CSP would refuse or that skips textContent", forbidden)
		}
	}
	for _, want := range []string{`type="module" src="/app.js"`, `href="/styles.css"`} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not load %s", want)
		}
	}
}

// Every id the script looks up must exist: a renamed field would break the form silently.
func TestScreenHasTheElementsTheScriptUses(t *testing.T) {
	a := newAPI(t)
	page := a.get(t, "/").raw
	ids := []string{
		"announcer", "status-state", "status-jobs", "status-writable", "stopping-note", "status-problem",
		"pause-button", "pause-confirm", "pause-confirm-yes", "pause-confirm-no",
		"shutdown-button", "shutdown-problem", "shutdown-confirm", "shutdown-confirm-yes", "shutdown-confirm-no", "shutdown-final",
		"writable-note", "job-form", "form-problem", "form-result", "job-submit",
		"job-name", "job-schedule", "job-type", "job-command", "job-args", "job-env",
		"job-timeout", "job-workdir", "job-interpreter",
		"error-name", "error-schedule", "error-type", "error-command", "error-args", "error-env",
		"error-timeout", "error-workdir", "error-interpreter",
		"runs-table", "runs-body", "runs-empty", "runs-problem", "runs-more", "runs-reset",
		"run-title", "run-problem", "run-running", "run-meta", "run-output", "run-stdout", "run-stderr",
		"run-stdout-note", "run-stderr-note", "run-reload", "run-back",
		"logs-table", "logs-body", "logs-empty", "logs-problem", "logs-more", "logs-reset", "logs-dropped",
	}
	for _, id := range ids {
		if !strings.Contains(page, `id="`+id+`"`) {
			t.Errorf("missing element id %q", id)
		}
	}
}

// The confirmation must state the three consequences Malka asked for: the screen goes away, running
// jobs finish within the deadline, and coming back needs the process to be started again.
func TestShutdownConfirmationExplainsTheConsequences(t *testing.T) {
	a := newAPI(t)
	page := a.get(t, "/").raw
	for _, want := range []string{
		"Desligar o serviço?", "vão sair do ar", "terminam dentro do prazo", "iniciar o processo de novo",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the shutdown confirmation lacks %q", want)
		}
	}
}

func TestScreenRefusesOtherMethodsAndUnknownPaths(t *testing.T) {
	a := newAPI(t)
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		got := a.do(t, request(method, "/", ""))
		expectProblem(t, method+" /", got, 405, "method_not_allowed")
		if got.header.Get("Allow") != "GET, HEAD" {
			t.Errorf("%s / Allow = %q", method, got.header.Get("Allow"))
		}
	}
	for _, path := range []string{"/nao-existe", "/ui/", "/ui/index.html", "/index.html/", "/api/v1/nao-existe"} {
		expectProblem(t, path, a.get(t, path), 404, "not_found")
	}
}

func TestScreenHeadHasHeadersAndNoBody(t *testing.T) {
	a := newAPI(t)
	head := a.do(t, request(http.MethodHead, "/", ""))
	if head.status != 200 || head.raw != "" || head.header.Get("Content-Length") == "" {
		t.Fatalf("HEAD / = %d body %q length %q", head.status, head.raw, head.header.Get("Content-Length"))
	}
}

// A path that tries to leave the embedded tree must not read a Go file from disk.
func TestScreenDoesNotEscapeTheEmbeddedTree(t *testing.T) {
	a := newAPI(t)
	for _, path := range []string{"/../server.go", "/ui/../../server.go", "/%2e%2e/ui.go"} {
		got := a.get(t, path)
		if got.status == 200 || strings.Contains(got.raw, "package server") {
			t.Errorf("%s served %d %q", path, got.status, got.raw)
		}
	}
}
