package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

const doctorJSONGolden = `{
  "ok": false,
  "checks": [
    {
      "name": "config.yaml",
      "ok": true,
      "detail": "/config/lassie/config.yaml"
    },
    {
      "name": "workflow:broken",
      "ok": false,
      "detail": "step \"plan\": unknown harness profile \"gpt\""
    }
  ]
}
`

const doctorPassingJSONGolden = `{
  "ok": true,
  "checks": [
    {
      "name": "config.yaml",
      "ok": true,
      "detail": "/config/lassie/config.yaml"
    },
    {
      "name": "git",
      "ok": true,
      "detail": "/usr/bin/git"
    }
  ]
}
`

type fakeDoctor struct {
	report app.DoctorReport
}

func (f *fakeDoctor) Run(ctx context.Context) app.DoctorReport {
	return f.report
}

func newDoctorTestServer(doctor httpapi.Doctor) *httpapi.Server {
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	if doctor != nil {
		server.SetDoctor(doctor)
	}
	return server
}

func TestDoctorEndpointReports(t *testing.T) {
	failing := app.DoctorReport{
		OK: false,
		Checks: []app.DoctorCheck{
			{Name: "config.yaml", OK: true, Detail: "/config/lassie/config.yaml"},
			{Name: "workflow:broken", OK: false, Detail: `step "plan": unknown harness profile "gpt"`},
		},
	}
	passing := app.DoctorReport{
		OK: true,
		Checks: []app.DoctorCheck{
			{Name: "config.yaml", OK: true, Detail: "/config/lassie/config.yaml"},
			{Name: "git", OK: true, Detail: "/usr/bin/git"},
		},
	}

	cases := []struct {
		name     string
		report   app.DoctorReport
		wantBody string
	}{
		{name: "failing report", report: failing, wantBody: doctorJSONGolden},
		{name: "passing report", report: passing, wantBody: doctorPassingJSONGolden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := newDoctorTestServer(&fakeDoctor{report: tc.report})
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/doctor", nil))

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
			}
			if recorder.Body.String() != tc.wantBody {
				t.Errorf("body = %q, want %q", recorder.Body.String(), tc.wantBody)
			}

			var top map[string]json.RawMessage
			if err := json.Unmarshal(recorder.Body.Bytes(), &top); err != nil {
				t.Fatalf("decode top-level JSON: %v", err)
			}
			if len(top) != 2 {
				t.Errorf("top-level keys = %v, want exactly ok and checks", top)
			}
			for _, key := range []string{"ok", "checks"} {
				if _, ok := top[key]; !ok {
					t.Errorf("missing top-level key %q", key)
				}
			}
			var checks []map[string]json.RawMessage
			if err := json.Unmarshal(top["checks"], &checks); err != nil {
				t.Fatalf("decode checks: %v", err)
			}
			for _, check := range checks {
				if len(check) != 3 {
					t.Errorf("check keys = %v, want exactly name, ok, detail", check)
				}
				for _, key := range []string{"name", "ok", "detail"} {
					if _, ok := check[key]; !ok {
						t.Errorf("check missing key %q in %v", key, check)
					}
				}
			}
		})
	}
}

func TestDoctorEndpointEmptyChecksIsArray(t *testing.T) {
	server := newDoctorTestServer(&fakeDoctor{report: app.DoctorReport{OK: true, Checks: nil}})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/doctor", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), `"checks": []`) {
		t.Errorf("body = %q, want checks to encode as []", recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "null") {
		t.Errorf("body = %q, want no null", recorder.Body.String())
	}
}

func TestDoctorEndpointUnwiredAndMethod(t *testing.T) {
	t.Run("unwired returns 503", func(t *testing.T) {
		server := newDoctorTestServer(nil)
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/doctor", nil))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503 (body %s)", recorder.Code, recorder.Body.String())
		}
		if !jsonContains(recorder.Body.String(), `{"error":"config doctor is not enabled"}`) {
			t.Errorf("body = %s, want config doctor disabled message", recorder.Body.String())
		}
	})

	t.Run("POST returns 405", func(t *testing.T) {
		server := newDoctorTestServer(&fakeDoctor{report: app.DoctorReport{OK: true, Checks: []app.DoctorCheck{}}})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/doctor", nil))
		if recorder.Code != http.StatusMethodNotAllowed {
			t.Errorf("status = %d, want 405", recorder.Code)
		}
	})
}
