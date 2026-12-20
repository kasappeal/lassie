package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestUIRefreshesFromEventStream(t *testing.T) {
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	api.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	body := uiSource(t)

	if strings.Contains(body, "setInterval(pollAll") {
		t.Errorf("the UI source still polls the API on a timer")
	}
	if !strings.Contains(body, "\n    renderRoute();\n    pollAll();\n    connectEventStream();\n") {
		t.Errorf("the UI source must fetch the board on load, without waiting for the stream, and connect to it")
	}

	var sources []string
	for _, name := range []string{"pollAll", "scheduleRefresh", "connectEventStream"} {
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

	script := `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const tick = (ms) => new Promise(resolve => setTimeout(resolve, ms));

const elements = {
  "sync-indicator": { classList: { set: new Set(), add(c) { this.set.add(c); }, remove(c) { this.set.delete(c); } } },
  "sync-text": { textContent: "" }
};
const document = { getElementById(id) { return elements[id]; } };
const state = { selectedRunId: null, runStatuses: new Map(), hasLoadedRuns: false, eventsByRun: {} };
const notifyRunWaiting = () => {};
const renderAll = () => {};

// Each /v1/runs fetch is held until the test releases it.
let runFetches = [];
const fetchJSON = (url) => {
  if (url === "/v1/runs") return new Promise(resolve => runFetches.push(resolve));
  return Promise.resolve([]);
};
const releaseRuns = () => { const pending = runFetches; runFetches = []; pending.forEach(r => r([])); };

const sources = [];
class EventSource {
  constructor(url) { this.url = url; this.readyState = EventSource.CONNECTING; sources.push(this); }
}
EventSource.CONNECTING = 0;
EventSource.OPEN = 1;
EventSource.CLOSED = 2;

let pollInFlight = false;
let pollQueued = false;
let refreshTimer = null;
` + strings.Join(sources, "\n") + `

(async () => {
  connectEventStream();
  assert(sources.length === 1 && sources[0].url === "/v1/events/stream",
    "connectEventStream should open /v1/events/stream");
  const source = sources[0];

  // Opening the stream fetches the board.
  source.onopen();
  assert(runFetches.length === 1, "opening the stream should fetch runs, fetches=" + runFetches.length);

  // Events during a fetch are not lost: they refresh once after it.
  source.onmessage({ data: "{}" });
  source.onmessage({ data: "{}" });
  await tick(150);
  assert(runFetches.length === 1, "no second fetch while one is in flight, fetches=" + runFetches.length);
  releaseRuns();
  await tick(10);
  assert(runFetches.length === 1, "a burst during a fetch should cause exactly one more fetch, fetches=" + runFetches.length);
  releaseRuns();
  await tick(10);
  assert(runFetches.length === 0, "nothing should be fetched once caught up, fetches=" + runFetches.length);
  assert(elements["sync-text"].textContent === "Live", "a successful refresh should show Live");

  // A burst of events while idle costs one refresh.
  source.onmessage({ data: "{}" });
  source.onmessage({ data: "{}" });
  source.onmessage({ data: "{}" });
  await tick(150);
  assert(runFetches.length === 1, "a burst of events should cause one fetch, fetches=" + runFetches.length);
  releaseRuns();
  await tick(10);

  // A dropped connection shows Offline; EventSource retries by itself.
  source.readyState = EventSource.CONNECTING;
  source.onerror();
  assert(elements["sync-text"].textContent === "Offline", "a stream error should show Offline");
  assert(elements["sync-indicator"].classList.set.has("err"), "a stream error should mark the indicator");
  await tick(50);
  assert(sources.length === 1, "a retrying EventSource must not be replaced");

  // An EventSource that gave up is replaced after a delay.
  const realSetTimeout = setTimeout;
  let reconnectDelay = null;
  globalThis.setTimeout = (fn, ms) => { reconnectDelay = ms; fn(); return 0; };
  source.readyState = EventSource.CLOSED;
  source.onerror();
  globalThis.setTimeout = realSetTimeout;
  assert(reconnectDelay === 3000 && sources.length === 2,
    "a closed EventSource should be replaced after 3s, delay=" + reconnectDelay + " sources=" + sources.length);
})().catch(err => { console.error(err); process.exit(1); });
`
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nodePath, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("event stream JS check failed: %v\n%s", err, out)
	}
}
