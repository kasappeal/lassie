package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestHarnessesListsEnabledProfiles(t *testing.T) {
	tests := []struct {
		name     string
		executor string
		want     []string
	}{
		{"herdr runs every profile", domain.ExecutorHerdr, []string{"claude-sonnet", "pi-deepseek"}},
		{"herdr-core only runs pi profiles", domain.ExecutorHerdrcore, []string{"pi-deepseek"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := domain.Config{
				Harnesses: map[string]domain.HarnessProfile{
					"pi-deepseek":   {Type: "pi", Model: "m", Thinking: "low", Args: []string{"--secret"}},
					"claude-sonnet": {Type: "claude"},
				},
				Defaults: domain.Defaults{Harness: "pi-deepseek", Executor: tt.executor},
			}
			server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, cfg, nil, nil)
			rec := httptest.NewRecorder()
			server.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/harnesses", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if body := rec.Body.String(); strings.Contains(body, "--secret") {
				t.Errorf("body = %s, want args not exposed", body)
			}
			var got struct {
				Default   string `json:"default"`
				Harnesses []struct {
					Name string `json:"name"`
				} `json:"harnesses"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, h := range got.Harnesses {
				names = append(names, h.Name)
			}
			if got.Default != "pi-deepseek" || !reflect.DeepEqual(names, tt.want) {
				t.Errorf("default=%q names=%v, want pi-deepseek %v", got.Default, names, tt.want)
			}
		})
	}
}
