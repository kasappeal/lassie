package httpapi_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestUIProjectsMarkup(t *testing.T) {
	body := uiBody(t)
	for _, want := range []string{
		`id="settings-view"`,
		`id="settings-tab-projects"`,
		`id="projects-view"`,
		`id="projects-page-kicker">Configuration</div>`,
		`id="projects-page-title">Projects</h1>`,
		`id="project-search-input"`,
		`id="new-project-btn"`,
		`id="project-name-modal"`,
		`id="project-confirm-modal"`,
		`id="project-editor"`,
		`id="project-revision"`,
		`id="project-allowlist-warning"`,
		`function parseHashRoute`,
		`PROJECTS_HASH`,
		`function projectHash`,
		`function projectHasUnsavedChanges`,
		`function saveProjectEditor`,
		`function refreshProjectRevision`,
		`(e.key === "s" || e.key === "S")`,
		`Changes apply to new submissions only.`,
		`Existing runs remain in the ledger.`,
		`placeholder="${escapeHTML(setupPlaceholder)}"`,
		`Built-in`,
		`projectWorktreeLabel`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body is missing %q", want)
		}
	}
	// No script running/testing control on project pages.
	for _, forbidden := range []string{"Run Script", "Test Script", "run-script", "test-script"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("project UI unexpectedly contains %q", forbidden)
		}
	}
}

func TestUIProjectsPagesHideBoardControls(t *testing.T) {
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
syncRouteVisibility({ kind: "projects", name: null });
assert(elements["board-page"].hidden === true, "projects route must hide #board-page");
assert(elements["header-tools"].hidden === true, "projects route must hide #header-tools");
assert(elements["view-close-btn"].hidden === false, "projects route must show #view-close-btn");
assert(elements["settings-view"].hidden === false, "projects route must show #settings-view");
assert(elements["chat-view"].hidden === true, "projects route must hide #chat-view");
assert(elements["projects-view"].hidden === false, "projects route must show #projects-view");
assert(elements["workflows-view"].hidden === true, "projects route must hide #workflows-view");
syncRouteVisibility({ kind: "project-detail", name: "alpha" });
assert(elements["projects-view"].hidden === false, "project detail route must show #projects-view");
assert(elements["board-page"].hidden === true, "project detail route must hide #board-page");
assert(elements["header-tools"].hidden === true, "project detail route must hide #header-tools");
assert(elements["view-close-btn"].hidden === false, "project detail route must show #view-close-btn");
syncRouteVisibility({ kind: "workflows", name: null });
assert(elements["workflows-view"].hidden === false, "workflows route must show #workflows-view");
assert(elements["projects-view"].hidden === true, "workflows route must hide #projects-view");
syncRouteVisibility({ kind: "board", name: null });
assert(elements["board-page"].hidden === false, "board route must show #board-page");
assert(elements["header-tools"].hidden === false, "board route must show #header-tools");
assert(elements["view-close-btn"].hidden === true, "board route must hide #view-close-btn");
assert(elements["settings-view"].hidden === true, "board route must hide #settings-view");
assert(elements["projects-view"].hidden === true, "board route must hide #projects-view");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("Projects route visibility JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIProjectsHashRoutes(t *testing.T) {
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
assert(parseHashRoute("#/settings/projects").kind === "projects", "#/settings/projects is catalog");
assert(parseHashRoute("#/projects").kind === "projects", "#/projects legacy is catalog");
const detail = parseHashRoute("#/settings/projects/team%20alpha");
assert(detail.kind === "project-detail" && detail.name === "team alpha", "#/settings/projects/<name> is detail");
const legacyDetail = parseHashRoute("#/projects/team%20alpha");
assert(legacyDetail.kind === "project-detail" && legacyDetail.name === "team alpha", "#/projects/<name> legacy is detail");
assert(routeHash({ kind: "projects" }) === "#/settings/projects", "projects route hash");
assert(routeHash({ kind: "project-detail", name: "quick fix" }) === "#/settings/projects/quick%20fix", "project detail route hash");
assert(parseHashRoute("#/workflows").kind === "workflows", "workflows legacy route still parses");
assert(parseHashRoute("#/").kind === "board", "board route still works");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("project hash route JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIProjectsStaleSaveRefreshesRevision(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	fnSource, err := extractJSFunction(body, "refreshProjectRevision")
	if err != nil {
		t.Fatalf("extract refreshProjectRevision: %v", err)
	}
	script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
let requested = "";
global.fetch = async (url) => {
  requested = url;
  return {
    ok: true,
    async json() {
      return {
        revision: "fresh-rev",
        modified: "2026-10-30T12:00:00Z",
        diagnostics: ["d"],
        allowlist_details: [{ name: "quick-fix", description: "Fix" }],
        inherited_defaults: { setup_script: "/setup", step_script: "/step", teardown_script: "/teardown", coordinator: "", worktree: "auto" }
      };
    }
  };
};
(async () => {
  const editor = { name: "team alpha", revision: "stale-rev", modified: "old", diagnostics: [], allowlist_details: [], inherited_defaults: {} };
  const ok = await refreshProjectRevision(editor);
  assert(ok === true, "refreshProjectRevision should succeed");
  assert(requested === "/v1/projects/team%20alpha", "unexpected request url " + requested);
  assert(editor.revision === "fresh-rev", "revision not refreshed: " + editor.revision);
  assert(editor.modified === "2026-10-30T12:00:00Z", "modified not refreshed");
  assert(editor.diagnostics[0] === "d", "diagnostics not refreshed");
  assert(editor.allowlist_details[0].name === "quick-fix", "allowlist_details not refreshed");
  assert(editor.inherited_defaults.setup_script === "/setup", "inherited defaults not refreshed");
})().catch(err => { console.error(err); process.exit(1); });
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("project revision refresh JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIProjectsListAndEditorRendering(t *testing.T) {
	body := uiBody(t)
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	var fnSources []string
	for _, fnName := range []string{
		"escapeHTML", "projectWorktreeLabel", "projectWorkflowCatalogItems",
		"projectAllowlistWarnings", "projectFieldErrorHTML", "buildProjectCoordinatorOptionsHTML",
		"buildProjectAllowlistOptionsHTML", "projectEditorHTML", "makeProjectEditorFromData",
		"projectCoordinatorNames",
	} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			// escapeHTML may be extracted with nested braces; fall back to a stub.
			if fnName == "escapeHTML" {
				fnSources = append(fnSources, "function escapeHTML(v){return String(v==null?'':v).replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;').replace(/\"/g,'&quot;').replace(/'/g,'&#39;');}")
				continue
			}
			t.Fatalf("extract %s: %v", fnName, err)
		}
		fnSources = append(fnSources, src)
	}
	script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const state = {
  projects: [{ name: "alpha", coordinator: "lead" }],
  projectCatalog: [],
  workflows: [{ name: "quick-fix", description: "Fix a task" }, { name: "nodesc", description: "" }]
};
const editor = makeProjectEditorFromData({
  name: "alpha",
  path: "/projects/alpha",
  worktree: "never",
  coordinator: "lead",
  allowlist: ["quick-fix", "nodesc", "missing"],
  setup_script: "scripts/setup.sh",
  inherited_defaults: { setup_script: "/defaults/setup.sh", step_script: "/defaults/step.sh", teardown_script: "", coordinator: "", worktree: "auto" },
  allowlist_details: [{ name: "quick-fix", description: "Fix a task" }],
  diagnostics: ["path missing"],
  active_runs: 3,
  revision: "rev-1",
  config_path: "/config/config.yaml"
}, false);
const html = projectEditorHTML(editor);
assert(html.includes("Changes apply to new submissions only."), "missing save note");
assert(!html.includes("Existing runs"), "delete warning belongs in confirm modal, not editor");
assert(html.includes('placeholder="/defaults/setup.sh"'), "missing inherited setup placeholder");
assert(html.includes("Built-in"), "coordinator select missing Built-in");
assert(html.includes("lead"), "coordinator select missing registered coordinator");
assert(html.includes("disabled"), "existing project name should be disabled");
const warnings = projectAllowlistWarnings(editor).join(" ");
assert(warnings.includes("nodesc") && warnings.includes("no description"), "missing no-description warning: " + warnings);
assert(warnings.includes("missing") && warnings.includes("not in the catalog"), "missing unknown-workflow warning: " + warnings);
const newEditor = makeProjectEditorFromData({ name: "new-one" }, true);
const newHtml = projectEditorHTML(newEditor);
assert(!newHtml.match(/id="project-detail-name"[^>]*disabled/), "new project name must be editable");
assert(!newHtml.includes("data-project-action=\"delete\""), "new project must not show delete");
`
	cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("project rendering JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIProjectsUsesExtendedPayload(t *testing.T) {
	body := uiBody(t)
	for _, want := range []string{
		`/v1/projects/${encodeURIComponent(name)}`,
		`/v1/projects/${encodeURIComponent(editor.name)}?revision=`,
		`allowlist_details`,
		`inherited_defaults`,
		`active_runs`,
		`config_path`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body is missing %q", want)
		}
	}
}
