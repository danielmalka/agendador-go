package server

import (
	"embed"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
)

// uiFiles is the screen compiled into the binary: no build step and no file on disk to deploy.
//
//go:embed ui
var uiFiles embed.FS

// screen answers the embedded screen and its assets. It sits behind the same guard as the API, so a
// foreign Host gets the same 403 and every answer carries the CSP and nosniff headers. Unknown paths
// keep the API 404 body, and the screen is read-only: any method but GET and HEAD is refused.
func (s *Server) screen(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeProblem(w, problemMethodNotAllowed)
		return
	}
	if r.URL.Path != "/" && strings.HasSuffix(r.URL.Path, "/") {
		writeProblem(w, problemNotFound) // no directory listings
		return
	}
	name := path.Clean(r.URL.Path)
	if name == "/" {
		name = "/index.html"
	}
	data, err := fs.ReadFile(uiFiles, "ui"+name)
	if err != nil {
		writeProblem(w, problemNotFound)
		return
	}
	contentType := mime.TypeByExtension(path.Ext(name))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(data) //nolint:gosec // G705: serves only static files embedded at build time, no request data
	}
}
