package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func uiBody(t *testing.T) string {
	t.Helper()
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", recorder.Code)
	}
	return recorder.Body.String()
}

func TestUIWorkflowPagesMarkup(t *testing.T) {
	body := uiBody(t)
	for _, want := range []string{
		`id="workflows-btn"`,
		`role="menuitem"`,
		`<span>Workflows</span>`,
		`id="workflows-view"`,
		`id="workflow-search-input"`,
		`id="new-workflow-btn"`,
		`id="workflow-name-modal"`,
		`id="workflow-confirm-modal"`,
		`id="workflow-editor"`,
		`id="workflow-step-panel"`,
		`const WORKFLOW_NAME_PATTERN`,
		`function parseHashRoute`,
		`#/workflows`,
		`window.addEventListener("hashchange", handleHashChange)`,
		`window.addEventListener("beforeunload"`,
		`function workflowHasUnsavedChanges`,
		`function saveWorkflowEditor`,
		`(e.key === "s" || e.key === "S")`,
		`Changes apply to new runs only.`,
		`workflow-step-prompt-highlight`,
		`workflow-validation-summary`,
		`Harness params`,
		`data-workflow-field="harness_params"`,
		`function workflowHarnessParamsFromText`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body is missing %q", want)
		}
	}
}

func TestUIWorkflowPagesHideBoardControls(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	fnSource, err := extractJSFunction(body, "syncRouteVisibility")
	if err != nil {
		t.Fatalf("extract syncRouteVisibility: %v", err)
	}
	script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const elements = {
  "board-view": { hidden: false },
  "workflows-view": { hidden: true },
  "project-filter": { hidden: false },
  "board-search": { hidden: false },
  "new-run-btn": { hidden: false }
};
const document = {
  getElementById(id) { return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null; }
};
syncRouteVisibility({ kind: "workflows", name: null });
assert(elements["board-view"].hidden === true, "workflows route must hide #board-view");
assert(elements["workflows-view"].hidden === false, "workflows route must show #workflows-view");
for (const id of ["project-filter", "board-search", "new-run-btn"]) {
  assert(elements[id].hidden === true, "workflows route must hide #" + id);
}
syncRouteVisibility({ kind: "workflow-detail", name: "quick-fix" });
assert(elements["board-view"].hidden === true, "detail route must hide #board-view");
assert(elements["workflows-view"].hidden === false, "detail route must show #workflows-view");
assert(elements["project-filter"].hidden === true, "detail route must hide #project-filter");
syncRouteVisibility({ kind: "board", name: null });
assert(elements["board-view"].hidden === false, "board route must show #board-view");
assert(elements["workflows-view"].hidden === true, "board route must hide #workflows-view");
for (const id of ["project-filter", "board-search", "new-run-btn"]) {
  assert(elements[id].hidden === false, "board route must show #" + id);
}
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow route visibility JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowHashRoutes(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	var fnSources []string
	for _, fnName := range []string{"parseHashRoute", "routeHash"} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			t.Fatalf("extract %s: %v", fnName, err)
		}
		fnSources = append(fnSources, src)
	}
	script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
assert(parseHashRoute("").kind === "board", "empty hash is board");
assert(parseHashRoute("#/").kind === "board", "#/ is board");
assert(parseHashRoute("#/workflows").kind === "workflows", "#/workflows is catalog");
const detail = parseHashRoute("#/workflows/quick-fix");
assert(detail.kind === "workflow-detail" && detail.name === "quick-fix", "#/workflows/<name> is detail");
assert(parseHashRoute("#/workflows/a%20b").name === "a b", "detail name is decoded");
assert(routeHash({ kind: "workflows" }) === "#/workflows", "catalog route hash");
assert(routeHash({ kind: "workflow-detail", name: "quick-fix" }) === "#/workflows/quick-fix", "detail route hash");
assert(routeHash({ kind: "board" }) === "#/", "board route hash");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow hash route JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowStaleSaveRefreshesRevision(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	fnSource, err := extractJSFunction(body, "refreshWorkflowRevision")
	if err != nil {
		t.Fatalf("extract refreshWorkflowRevision: %v", err)
	}
	script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
let requested = "";
global.fetch = async (url) => {
  requested = url;
  return {
    ok: true,
    async json() {
      return { revision: "fresh-rev", modified: "2026-10-30T12:00:00Z", diagnostics: ["d"], allowing_projects: ["project"] };
    }
  };
};
(async () => {
  const editor = { name: "quick fix", revision: "stale-rev", modified: "old", diagnostics: [], allowing_projects: [] };
  const ok = await refreshWorkflowRevision(editor);
  assert(ok === true, "refreshWorkflowRevision should succeed");
  assert(requested === "/v1/workflows/quick%20fix", "unexpected request url " + requested);
  assert(editor.revision === "fresh-rev", "revision not refreshed: " + editor.revision);
  assert(editor.modified === "2026-10-30T12:00:00Z", "modified not refreshed");
  assert(editor.diagnostics[0] === "d", "diagnostics not refreshed");
  assert(editor.allowing_projects[0] === "project", "allowing_projects not refreshed");
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow revision refresh JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowStepDuplicateRouting(t *testing.T) {
	body := uiBody(t)
	for _, want := range []string{
		`data-workflow-action="duplicate-workflow">Duplicate as new</button>`,
		`data-workflow-action="duplicate-step" data-path="${escapeHTML(path)}" title="Duplicate step">Duplicate</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body is missing %q", want)
		}
	}
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	var fnSources []string
	for _, fnName := range []string{"cloneWorkflowStep", "collectStepIDs", "getStepAtPath", "duplicateWorkflowStep", "markWorkflowDirty", "handleWorkflowAction"} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			t.Fatalf("extract %s: %v", fnName, err)
		}
		fnSources = append(fnSources, src)
	}
	script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const state = {
  workflowEditor: {
    steps: [
      { id: "review", type: "agent", harness: "herdr", model: "gpt", thinking: "high", prompt: "Review {{ task.input }}", prompt_file: "", title: "", message: "", run: "", max_attempts: 2, steps: [] },
      { id: "review-copy", type: "command", harness: "", model: "", thinking: "", prompt: "", prompt_file: "", title: "", message: "", run: "echo hi", max_attempts: 1, steps: [] }
    ],
    selectedStepPath: "0",
    dirty: false,
    serverErrors: ["old"]
  }
};
let workflowDuplicated = false;
function duplicateCurrentWorkflow() { workflowDuplicated = true; }
function renderWorkflowDetailBody() {}
handleWorkflowAction("duplicate-workflow", { dataset: {} });
assert(workflowDuplicated === true, "duplicate-workflow must dispatch to duplicateCurrentWorkflow");
assert(state.workflowEditor.steps.length === 2, "duplicate-workflow must not duplicate a step");
workflowDuplicated = false;
handleWorkflowAction("duplicate-step", { dataset: { path: "0" } });
assert(workflowDuplicated === false, "duplicate-step must not open the whole-workflow duplicate modal");
assert(state.workflowEditor.steps.length === 3, "duplicate-step must insert one copied step");
const original = state.workflowEditor.steps[0];
const copy = state.workflowEditor.steps[1];
assert(copy !== original, "duplicated step must be a copy");
assert(copy.id === "review-copy-2", "duplicated step id must be adjusted past existing ids: " + copy.id);
for (const field of ["type", "harness", "model", "thinking", "prompt", "prompt_file", "title", "message", "run", "max_attempts"]) {
  assert(copy[field] === original[field], "duplicated step field " + field + " does not match original");
}
assert(state.workflowEditor.selectedStepPath === "1", "duplicated step must be selected");
assert(state.workflowEditor.dirty === true, "duplication must mark editor dirty");
assert(state.workflowEditor.serverErrors.length === 0, "duplication must clear stale server errors");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow step duplicate routing JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowEditorEditsHarnessParams(t *testing.T) {
	body := uiBody(t)
	panelSource, err := extractJSFunction(body, "workflowStepPanelHTML")
	if err != nil {
		t.Fatalf("extract workflowStepPanelHTML: %v", err)
	}
	if count := strings.Count(panelSource, `data-workflow-field="harness_params"`); count != 1 {
		t.Fatalf("workflowStepPanelHTML has %d harness_params fields, want 1", count)
	}
	agentBranch := strings.Index(panelSource, `if (type === "agent") {`)
	thinking := strings.Index(panelSource, `data-workflow-field="thinking"`)
	harnessParams := strings.Index(panelSource, `data-workflow-field="harness_params"`)
	agentMaxAttempts := strings.Index(panelSource[agentBranch:], "${maxAttemptsField}")
	if agentMaxAttempts >= 0 {
		agentMaxAttempts += agentBranch
	}
	commandBranch := strings.Index(panelSource, `else if (type === "command")`)
	if agentBranch < 0 || thinking < 0 || agentMaxAttempts < 0 || commandBranch < 0 {
		t.Fatalf("workflowStepPanelHTML missing expected agent/command markers")
	}
	if !(agentBranch < thinking && thinking < harnessParams && harnessParams < agentMaxAttempts && harnessParams < commandBranch) {
		t.Fatalf("harness_params field placement wrong: agent=%d thinking=%d harness=%d maxAttempts=%d command=%d", agentBranch, thinking, harnessParams, agentMaxAttempts, commandBranch)
	}

	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	var fnSources []string
	for _, fnName := range []string{
		"cloneWorkflowStep", "workflowHarnessParamsText", "workflowHarnessParamsFromText",
		"getStepAtPath", "markWorkflowDirty", "handleWorkflowFieldEdit", "buildWorkflowStepPayload",
		"escapeHTML", "stepBarePath", "stepFieldPath", "workflowFieldErrorHTML",
		"workflowTypeOptionsHTML", "workflowStepPanelHTML",
	} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			t.Fatalf("extract %s: %v", fnName, err)
		}
		fnSources = append(fnSources, src)
	}
	script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const WORKFLOW_THINKING_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];
const renderComposerMarkdownHTML = text => String(text || "");
let pipelineRenders = 0;
let validationUpdates = 0;
function renderWorkflowPipeline() { pipelineRenders++; }
function updateWorkflowValidationUI() { validationUpdates++; }
function renderWorkflowDetailBody() {}

assert(workflowHarnessParamsText(["--x", "y"]) === "--x\ny", "list maps to newline text");
assert(workflowHarnessParamsText(null) === "", "null maps to empty text");
assert(workflowHarnessParamsText([]) === "", "empty list maps to empty text");
assert(JSON.stringify(workflowHarnessParamsFromText("  --a \n\n b  \r\n")) === '["--a","b"]', "text splits, trims, drops empty lines");
assert(workflowHarnessParamsFromText("   \n\t\r\n") === null, "whitespace-only text maps to null");

const other = cloneWorkflowStep({ id: "other", type: "agent", prompt: "Other", harness_params: ["--keep"] });
const editing = cloneWorkflowStep({ id: "review", type: "agent", prompt: "Review", harness_params: ["--old"] });
const state = {
  workflowEditor: {
    steps: [editing, other],
    selectedStepPath: "0",
    dirty: false,
    serverErrors: [{ field: "steps[0].harness_params", message: "stale" }]
  }
};

handleWorkflowFieldEdit({ dataset: { workflowField: "harness_params" }, value: "  --a \n\n b  \r\n" });
assert(JSON.stringify(editing.harness_params) === '["--a","b"]', "edit sets list: " + JSON.stringify(editing.harness_params));
assert(state.workflowEditor.dirty === true, "edit must mark editor dirty");
assert(state.workflowEditor.serverErrors.length === 0, "edit must clear stale server errors");
assert(pipelineRenders === 1 && validationUpdates === 1, "edit must refresh pipeline and validation without full panel re-render");
assert(JSON.stringify(other.harness_params) === '["--keep"]', "other step must not be affected");
assert(JSON.stringify(buildWorkflowStepPayload(editing).harness_params) === '["--a","b"]', "payload carries edited list");

handleWorkflowFieldEdit({ dataset: { workflowField: "harness_params" }, value: " \n\t\r\n" });
assert(editing.harness_params === null, "empty text maps to null: " + JSON.stringify(editing.harness_params));
assert(!("harness_params" in buildWorkflowStepPayload(editing)), "empty text must not send harness_params");

const untouched = cloneWorkflowStep({ id: "keep-empty", type: "agent", prompt: "Keep", harness_params: [] });
const untouchedState = {
  workflowEditor: { steps: [untouched], selectedStepPath: "0", dirty: false, serverErrors: [] }
};
assert(JSON.stringify(buildWorkflowStepPayload(untouchedState.workflowEditor.steps[0]).harness_params) === "[]", "untouched [] stays [] and stays in payload");

const panels = {
  agent: { id: "a", type: "agent", prompt: "Do it", harness_params: ["--x"] },
  command: { id: "c", type: "command", run: "echo hi", max_attempts: 1 },
  approval: { id: "p", type: "approval", title: "OK?", message: "Proceed", max_attempts: 1 },
  parallel: { id: "g", type: "parallel", steps: [], max_attempts: 0 }
};
for (const [type, step] of Object.entries(panels)) {
  const html = workflowStepPanelHTML({ steps: [step], selectedStepPath: "0" });
  const hasField = html.includes('data-workflow-field="harness_params"');
  assert(hasField === (type === "agent"), type + " panel harness_params visibility wrong: " + hasField);
  if (type === "agent") {
    assert(html.includes("Harness params"), "agent panel must label Harness params");
    assert(html.includes("One launch argument per line"), "agent panel must show hint");
    assert(html.includes("--x"), "agent panel must show existing params");
    assert(html.includes('data-error-field="steps[0].harness_params"'), "agent panel must show field error slot");
  }
}
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow harness_params editor JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowEditorKeepsHarnessParams(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	var fnSources []string
	for _, fnName := range []string{"cloneWorkflowStep", "normalizeWorkflowStepForType", "buildWorkflowStepPayload"} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			t.Fatalf("extract %s: %v", fnName, err)
		}
		fnSources = append(fnSources, src)
	}
	script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const loaded = cloneWorkflowStep({ id: "review", type: "agent", prompt: "Review", harness_params: ["--x", "y"] });
const payload = buildWorkflowStepPayload(loaded);
assert(JSON.stringify(payload.harness_params) === '["--x","y"]', "an agent step must send back its harness_params: " + JSON.stringify(payload));
const cleared = buildWorkflowStepPayload(cloneWorkflowStep({ id: "fix", type: "agent", prompt: "Fix", harness_params: [] }));
assert(Array.isArray(cleared.harness_params) && cleared.harness_params.length === 0, "an explicit empty list must survive");
const inherited = buildWorkflowStepPayload(cloneWorkflowStep({ id: "check", type: "agent", prompt: "Check", harness_params: null }));
assert(!("harness_params" in inherited), "a step without params must not send any");
const switched = cloneWorkflowStep({ id: "test", type: "agent", prompt: "Test", harness_params: ["--x"] });
switched.type = "command";
normalizeWorkflowStepForType(switched, false);
assert(switched.harness_params === null, "switching to a command step must clear harness_params");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow harness_params JS check failed: %v\n%s", err, string(out))
	}
}
