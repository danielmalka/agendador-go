package server

import (
	"encoding/json/v2"
	"net/http"
)

type shutdownBody struct {
	Stopping bool `json:"stopping"`
}

// ShutdownRequested is closed when a caller asked the service to stop, after the answer was sent to it.
func (s *Server) ShutdownRequested() <-chan struct{} {
	return s.shutdownRequested
}

// requestShutdown answers 202 and only then asks for the shutdown, so the answer is on the wire before
// the port closes. Changes that arrive later, another shutdown included, answer "stopping".
func (s *Server) requestShutdown(w http.ResponseWriter, _ *http.Request, body []byte) {
	if !nothingOrEmptyObject(body) {
		writeProblem(w, problemInvalidJSON)
		return
	}
	s.closeChanges()
	s.cfg.Logger.Info("shutdown requested through the API", "request_id", w.Header().Get(requestIDHeader))
	writeJSON(w, http.StatusAccepted, shutdownBody{Stopping: true})
	_ = http.NewResponseController(w).Flush() // a caller that is already gone does not undo the request
	s.askShutdown()
}

func nothingOrEmptyObject(body []byte) bool {
	if len(body) == 0 {
		return true
	}
	var object *struct{} // stays nil for a JSON null
	err := json.Unmarshal(body, &object, json.RejectUnknownMembers(true))
	return err == nil && object != nil
}
