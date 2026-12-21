package httpapi_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestUISettingsRoutesAndTabs(t *testing.T) {
	body := uiBody(t)

	// Tab strip markup: five links in the same order as SETTINGS_TABS.
	tabsStart := strings.Index(body, `<nav id="settings-tabs"`)
	tabsEnd := tabsStart + strings.Index(body[tabsStart:], `</nav>`)
	if tabsStart < 0 || tabsEnd < 0 {
		t.Fatal("GET / body missing #settings-tabs")
	}
	tabsHTML := body[tabsStart:tabsEnd]
	tabDefs := []struct{ id, href, label string }{
		{"settings-tab-projects", "#/settings/projects", "Projects"},
		{"settings-tab-workflows", "#/settings/workflows", "Workflows"},
		{"settings-tab-ui", "#/settings/ui", "UI"},
		{"settings-tab-terminal", "#/settings/terminal", "Terminal"},
		{"settings-tab-keybindings", "#/settings/keybindings", "Keybindings"},
	}
	prev := -1
	for _, tab := range tabDefs {
		want := `<a id="` + tab.id + `" class="settings-tab" href="` + tab.href + `">` + tab.label + `</a>`
		idx := strings.Index(tabsHTML, want)
		if idx < 0 {
			t.Errorf("#settings-tabs missing %s", want)
		}
		if idx <= prev {
			t.Errorf("tab %s out of order", tab.id)
		}
		prev = idx
	}
	settingsStart := strings.Index(body, `<div id="settings-view"`)
	settingsEnd := strings.Index(body, `<div id="chat-view"`)
	if settingsStart < 0 || settingsEnd < 0 {
		t.Fatal("GET / body missing #settings-view or #chat-view")
	}
	settingsHTML := body[settingsStart:settingsEnd]
	for _, want := range []string{`id="projects-view"`, `id="workflows-view"`, `id="settings-ui-panel"`, `id="settings-terminal-panel"`, `id="settings-keybindings-panel"`} {
		if !strings.Contains(settingsHTML, want) {
			t.Errorf("#settings-view missing %s", want)
		}
	}

	// Source assertions on hash usage.
	if strings.Contains(body, `"#/projects`) || strings.Contains(body, `"#/workflows`) {
		t.Error("UI source still has old #/projects or #/workflows string literals")
	}
	for _, want := range []string{
		`export const PROJECTS_HASH = "#/settings/projects";`,
		`export const WORKFLOWS_HASH = "#/settings/workflows";`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("UI source missing %q", want)
		}
	}
	if !strings.Contains(body, "document.getElementById(\"settings-btn\").addEventListener(\"click\", () => {\n    navigateHash(\"#/settings/projects\");\n  });") {
		t.Error("gear button click handler must navigate to #/settings/projects")
	}
	projectsJS := uiFile(t, "projects.js")
	for _, want := range []string{"PROJECTS_HASH", "projectHash"} {
		if !strings.Contains(projectsJS, want) {
			t.Errorf("projects.js does not use %s", want)
		}
	}
	workflowsJS := uiFile(t, "workflows.js")
	for _, want := range []string{"WORKFLOWS_HASH", "workflowHash"} {
		if !strings.Contains(workflowsJS, want) {
			t.Errorf("workflows.js does not use %s", want)
		}
	}

	var fnSources []string
	for _, fnName := range []string{"projectHash", "workflowHash", "parseSettingsRoute", "parseHashRoute", "routeHash", "canonicalHash", "canonicalizeLocationHash", "handleHashChange"} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			t.Fatalf("extract %s: %v", fnName, err)
		}
		fnSources = append(fnSources, src)
	}
	tabsConst, err := extractJSConstArray(body, "SETTINGS_TABS")
	if err != nil {
		t.Fatalf("extract SETTINGS_TABS: %v", err)
	}
	tabFloor, err := extractJSFunction(body, "settingsTabForKind")
	if err != nil {
		t.Fatalf("extract settingsTabForKind: %v", err)
	}
	renderSettings, err := extractJSFunction(body, "renderSettingsView")
	if err != nil {
		t.Fatalf("extract renderSettingsView: %v", err)
	}
	script := `const PROJECTS_HASH = "#/settings/projects";
const WORKFLOWS_HASH = "#/settings/workflows";
` + tabsConst + "\n" + tabFloor + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
assert(projectHash("my proj") === "#/settings/projects/my%20proj", "projectHash encodes name");
assert(projectHash("") === "#/settings/projects/", "projectHash empty name");
assert(workflowHash("my wf") === "#/settings/workflows/my%20wf", "workflowHash encodes name");

// Route/canonicalisation table: canonical, legacy, empty names, unknown settings and trailing junk.
const samples = [
  ["#/settings/projects", "projects", null, "#/settings/projects"],
  ["#/settings/projects/", "projects", null, "#/settings/projects"],
  ["#/settings/projects/my%20proj", "project-detail", "my proj", "#/settings/projects/my%20proj"],
  ["#/settings/workflows", "workflows", null, "#/settings/workflows"],
  ["#/settings/workflows/", "workflows", null, "#/settings/workflows"],
  ["#/settings/workflows/my%20wf", "workflow-detail", "my wf", "#/settings/workflows/my%20wf"],
  ["#/settings/ui", "settings-ui", null, "#/settings/ui"],
  ["#/settings/ui/junk/extra", "settings-ui", null, "#/settings/ui"],
  ["#/settings/terminal", "settings-terminal", null, "#/settings/terminal"],
  ["#/settings/terminal/junk", "settings-terminal", null, "#/settings/terminal"],
  ["#/settings/keybindings", "settings-keybindings", null, "#/settings/keybindings"],
  ["#/settings/keybindings/junk", "settings-keybindings", null, "#/settings/keybindings"],
  ["#/settings", "projects", null, "#/settings/projects"],
  ["#/settings/", "projects", null, "#/settings/projects"],
  ["#/settings/nope", "projects", null, "#/settings/projects"],
  ["#/projects", "projects", null, "#/settings/projects"],
  ["#/projects/", "projects", null, "#/settings/projects"],
  ["#/projects/my%20proj", "project-detail", "my proj", "#/settings/projects/my%20proj"],
  ["#/workflows", "workflows", null, "#/settings/workflows"],
  ["#/workflows/", "workflows", null, "#/settings/workflows"],
  ["#/workflows/my%20wf", "workflow-detail", "my wf", "#/settings/workflows/my%20wf"],
  ["#/chat/my%20proj", "chat-terminal", "my proj", "#/chat/my%20proj"],
  ["#/", "board", null, "#/"]
];
for (const [hash, kind, name, canonical] of samples) {
  const route = parseHashRoute(hash);
  assert(route.kind === kind, hash + " kind: got " + route.kind + " want " + kind);
  assert((route.name || null) === name, hash + " name: got " + route.name + " want " + name);
  assert(routeHash(route) === canonical, hash + " routeHash: got " + routeHash(route) + " want " + canonical);
  assert(canonicalHash(hash) === canonical, hash + " canonicalHash: got " + canonicalHash(hash) + " want " + canonical);
  assert(routeHash(parseHashRoute(hash)) === canonicalHash(hash), hash + " round trip");
}
assert(canonicalHash("#/unknown") === "#/unknown", "non-settings non-legacy hash unchanged");
assert(canonicalHash("#") === "#/", "bare # canonicalises to #/");

assert(JSON.stringify(SETTINGS_TABS.map(t => t.key)) === JSON.stringify(["projects", "workflows", "ui", "terminal", "keybindings"]), "SETTINGS_TABS order");
assert(JSON.stringify(SETTINGS_TABS.map(t => t.hash)) === JSON.stringify(["#/settings/projects", "#/settings/workflows", "#/settings/ui", "#/settings/terminal", "#/settings/keybindings"]), "SETTINGS_TABS hashes");
const kinds = ["projects", "project-detail", "workflows", "workflow-detail", "settings-ui", "settings-terminal", "settings-keybindings"];
const expectedKeys = ["projects", "projects", "workflows", "workflows", "ui", "terminal", "keybindings"];
kinds.forEach((kind, i) => assert(settingsTabForKind(kind) === expectedKeys[i], "settingsTabForKind(" + kind + ")"));

// handleHashChange canonicalisation and dirty-edit guard.
let currentHash = "#/";
const replaceCalls = [];
const hashSets = [];
const rendered = [];
const confirmCalls = [];
let dirtyWorkflow = false;
let dirtyProject = false;
const window = {
  history: { replaceState(_a, _b, url) { replaceCalls.push(url); currentHash = url; } },
  location: {
    get hash() { return currentHash; },
    set hash(value) { currentHash = value; hashSets.push(value); }
  }
};
const state = { appliedHash: "#/", workflowEditor: null, projectEditor: null };
function currentLocationHash() { return (window.location && window.location.hash) || "#/"; }
function workflowHasUnsavedChanges() { return dirtyWorkflow; }
function projectHasUnsavedChanges() { return dirtyProject; }
function openWorkflowConfirmModal(title, msg, cb) { confirmCalls.push({ type: "workflow", cb }); }
function openProjectConfirmModal(title, msg, cb) { confirmCalls.push({ type: "project", cb }); }
function renderRoute() { rendered.push(currentHash); state.appliedHash = canonicalHash(currentHash); }

// a. legacy hash, clean editors: replaceState once with canonical, renderRoute runs, no confirm.
currentHash = "#/projects"; state.appliedHash = "#/"; replaceCalls.length = 0; rendered.length = 0; confirmCalls.length = 0;
handleHashChange();
assert(replaceCalls.length === 1 && replaceCalls[0] === "#/settings/projects", "legacy clean replaceState");
assert(rendered.length === 1 && rendered[0] === "#/settings/projects", "legacy clean renderRoute");
assert(confirmCalls.length === 0, "legacy clean no confirm");
assert(state.appliedHash === "#/settings/projects", "appliedHash holds canonical hash");

// b. legacy hash to same page as appliedHash with dirty editor: no confirm, no loop.
currentHash = "#/projects"; state.appliedHash = "#/settings/projects"; dirtyWorkflow = true;
replaceCalls.length = 0; rendered.length = 0; confirmCalls.length = 0;
handleHashChange();
assert(replaceCalls.length === 1 && replaceCalls[0] === "#/settings/projects", "same page canonical replace once");
assert(rendered.length === 1, "same page render once");
assert(confirmCalls.length === 0, "same page dirty no confirm");

// c. legacy hash to different page with dirty editor: confirm, restore previous hash, continue to canonical target.
currentHash = "#/workflows"; state.appliedHash = "#/settings/projects"; dirtyWorkflow = true; dirtyProject = false;
replaceCalls.length = 0; rendered.length = 0; confirmCalls.length = 0; hashSets.length = 0;
handleHashChange();
assert(replaceCalls.length === 2, "dirty redirect calls replaceState twice, got " + JSON.stringify(replaceCalls));
assert(replaceCalls[0] === "#/settings/workflows", "first replaceState canonical target");
assert(replaceCalls[1] === "#/settings/projects", "second replaceState restores previous hash");
assert(confirmCalls.length === 1, "dirty redirect opens confirm");
assert(rendered.length === 0, "dirty redirect waits for confirm");
confirmCalls[0].cb();
assert(hashSets[hashSets.length - 1] === "#/settings/workflows", "confirm sets canonical target hash");

// d. bare and unknown settings hashes redirect to projects.
for (const hash of ["#/settings", "#/settings/nope"]) {
  currentHash = hash; state.appliedHash = "#/"; dirtyWorkflow = false; dirtyProject = false;
  replaceCalls.length = 0; rendered.length = 0; confirmCalls.length = 0;
  handleHashChange();
  assert(replaceCalls[0] === "#/settings/projects", hash + " redirects to projects");
}
process.exit(0);
`
	runHeaderNode(t, script)

	// renderSettingsView sets aria-current on exactly one tab per kind and refreshes the UI panel.
	uiScript := tabsConst + "\n" + tabFloor + "\n" + renderSettings + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const attrsByTab = {};
for (const tab of SETTINGS_TABS) {
  attrsByTab["settings-tab-" + tab.key] = {};
}
const document = {
  getElementById(id) {
    if (!Object.prototype.hasOwnProperty.call(attrsByTab, id)) return null;
    const attrs = attrsByTab[id];
    return {
      setAttribute(k, v) { attrs[k] = String(v); },
      removeAttribute(k) { attrs[k] = null; }
    };
  }
};
let notifCalls = 0;
let swimCalls = 0;
function updateDesktopNotifButton() { notifCalls++; }
function updateSwimLanesButton() { swimCalls++; }
function refreshTerminalPrefsForm() {}
const cases = [
  ["projects", "projects"], ["project-detail", "projects"],
  ["workflows", "workflows"], ["workflow-detail", "workflows"],
  ["settings-ui", "ui"], ["settings-terminal", "terminal"], ["settings-keybindings", "keybindings"]
];
for (const [kind, activeKey] of cases) {
  renderSettingsView({ kind, name: null });
  let activeCount = 0;
  for (const tab of SETTINGS_TABS) {
    const current = attrsByTab["settings-tab-" + tab.key]["aria-current"];
    if (current === "page") activeCount++;
    if (tab.key === activeKey) assert(current === "page", kind + " should activate " + tab.key);
    else assert(!current, kind + " should clear " + tab.key);
  }
  assert(activeCount === 1, kind + " must have exactly one active tab");
}
assert(notifCalls === 1 && swimCalls === 1, "UI tab render must refresh notification and swim-lane controls");
process.exit(0);
`
	runHeaderNode(t, uiScript)
}

func TestUISettingsKeyboardRules(t *testing.T) {
	body := uiBody(t)
	handleSrc, err := extractJSFunction(body, "handleBoardKeydown")
	if err != nil {
		t.Fatalf("extract handleBoardKeydown: %v", err)
	}
	script := `const state = { routeKind: "board", runs: [], selectedRunId: null, focusedRunId: null, projectFilter: "", lastBoardSig: "" };
let preventedCounts = 0;
let sideEffects = [];
let hashTouched = 0;
const window = { location: { get hash() { return "#/"; }, set hash(_v) { hashTouched++; } } };
function navigateHash(_h) { sideEffects.push("navigate"); }
function makeEl(id, hidden = true) {
  return {
    id, hidden, textContent: "", value: "", disabled: false,
    attrs: {}, dataset: {}, blurCount: 0, focusCount: 0,
    setAttribute(k, v) { this.attrs[k] = String(v); },
    removeAttribute(k) { this.attrs[k] = null; },
    focus() { this.focusCount++; document.activeElement = this; },
    blur() { this.blurCount++; if (document.activeElement === this) document.activeElement = null; }
  };
}
const elements = {
  "cancel-run-modal": makeEl("cancel-run-modal", true),
  "delete-run-modal": makeEl("delete-run-modal", true),
  "chat-project-modal": makeEl("chat-project-modal", true),
  "new-run-modal": makeEl("new-run-modal", true),
  "workflow-confirm-modal": makeEl("workflow-confirm-modal", true),
  "workflow-name-modal": makeEl("workflow-name-modal", true),
  "project-confirm-modal": makeEl("project-confirm-modal", true),
  "project-name-modal": makeEl("project-name-modal", true),
  "board-view": { querySelectorAll() { return []; } }
};
const document = {
  activeElement: null,
  getElementById(id) { return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null; }
};
function isTypingElement(el) {
  if (!el) return false;
  const tag = String(el.tagName || "").toUpperCase();
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || Boolean(el.isContentEditable);
}
const isNewRunModalOpen = () => !elements["new-run-modal"].hidden;
const isCancellableRun = () => false;
const isCancelRunModalOpen = () => !elements["cancel-run-modal"].hidden;
const isDeletableRun = () => false;
const isDeleteRunModalOpen = () => !elements["delete-run-modal"].hidden;
const findCardElementByRunId = () => null;
const closeCancelRunModal = () => { elements["cancel-run-modal"].hidden = true; sideEffects.push("closeCancel"); };
const closeDeleteRunModal = () => { elements["delete-run-modal"].hidden = true; sideEffects.push("closeDelete"); };
const closeNewRunModal = () => { elements["new-run-modal"].hidden = true; sideEffects.push("closeNewRun"); };
const closeWorkflowConfirmModal = () => { elements["workflow-confirm-modal"].hidden = true; sideEffects.push("closeWorkflowConfirm"); };
const closeWorkflowNameModal = () => { elements["workflow-name-modal"].hidden = true; sideEffects.push("closeWorkflowName"); };
const closeProjectConfirmModal = () => { elements["project-confirm-modal"].hidden = true; sideEffects.push("closeProjectConfirm"); };
const closeProjectNameModal = () => { elements["project-name-modal"].hidden = true; sideEffects.push("closeProjectName"); };
const confirmCancelRun = () => sideEffects.push("confirmCancel");
const confirmDeleteRun = () => sideEffects.push("confirmDelete");
const directCancelRun = () => sideEffects.push("directCancel");
const openCancelRunModal = (id) => { elements["cancel-run-modal"].hidden = false; sideEffects.push("openCancel:" + id); };
const openDeleteRunModal = (id) => { elements["delete-run-modal"].hidden = false; sideEffects.push("openDelete:" + id); };
const openNewRunModal = () => { elements["new-run-modal"].hidden = false; sideEffects.push("openNewRun"); };
const openWorkflowConfirmModal = () => sideEffects.push("openWorkflowConfirm");
const confirmWorkflowModal = () => sideEffects.push("confirmWorkflow");
const confirmProjectModal = () => sideEffects.push("confirmProject");
const openWorkflowNameModal = () => sideEffects.push("openWorkflowName");
const openProjectConfirmModal = () => sideEffects.push("openProjectConfirm");
const openProjectNameModal = () => sideEffects.push("openProjectName");
const saveWorkflowEditor = () => sideEffects.push("saveWorkflow");
const saveProjectEditor = () => sideEffects.push("saveProject");
const rollProjectFilter = () => sideEffects.push("rollProjectFilter");
const navigateBoardCards = () => sideEffects.push("navigateBoardCards");
const selectRun = (id) => { state.selectedRunId = id; sideEffects.push("selectRun:" + id); };
function makeEvent(key, extra) {
  let prevented = 0;
  return Object.assign({
    key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, isComposing: false,
    target: { tagName: "BODY", closest() { return null; } },
    preventDefault() { prevented++; },
    get preventCount() { return prevented; }
  }, extra || {});
}
function attachPrevent(e) { e.preventDefault = () => { e._prevented = (e._prevented || 0) + 1; }; return e; }
// Wrap preventDefault to count reliably.
function ev(key, extra) {
  let count = 0;
  const e = Object.assign({
    key, ctrlKey: false, metaKey: false, altKey: false, shiftKey: false, isComposing: false,
    target: { tagName: "BODY", closest() { return null; } },
    preventDefault() { count++; }
  }, extra || {});
  e.getPreventCount = () => count;
  return e;
}

const routeKinds = ["projects", "project-detail", "workflows", "workflow-detail", "settings-ui", "settings-terminal", "settings-keybindings", "chat-terminal"];
const keys = ["/", "n", "p", "P", "j", "k", "h", "l", "d", "x", "Enter", " "];
for (const routeKind of routeKinds) {
  state.routeKind = routeKind;
  state.selectedRunId = null;
  state.focusedRunId = null;
  document.activeElement = null;
  sideEffects.length = 0;
  for (const key of keys) {
    const e = ev(key);
    handleBoardKeydown(e);
    assert(e.getPreventCount() === 0, routeKind + " key " + JSON.stringify(key) + " must not preventDefault");
    assert(sideEffects.length === 0, routeKind + " key " + JSON.stringify(key) + " must not trigger side effects: " + JSON.stringify(sideEffects));
  }
  for (const tagName of ["INPUT", "SELECT"]) {
    const control = { tagName, isContentEditable: false, blur() { this.blurCount = (this.blurCount || 0) + 1; } };
    document.activeElement = control;
    for (const key of keys) {
      const e = ev(key, { target: control });
      handleBoardKeydown(e);
      assert(e.getPreventCount() === 0, routeKind + " control key " + JSON.stringify(key) + " must not preventDefault");
      assert(sideEffects.length === 0, routeKind + " control key " + JSON.stringify(key) + " must not trigger side effects");
    }
  }
}

// .xterm guard is first on every route kind, for letters, Escape, Ctrl+S, Ctrl+W, /.
const allKinds = ["board"].concat(routeKinds);
for (const routeKind of allKinds) {
  state.routeKind = routeKind;
  state.selectedRunId = null;
  state.focusedRunId = null;
  // A leftover focused control from an earlier loop would make the handler
  // return early and hide a missing .xterm guard.
  document.activeElement = null;
  sideEffects.length = 0;
  for (const [key, extra] of [
    ["a", {}], ["Escape", {}], ["s", { ctrlKey: true }], ["w", { ctrlKey: true }], ["/", {}]
  ]) {
    const xterm = { tagName: "DIV", closest(sel) { return sel === ".xterm" ? {} : null; } };
    const e = ev(key, Object.assign({ target: xterm }, extra));
    handleBoardKeydown(e);
    assert(e.getPreventCount() === 0, routeKind + " .xterm key " + key + " must not preventDefault");
    assert(sideEffects.length === 0, routeKind + " .xterm key " + key + " must not trigger side effects");
  }
}

// Board shortcuts are suppressed while the chat-project modal is open.
state.routeKind = "board";
state.selectedRunId = null;
document.activeElement = null;
elements["chat-project-modal"].hidden = false;
sideEffects.length = 0;
for (const key of ["/", "n", "p", "P", "j"]) {
  const e = ev(key);
  handleBoardKeydown(e);
  assert(e.getPreventCount() === 0, "board key " + key + " must not preventDefault while the chat-project modal is open");
}
assert(sideEffects.length === 0, "no board side effects while the chat-project modal is open: " + JSON.stringify(sideEffects));
elements["chat-project-modal"].hidden = true;
const slashAfterModal = ev("/");
handleBoardKeydown(slashAfterModal);
assert(slashAfterModal.getPreventCount() === 1, "board shortcuts work again once the chat-project modal is closed");

// Ctrl/Cmd+S saves the open project/workflow editor on the Settings detail routes, and is a no-op otherwise.
state.routeKind = "project-detail";
elements["workflow-editor"] = null;
elements["project-editor"] = makeEl("project-editor", false);
sideEffects.length = 0;
const ctrlSProject = ev("s", { ctrlKey: true });
handleBoardKeydown(ctrlSProject);
assert(ctrlSProject.getPreventCount() === 1 && sideEffects.includes("saveProject"), "Ctrl+S on project-detail saves project");
state.routeKind = "workflow-detail";
elements["project-editor"] = null;
elements["workflow-editor"] = makeEl("workflow-editor", false);
sideEffects.length = 0;
const ctrlSWorkflow = ev("S", { metaKey: true });
handleBoardKeydown(ctrlSWorkflow);
assert(ctrlSWorkflow.getPreventCount() === 1 && sideEffects.includes("saveWorkflow"), "Cmd+S on workflow-detail saves workflow");
state.routeKind = "settings-ui";
elements["project-editor"] = null;
elements["workflow-editor"] = null;
sideEffects.length = 0;
const ctrlSNoEditor = ev("s", { ctrlKey: true });
handleBoardKeydown(ctrlSNoEditor);
assert(ctrlSNoEditor.getPreventCount() === 0 && sideEffects.length === 0, "Ctrl+S with no editor is a no-op");

// Escape on Settings/Chat does not navigate, but still blurs the active input.
for (const routeKind of ["settings-ui", "settings-terminal", "settings-keybindings", "chat-terminal"]) {
  state.routeKind = routeKind;
  state.selectedRunId = null;
  state.focusedRunId = null;
  const input = { tagName: "INPUT", isContentEditable: false, blurCount: 0, blur() { this.blurCount++; document.activeElement = null; } };
  document.activeElement = input;
  const e = ev("Escape", { target: input });
  handleBoardKeydown(e);
  assert(e.getPreventCount() === 0, routeKind + " Escape must not preventDefault");
  assert(input.blurCount === 1, routeKind + " Escape must blur focused input");
  assert(hashTouched === 0, routeKind + " Escape must not touch location.hash");
  assert(!sideEffects.some(s => s === "navigate"), routeKind + " Escape must not navigate");
}

// Escape chain order: cancel, delete, chat-project, new-run, workflow confirm, workflow name, project confirm, project name, run detail.
state.routeKind = "board";
state.selectedRunId = "run-1";
state.focusedRunId = "card-1";
document.activeElement = null;
for (const box of Object.values(elements)) if (box && box.hidden !== undefined) box.hidden = true;
elements["cancel-run-modal"].hidden = false;
elements["delete-run-modal"].hidden = false;
elements["chat-project-modal"].hidden = false;
elements["new-run-modal"].hidden = false;
elements["workflow-confirm-modal"].hidden = false;
elements["workflow-name-modal"].hidden = false;
elements["project-confirm-modal"].hidden = false;
elements["project-name-modal"].hidden = false;
sideEffects.length = 0;
const closedOrder = [];
const hiddenBefore = {};
for (const [id, el] of Object.entries(elements)) hiddenBefore[id] = el ? el.hidden : null;
for (let i = 0; i < 8; i++) {
  document.activeElement = null;
  const e = ev("Escape", { target: { tagName: "BODY" } });
  handleBoardKeydown(e);
  for (const [id, el] of Object.entries(elements)) {
    if (el && hiddenBefore[id] === false && el.hidden === true && closedOrder[closedOrder.length - 1] !== id) {
      closedOrder.push(id);
      hiddenBefore[id] = true;
    }
  }
  // Restore a synthetic run detail selection every time except when not selected.
  if (state.selectedRunId === null && closedOrder.length < 8) state.selectedRunId = "run-1";
}
assert(JSON.stringify(closedOrder) === JSON.stringify([
  "cancel-run-modal", "delete-run-modal", "chat-project-modal", "new-run-modal",
  "workflow-confirm-modal", "workflow-name-modal", "project-confirm-modal", "project-name-modal"
]), "Escape close order: " + JSON.stringify(closedOrder));
handleBoardKeydown(ev("Escape", { target: { tagName: "BODY" } }));
assert(sideEffects.some(s => s === "selectRun:null"), "Escape must close run detail after modals");
assert(hashTouched === 0, "Escape must not navigate");
process.exit(0);
`
	runHeaderNode(t, handleSrc+"\n"+script)

	// No document/window keydown/keyup/keypress listener outside keyboard.js.
	entries, err := os.ReadDir("ui")
	if err != nil {
		t.Fatalf("read ui directory: %v", err)
	}
	listenerRE := regexp.MustCompile(`(?:document|window)\.addEventListener\(\s*["'](?:keydown|keyup|keypress)["']`)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".js") || entry.Name() == "keyboard.js" {
			continue
		}
		data, err := os.ReadFile(filepath.Join("ui", entry.Name()))
		if err != nil {
			t.Fatalf("read ui/%s: %v", entry.Name(), err)
		}
		if match := listenerRE.FindString(string(data)); match != "" {
			t.Errorf("ui/%s registers a document/window key listener outside keyboard.js: %q", entry.Name(), match)
		}
	}
}

func TestUIKeybindingsPanel(t *testing.T) {
	body := uiBody(t)
	panelStart := strings.Index(body, `id="settings-keybindings-panel"`)
	panelEnd := panelStart + strings.Index(body[panelStart:], `</section>`)
	if panelStart < 0 || panelEnd < 0 {
		t.Fatal("GET / body missing #settings-keybindings-panel")
	}
	panel := body[panelStart:panelEnd]
	for _, want := range []string{
		`<p class="settings-row-hint">Board shortcuts work on the board view only.</p>`,
		`Move card focus down`, `Move card focus up`, `Move card focus left`, `Move card focus right`,
		`Focus search input`, `Open New Run modal`,
		`Roll the project filter to the next / previous project`,
		`<kbd>p</kbd><kbd>Shift+P</kbd>`,
		`Open focused run details`,
		`Delete focused or open settled run or cancel open active run`,
		`Cancel open run immediately`,
		`Confirm cancel (active) or delete (settled) run`,
		`Close modal, blur input, or clear card focus`,
		`Confirm or cancel run deletion or cancellation`,
		`Submit prompt or answer composer`,
		`<kbd>j</kbd><kbd>ArrowDown</kbd>`,
		`<kbd>Space</kbd><kbd>Enter</kbd>`,
		`<kbd>Ctrl+Enter</kbd><kbd>⌘+Enter</kbd>`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("#settings-keybindings-panel missing %q", want)
		}
	}
	for _, forbidden := range []string{"keybindings-modal", "keybindings-btn", "Close menu or modal"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("UI source still contains %q", forbidden)
		}
	}
	// The old modal moved verbatim: three groups and every row description are present.
	if got := strings.Count(panel, `class="kb-group"`); got != 3 {
		t.Errorf("keybindings panel has %d kb-groups, want 3", got)
	}
	descCount := strings.Count(panel, `class="kb-desc"`)
	if descCount < 14 {
		t.Errorf("keybindings panel has %d kb-desc rows, want at least 14", descCount)
	}
}

func TestUISettingsUITabMarkup(t *testing.T) {
	body := uiBody(t)
	panelStart := strings.Index(body, `id="settings-ui-panel"`)
	panelEnd := panelStart + strings.Index(body[panelStart:], `</section>`)
	if panelStart < 0 || panelEnd < 0 {
		t.Fatal("GET / body missing #settings-ui-panel")
	}
	panel := body[panelStart:panelEnd]
	for _, want := range []string{
		`id="desktop-notif-row"`,
		`id="desktop-notif-btn"`,
		`id="desktop-notif-text"`,
		`id="swim-lanes-btn"`, `aria-pressed="false"`,
		`id="swim-lanes-text"`,
		`id="theme-toggle-btn"`,
		`id="theme-toggle-text"`,
		`class="settings-row"`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("#settings-ui-panel missing %q", want)
		}
	}
	if strings.Contains(panel, `role="menuitem"`) {
		t.Error("#settings-ui-panel controls must not use role=menuitem")
	}
	if got := strings.Count(panel, `class="settings-row"`); got != 3 {
		t.Errorf("#settings-ui-panel has %d settings rows, want 3", got)
	}
}
