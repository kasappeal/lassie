package httpapi

import (
	"context"
	"net/http"
	"time"

	"github.com/kasappeal/lassie/internal/app"
)

// doctorTimeout bounds one setup review, and how long a request waits for it.
const doctorTimeout = 30 * time.Second

type doctorResponse struct {
	OK     bool                  `json:"ok"`
	Checks []doctorCheckResponse `json:"checks"`
}

type doctorCheckResponse struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// doctorFlight is one setup review in progress, shared by every request that
// arrives while it runs.
type doctorFlight struct {
	done   chan struct{}
	report app.DoctorReport
}

// joinDoctorFlight returns the review in progress, starting one if none is.
// The API is unauthenticated, so concurrent requests must not each stat files
// and spawn Git processes: they share a single review.
func (s *Server) joinDoctorFlight() *doctorFlight {
	s.doctorMu.Lock()
	defer s.doctorMu.Unlock()
	if s.doctorRun != nil {
		return s.doctorRun
	}
	flight := &doctorFlight{done: make(chan struct{})}
	s.doctorRun = flight
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), doctorTimeout)
		defer cancel()
		flight.report = s.doctor.Run(ctx)
		s.doctorMu.Lock()
		s.doctorRun = nil
		s.doctorMu.Unlock()
		close(flight.done)
	}()
	return flight
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if s.doctor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "config doctor is not enabled")
		return
	}
	flight := s.joinDoctorFlight()
	timer := time.NewTimer(doctorTimeout)
	defer timer.Stop()
	select {
	case <-flight.done:
	case <-timer.C:
		writeMessage(w, http.StatusServiceUnavailable, "config doctor timed out")
		return
	case <-r.Context().Done():
		return
	}
	report := flight.report
	checks := make([]doctorCheckResponse, 0, len(report.Checks))
	for _, check := range report.Checks {
		checks = append(checks, doctorCheckResponse{
			Name:   check.Name,
			OK:     check.OK,
			Detail: check.Detail,
		})
	}
	writeJSON(w, http.StatusOK, doctorResponse{OK: report.OK, Checks: checks})
}
