package httpapi_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func uiBody(t *testing.T) string {
	t.Helper()
	return uiSource(t)
}

func TestUIWorkflowPagesMarkup(t *testing.T) {
	body := uiBody(t)
	for _, want := range []string{
		`id="settings-view"`,
		`id="settings-tab-workflows"`,
		`id="workflows-view"`,
		`id="workflow-search-input"`,
		`id="new-workflow-btn"`,
		`id="workflow-name-modal"`,
		`id="workflow-confirm-modal"`,
		`id="workflow-editor"`,
		`id="workflow-step-panel"`,
		`const WORKFLOW_NAME_PATTERN`,
		`function parseHashRoute`,
		`WORKFLOWS_HASH`,
		`function workflowHash`,
		`window.addEventListener("hashchange", handleHashChange)`,
		`window.addEventListener("beforeunload"`,
		`function workflowHasUnsavedChanges`,
		`function saveWorkflowEditor`,
		`(e.key === "s" || e.key === "S")`,
		`Changes apply to new runs only.`,
		`workflow-step-prompt-highlight`,
		`workflow-validation-summary`,
		`Harness profile`,
		`data-workflow-field="harness"`,
		`function workflowHarnessOptionsHTML`,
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
	if strings.Contains(fnSource, "board-search") {
		t.Error("syncRouteVisibility must not toggle the legacy board-search control")
	}
	script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const ids = ["board-page", "board-view", "header-tools", "view-close-btn", "settings-view", "chat-view", "projects-view", "workflows-view"];
const elements = {};
for (const id of ids) elements[id] = { hidden: false };
const document = {
  getElementById(id) { return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null; }
};
syncRouteVisibility({ kind: "workflows", name: null });
assert(elements["board-page"].hidden === true, "workflows route must hide #board-page");
assert(elements["header-tools"].hidden === true, "workflows route must hide #header-tools");
assert(elements["view-close-btn"].hidden === false, "workflows route must show #view-close-btn");
assert(elements["settings-view"].hidden === false, "workflows route must show #settings-view");
assert(elements["chat-view"].hidden === true, "workflows route must hide #chat-view");
assert(elements["workflows-view"].hidden === false, "workflows route must show #workflows-view");
assert(elements["projects-view"].hidden === true, "workflows route must hide #projects-view");
syncRouteVisibility({ kind: "workflow-detail", name: "quick-fix" });
assert(elements["board-page"].hidden === true, "detail route must hide #board-page");
assert(elements["workflows-view"].hidden === false, "detail route must show #workflows-view");
assert(elements["header-tools"].hidden === true, "detail route must hide #header-tools");
assert(elements["view-close-btn"].hidden === false, "detail route must show #view-close-btn");
syncRouteVisibility({ kind: "board", name: null });
assert(elements["board-page"].hidden === false, "board route must show #board-page");
assert(elements["header-tools"].hidden === false, "board route must show #header-tools");
assert(elements["view-close-btn"].hidden === true, "board route must hide #view-close-btn");
assert(elements["settings-view"].hidden === true, "board route must hide #settings-view");
assert(elements["workflows-view"].hidden === true, "board route must hide #workflows-view");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Workflow route visibility JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowHashRoutes(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	var fnSources []string
	for _, fnName := range []string{"parseSettingsRoute", "parseHashRoute", "routeHash"} {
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
assert(parseHashRoute("#/settings/workflows").kind === "workflows", "#/settings/workflows is catalog");
assert(parseHashRoute("#/workflows").kind === "workflows", "#/workflows legacy is catalog");
const detail = parseHashRoute("#/settings/workflows/quick-fix");
assert(detail.kind === "workflow-detail" && detail.name === "quick-fix", "#/settings/workflows/<name> is detail");
const legacyDetail = parseHashRoute("#/workflows/quick-fix");
assert(legacyDetail.kind === "workflow-detail" && legacyDetail.name === "quick-fix", "#/workflows/<name> legacy is detail");
assert(parseHashRoute("#/settings/workflows/a%20b").name === "a b", "detail name is decoded");
assert(routeHash({ kind: "workflows" }) === "#/settings/workflows", "catalog route hash");
assert(routeHash({ kind: "workflow-detail", name: "quick-fix" }) === "#/settings/workflows/quick-fix", "detail route hash");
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
      { id: "review", type: "agent", harness: "claude-sonnet", prompt: "Review {{ task.input }}", prompt_file: "", title: "", message: "", run: "", max_attempts: 2, steps: [] },
      { id: "review-copy", type: "command", harness: "", prompt: "", prompt_file: "", title: "", message: "", run: "echo hi", max_attempts: 1, steps: [] }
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
for (const field of ["type", "harness", "prompt", "prompt_file", "title", "message", "run", "max_attempts"]) {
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

func TestUIWorkflowEditorHarnessProfileDropdown(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	src, err := extractJSFunction(body, "workflowHarnessOptionsHTML")
	if err != nil {
		t.Fatalf("extract workflowHarnessOptionsHTML: %v", err)
	}
	script := `
const escapeHTML = v => String(v);
const state = { harnessProfiles: { default: "pi-deepseek", harnesses: [{ name: "claude-sonnet" }, { name: "pi-deepseek" }] } };
` + src + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const none = workflowHarnessOptionsHTML("");
assert(none.includes('<option value="" selected>default (pi-deepseek)</option>'), "empty value selects the default: " + none);
assert(none.includes('>claude-sonnet</option>') && none.includes('>pi-deepseek</option>'), "lists the profiles: " + none);
const picked = workflowHarnessOptionsHTML("claude-sonnet");
assert(picked.includes('<option value="claude-sonnet" selected>'), "selects the step's profile: " + picked);
const unknown = workflowHarnessOptionsHTML("old-profile");
assert(unknown.includes('value="old-profile" selected>old-profile (not available)'), "keeps an unlisted value selectable: " + unknown);
state.harnessProfiles = null;
assert(workflowHarnessOptionsHTML("").includes('>default</option>'), "works before the profiles load");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("harness dropdown JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIWorkflowEditorKeepsHarnessProfile(t *testing.T) {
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
const loaded = cloneWorkflowStep({ id: "review", type: "agent", prompt: "Review", harness: "claude-sonnet" });
const payload = buildWorkflowStepPayload(loaded);
assert(payload.harness === "claude-sonnet", "an agent step must send back its harness profile: " + JSON.stringify(payload));
assert(!("model" in payload) && !("thinking" in payload) && !("harness_params" in payload), "removed fields must not be sent: " + JSON.stringify(payload));
const switched = cloneWorkflowStep({ id: "test", type: "agent", prompt: "Test", harness: "claude-sonnet" });
switched.type = "command";
normalizeWorkflowStepForType(switched, false);
assert(switched.harness === "", "switching to a command step must clear the harness profile");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("workflow harness profile JS check failed: %v\n%s", err, string(out))
	}
}
