package server

import (
	"encoding/json/v2"
	"net/http"

	"github.com/danielmalka/agendador-go/internal/scheduling"
)

type publishedBody struct {
	Name      string `json:"name"`
	Published bool   `json:"published"`
}

// createJob answers 201 when the job was added and 200 when an equivalent one is already applied.
func (s *Server) createJob(w http.ResponseWriter, r *http.Request, body []byte) {
	job, err := s.cfg.Jobs.DecodeDefinition(r.Context(), body)
	if err != nil {
		s.fail(w, err)
		return
	}
	created, err := s.cfg.Scheduler.Publish(r.Context(), job)
	if err != nil {
		s.fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, publishedBody{Name: job.Name, Published: true})
}

type statusBody struct {
	Paused   bool `json:"paused"`
	Jobs     int  `json:"jobs"`
	Writable bool `json:"writable"`
}

func (s *Server) schedulerStatus(w http.ResponseWriter, r *http.Request) {
	st := s.cfg.Scheduler.Status(r.Context())
	writeJSON(w, http.StatusOK, statusBody{Paused: st.State == scheduling.StatePaused, Jobs: st.Jobs, Writable: st.Writable})
}

type pauseBody struct {
	Paused *bool `json:"paused"` // required
}

func (s *Server) setPause(w http.ResponseWriter, r *http.Request, body []byte) {
	var in pauseBody
	if err := json.Unmarshal(body, &in, json.RejectUnknownMembers(true)); err != nil || in.Paused == nil {
		writeProblem(w, problemInvalidJSON)
		return
	}
	if err := s.cfg.Scheduler.SetPaused(r.Context(), *in.Paused); err != nil {
		s.fail(w, err)
		return
	}
	message := "scheduler resumed"
	if *in.Paused {
		message = "scheduler paused"
	}
	s.cfg.Logger.Info(message, "request_id", w.Header().Get(requestIDHeader))
	writeJSON(w, http.StatusOK, in)
}
