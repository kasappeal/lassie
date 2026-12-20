package httpapi

import "net/http"

type doctorResponse struct {
	OK     bool                  `json:"ok"`
	Checks []doctorCheckResponse `json:"checks"`
}

type doctorCheckResponse struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if s.doctor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "config doctor is not enabled")
		return
	}
	report := s.doctor.Run(r.Context())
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
