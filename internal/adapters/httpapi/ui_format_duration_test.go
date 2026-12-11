package httpapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestUIFormatDuration(t *testing.T) {
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	api.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	body := recorder.Body.String()

	source, err := extractJSFunction(body, "formatDuration")
	if err != nil {
		t.Fatalf("extract formatDuration: %v", err)
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}

	cases := []struct {
		ms   int64
		want string
	}{
		{90000, "1m 30s"},
		{183845000, "2d 3h 4m 5s"},
		{999, "0s"},
		// 365 days: proves year/month units are gone; with them this would be "1y".
		{31536000000, "365d"},
		{5000, "5s"},
	}

	var checks []string
	for _, c := range cases {
		checks = append(checks, fmt.Sprintf(
			`assert(formatDuration(%d) === %q, "formatDuration(%d) = " + JSON.stringify(formatDuration(%d)) + ", want " + %q);`,
			c.ms, c.want, c.ms, c.ms, c.want,
		))
	}

	script := source + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
` + strings.Join(checks, "\n")

	out, err := exec.Command(nodePath, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("formatDuration failed: %v\n%s", err, string(out))
	}
}
