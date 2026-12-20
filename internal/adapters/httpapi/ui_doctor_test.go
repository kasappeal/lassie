package httpapi_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func runDoctorNodeScript(t *testing.T, script string) {
	t.Helper()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, nodePath, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("doctor UI JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIDoctorPanelRendering(t *testing.T) {
	body := uiSource(t)
	var sources []string
	for _, name := range []string{"escapeHTML", "renderDoctorPanel", "renderDoctorError"} {
		src, err := extractJSFunction(body, name)
		if err != nil {
			t.Fatalf("extract %s: %v", name, err)
		}
		sources = append(sources, src)
	}
	script := strings.Join(sources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const panel = { innerHTML: "" };
renderDoctorPanel({
  ok: false,
  checks: [
    { name: "workflow:<bad>", ok: false, detail: "<script>alert(1)</script>" },
    { name: "config.yaml", ok: true, detail: "/config/lassie/config.yaml" }
  ]
}, panel);
assert(panel.innerHTML.includes("Setup check failed"), "missing heading: " + panel.innerHTML);
assert(panel.innerHTML.includes("workflow:&lt;bad&gt;"), "failed name not escaped: " + panel.innerHTML);
assert(panel.innerHTML.includes("&lt;script&gt;alert(1)&lt;/script&gt;"), "failed detail not escaped: " + panel.innerHTML);
assert(!panel.innerHTML.includes("<script>"), "raw script tag in panel: " + panel.innerHTML);
assert((panel.innerHTML.match(/class="doctor-row"/g) || []).length === 1, "expected one failed row: " + panel.innerHTML);
assert(panel.innerHTML.includes("1 other checks passed."), "missing passed count: " + panel.innerHTML);

const errorPanel = { innerHTML: "" };
renderDoctorError("HTTP 500: <oops>", errorPanel);
assert(errorPanel.innerHTML.includes("Could not run the setup check: HTTP 500: &lt;oops&gt;"),
  "unexpected error panel: " + errorPanel.innerHTML);
`
	runDoctorNodeScript(t, script)
}

func TestUIDoctorFetchReport(t *testing.T) {
	body := uiSource(t)
	source, err := extractJSFunction(body, "fetchDoctorReport")
	if err != nil {
		t.Fatalf("extract fetchDoctorReport: %v", err)
	}
	script := source + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

async function expectReject(fetchImpl, wantMessage) {
  globalThis.fetch = fetchImpl;
  let caught = null;
  try {
    await fetchDoctorReport();
  } catch (err) {
    caught = err;
  }
  assert(caught, "expected rejection");
  assert(caught.message.includes(wantMessage),
    "error = " + JSON.stringify(caught.message) + ", want it to include " + JSON.stringify(wantMessage));
}

(async () => {
  let calledURL = "";
  let calledOpts = null;
  globalThis.fetch = async (url, opts) => {
    calledURL = url;
    calledOpts = opts;
    return {
      ok: true, status: 200,
      async json() { return { ok: true, checks: [{ name: "config.yaml", ok: true, detail: "/config" }] }; }
    };
  };
  const good = await fetchDoctorReport();
  assert(calledURL === "/v1/doctor", "URL = " + calledURL);
  assert(calledOpts && calledOpts.headers && calledOpts.headers.Accept === "application/json", "missing Accept header");
  assert(good.ok === true && good.checks.length === 1, "unexpected report " + JSON.stringify(good));

  globalThis.fetch = async () => ({
    ok: true, status: 200,
    async json() { return { ok: false, checks: [{ name: "workflow:broken", ok: false, detail: "bad" }] }; }
  });
  const failed = await fetchDoctorReport();
  assert(failed.ok === false && failed.checks[0].name === "workflow:broken", "unexpected failed report");

  await expectReject(async () => ({
    ok: false, status: 500,
    async json() { return { error: "x" }; }
  }), "HTTP 500: x");

  await expectReject(async () => { throw new Error("network down"); }, "network down");

  await expectReject(async () => ({
    ok: true, status: 200,
    async json() { throw new SyntaxError("bad json"); }
  }), "invalid response");

  await expectReject(async () => ({
    ok: true, status: 200,
    async json() { return { ok: true, checks: null }; }
  }), "invalid response");
})().catch(err => { console.error(err); process.exit(1); });
`
	runDoctorNodeScript(t, script)
}

func TestUIDoctorBootstrapGate(t *testing.T) {
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	dir, _ := copyUIModules(t)
	script := `import { pathToFileURL } from "node:url";

const [mode, mainPath, statePath] = process.argv.slice(2);
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const tick = (ms) => new Promise(resolve => setTimeout(resolve, ms));

const fetchCalls = [];
const eventSources = [];

function makeElement() {
  const classes = new Set();
  return {
    hidden: false, innerHTML: "", textContent: "", value: "", title: "",
    options: [], selectedIndex: -1, scrollTop: 0, scrollLeft: 0,
    dataset: {}, style: {},
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      toggle(c, force) {
        if (force === undefined) { if (classes.has(c)) classes.delete(c); else classes.add(c); }
        else if (force) classes.add(c); else classes.delete(c);
      },
      contains(c) { return classes.has(c); }
    },
    addEventListener() {}, removeEventListener() {},
    setAttribute() {}, removeAttribute() {},
    querySelectorAll() { return []; }, querySelector() { return null; },
    appendChild() {}, removeChild() {}, focus() {}, blur() {}, closest() { return null; }
  };
}
const elements = new Map();
function getElement(id) {
  if (!elements.has(id)) elements.set(id, makeElement());
  return elements.get(id);
}
globalThis.document = {
  documentElement: makeElement(),
  body: makeElement(),
  activeElement: null,
  title: "",
  getElementById(id) { return getElement(id); },
  querySelector() { return null; },
  querySelectorAll() { return []; },
  createElement() { return makeElement(); },
  addEventListener() {}, removeEventListener() {},
  execCommand() { return true; }
};

const listeners = {};
globalThis.window = {
  location: { hash: "#/", protocol: "http:", host: "localhost", href: "http://localhost/" },
  history: { replaceState() {}, pushState() {} },
  innerHeight: 800,
  addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
  removeEventListener() {}
};
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };
globalThis.setInterval = () => 0;
globalThis.clearInterval = () => {};
globalThis.WebSocket = function () {};
globalThis.ResizeObserver = function () { this.observe = () => {}; this.disconnect = () => {}; };

class EventSourceStub {
  constructor(url) { this.url = url; this.readyState = 0; eventSources.push(url); }
}
EventSourceStub.CONNECTING = 0;
EventSourceStub.OPEN = 1;
EventSourceStub.CLOSED = 2;
globalThis.EventSource = EventSourceStub;

const doctorReport = mode === "ok"
  ? { ok: true, checks: [{ name: "config.yaml", ok: true, detail: "/config" }] }
  : { ok: false, checks: [
      { name: "config.yaml", ok: true, detail: "/config" },
      { name: "workflow:broken", ok: false, detail: "step failed" }
    ] };

globalThis.fetch = (url, opts) => {
  fetchCalls.push({ url, opts });
  if (url === "/v1/doctor") {
    return Promise.resolve({
      ok: true, status: 200,
      async json() { return doctorReport; }
    });
  }
  return new Promise(() => {});
};

await import(pathToFileURL(mainPath).href);
await tick(50);

if (mode === "ok") {
  assert(fetchCalls.length >= 4, "expected doctor then board fetches, got " + JSON.stringify(fetchCalls.map(c => c.url)));
  assert(fetchCalls[0].url === "/v1/doctor", "first fetch must be /v1/doctor, got " + fetchCalls[0].url);
  const urls = fetchCalls.map(c => c.url);
  for (const expected of ["/v1/runs", "/v1/projects", "/v1/workflows"]) {
    assert(urls.includes(expected), "missing board fetch " + expected + " in " + JSON.stringify(urls));
  }
  assert(eventSources.includes("/v1/events/stream"), "event stream not opened: " + JSON.stringify(eventSources));
} else {
  assert(fetchCalls.length === 1 && fetchCalls[0].url === "/v1/doctor",
    "only /v1/doctor may be requested, got " + JSON.stringify(fetchCalls.map(c => c.url)));
  assert(eventSources.length === 0, "event stream must not open: " + JSON.stringify(eventSources));
  const board = getElement("board-view");
  assert(board.innerHTML.includes("Setup check failed"), "missing failure panel: " + board.innerHTML);
  assert(board.innerHTML.includes("workflow:broken") && board.innerHTML.includes("step failed"),
    "missing failed check row: " + board.innerHTML);
  for (const id of ["new-run-btn", "chat-btn", "projects-btn", "workflows-btn"]) {
    assert(getElement(id).hidden === true, id + " must be hidden");
  }
  const { state } = await import(pathToFileURL(statePath).href);
  assert(state.doctorFailed === true, "state.doctorFailed must be true");
  globalThis.window.location.hash = "#/workflows";
  const handlers = listeners["hashchange"] || [];
  assert(handlers.length > 0, "no hashchange handler registered");
  for (const handler of handlers) handler({});
  await tick(50);
  assert(fetchCalls.length === 1, "hashchange must not request while doctor failed: " + JSON.stringify(fetchCalls.map(c => c.url)));
  assert(eventSources.length === 0, "hashchange must not open the event stream");
}
process.exit(0);
`
	scriptPath := filepath.Join(dir, "doctor_gate.mjs")
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatalf("write gate script: %v", err)
	}
	for _, mode := range []string{"ok", "fail"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, nodePath, scriptPath, mode,
				filepath.Join(dir, "main.js"), filepath.Join(dir, "state.js"))
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("bootstrap gate %s failed: %v\n%s", mode, err, string(out))
			}
		})
	}
}
