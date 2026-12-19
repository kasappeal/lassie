package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestUIArtifacts(t *testing.T) {
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	api.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	body := recorder.Body.String()

	for _, fragment := range []string{`id="new-run-file-input"`, `id="new-run-browse-btn"`, `id="new-run-file-list"`, `form.append("file", file, file.name)`, `payload.artifacts_from = run.id`} {
		if !strings.Contains(body, fragment) {
			t.Errorf("UI is missing %q", fragment)
		}
	}

	var sources []string
	for _, name := range []string{"escapeHTML", "formatBytes", "artifactsBadgeHTML", "artifactGroupLabel", "groupArtifacts", "artifactURL", "renderArtifactsHTML"} {
		source, err := extractJSFunction(body, name)
		if err != nil {
			t.Fatalf("extract %s: %v", name, err)
		}
		sources = append(sources, source)
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}

	script := strings.Join(sources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
assert(formatBytes(0) === "0 B", "formatBytes(0) = " + formatBytes(0));
assert(formatBytes(1536) === "1.5 KB", "formatBytes(1536) = " + formatBytes(1536));
assert(formatBytes(50 * 1024 * 1024) === "50 MB", "formatBytes(50 MB) = " + formatBytes(50 * 1024 * 1024));

assert(artifactsBadgeHTML([]) === "", "no badge without artifacts");
assert(artifactsBadgeHTML([{}, {}]).includes('aria-label="2 artifacts"'), "badge counts artifacts");

const artifacts = [
  { id: "a1", origin: "task", name: "bug.png", size: 2048, content_type: "image/png" },
  { id: "a2", origin: "step", step: "plan", attempt: 2, name: "<plan>.md", size: 10, content_type: "text/markdown; charset=utf-8" },
  { id: "a3", origin: "task", name: "log.txt", size: 5, content_type: "text/plain" },
  { id: "a4", origin: "run", name: "report.md", size: 5, content_type: "text/markdown" },
];
const groups = groupArtifacts(artifacts);
const labels = groups.map(g => g.label + ":" + g.items.map(i => i.id).join(",")).join(" | ");
assert(labels === "Attached to the task:a1,a3 | Step plan · attempt 2:a2 | Run:a4", "groups = " + labels);

assert(renderArtifactsHTML({ id: "run-1", artifacts: [] }) === "", "no section without artifacts");
const html = renderArtifactsHTML({ id: "run-1", artifacts });
assert(html.includes('<img src="/v1/runs/run-1/artifacts/a1"'), "images get a thumbnail: " + html);
assert(html.includes('href="/v1/runs/run-1/artifacts/a2?download=1"'), "every artifact has a download link");
assert(html.includes("&lt;plan&gt;.md") && !html.includes("<plan>"), "names are escaped");
assert(html.includes("10 B · text/markdown<"), "meta shows size and type without parameters: " + html);
assert(html.includes("4 files"), "section counts files");
`
	out, err := exec.Command(nodePath, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("artifact UI helpers failed: %v\n%s", err, out)
	}
}
