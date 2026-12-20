package httpapi_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func runHeaderNode(t *testing.T, script string) {
	t.Helper()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodePath, "-e", script)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("header JS check failed: %v\n%s", err, string(out))
	}
}

func TestUIHeaderMarkupAndCSS(t *testing.T) {
	body := uiBody(t)
	headerStart := strings.Index(body, `<header class="top">`)
	headerEnd := strings.Index(body, `</header>`)
	if headerStart < 0 || headerEnd < 0 || headerEnd <= headerStart {
		t.Fatal("GET / body missing <header class=\"top\">...</header>")
	}
	headerHTML := body[headerStart:headerEnd]

	brandIdx := strings.Index(headerHTML, `class="brand"`)
	toolsStartRel := strings.Index(headerHTML, `<div class="tools" id="header-tools">`)
	if brandIdx < 0 || toolsStartRel < 0 || brandIdx > toolsStartRel {
		t.Error("expected .brand before #header-tools inside <header>")
	}
	if !strings.Contains(headerHTML, `<li><a class="brand" href="#/"><img src="/favicon.svg" alt="" aria-hidden="true"><span>Lassie</span></a></li>`) {
		t.Error("expected breadcrumb brand link pointing to #/")
	}
	spacerIdx := strings.Index(headerHTML, `class="spacer"`)
	waitingIdx := strings.Index(headerHTML, `id="waiting-badge"`)
	if spacerIdx < 0 || waitingIdx < 0 || waitingIdx < spacerIdx {
		t.Error("expected #waiting-badge after .spacer, inside .tools")
	}

	toolsHTML := headerHTML[toolsStartRel:]
	toolIDs := []string{
		`id="sync-indicator"`,
		`id="waiting-badge"`,
		`id="project-filter"`,
		`id="settings-btn"`,
		`id="chat-btn"`,
		`id="new-run-btn"`,
	}
	prevIdx := -1
	for _, toolID := range toolIDs {
		idx := strings.Index(toolsHTML, toolID)
		if idx < 0 {
			t.Fatalf("header tools missing %s", toolID)
		}
		if idx <= prevIdx {
			t.Errorf("header tools order invalid: expected %s after previous item", toolID)
		}
		prevIdx = idx
	}

	for _, id := range []string{`id="search-input"`, `id="board-search"`} {
		if strings.Contains(headerHTML, id) {
			t.Errorf("board search %s must not be inside <header>", id)
		}
	}
	boardPageIdx := strings.Index(body, `id="board-page"`)
	boardToolbarIdx := strings.Index(body, `id="board-toolbar"`)
	searchIdx := strings.Index(body, `id="board-search"`)
	searchInputIdx := strings.Index(body, `id="search-input"`)
	boardViewIdx := strings.Index(body, `id="board-view"`)
	if !(boardPageIdx >= 0 && boardToolbarIdx > boardPageIdx && searchIdx > boardToolbarIdx && searchInputIdx > searchIdx && boardViewIdx > boardToolbarIdx && boardViewIdx > searchInputIdx) {
		t.Error("expected board search inside #board-toolbar inside #board-page before #board-view")
	}
	if !strings.Contains(body, `placeholder="Filter ID, workflow, task…"`) || !strings.Contains(body, `<kbd>/</kbd>`) {
		t.Error("board search lost its placeholder or / hint")
	}

	heightRule := `header.top :is(button, select, input, .notif-badge) { height: 32px; box-sizing: border-box; }`
	buttonRule := `header.top button { padding: 0 12px; justify-content: center; line-height: 1; white-space: nowrap; }`
	iconRule := `header.top .icon-btn { width: 32px; padding: 0; }`
	iconSvgRule := `header.top .icon-btn svg { display: block; width: 16px; height: 16px; flex: none; }`
	for _, want := range []string{heightRule, buttonRule, iconRule, iconSvgRule} {
		if !strings.Contains(body, want) {
			t.Errorf("styles.css missing exact rule %q", want)
		}
	}
	notifStart := strings.Index(body, ".notif-badge {")
	if notifStart < 0 {
		t.Fatal("styles.css missing .notif-badge rule")
	}
	notifEnd := strings.Index(body[notifStart:], "}")
	if notifEnd < 0 {
		t.Fatal("styles.css malformed .notif-badge rule")
	}
	if strings.Contains(body[notifStart:notifStart+notifEnd], "height: 28px") {
		t.Error(".notif-badge still has its 28px height")
	}
	if !strings.Contains(body, `.search input { height: 32px;`) {
		t.Error("board search input must keep height: 32px")
	}
	if !strings.Contains(body, "#crumb-detail-label { max-width: 40ch; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }") {
		t.Error("missing narrow-width crumb truncation rule")
	}
	if !strings.Contains(body, ".crumbs { min-width: 0; }") {
		t.Error("missing narrow-width .crumbs shrink rule")
	}
	for _, want := range []string{
		".board-page { flex: 1; min-height: 0; display: flex; flex-direction: column; }",
		".board-toolbar { flex: none; padding: 10px 14px 0; display: flex; }",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("styles.css missing board wrapper rule %q", want)
		}
	}

	for _, want := range []string{
		`<button type="button" id="settings-btn" class="icon-btn"`,
		`<button type="button" id="chat-btn" class="primary icon-btn"`,
		`<button type="button" id="new-run-btn" class="primary icon-btn"`,
		`<button type="button" id="view-close-btn" hidden>Close</button>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body missing %q", want)
		}
	}
	settingsTagStart := strings.Index(headerHTML, `<button type="button" id="settings-btn"`)
	settingsTagEnd := strings.Index(headerHTML[settingsTagStart:], ">")
	if settingsTagStart < 0 || settingsTagEnd < 0 {
		t.Fatal("settings button tag not found")
	}
	settingsTag := headerHTML[settingsTagStart : settingsTagStart+settingsTagEnd+1]
	for _, forbidden := range []string{"aria-haspopup", "aria-expanded", "aria-controls"} {
		if strings.Contains(settingsTag, forbidden) {
			t.Errorf("#settings-btn must not have %s: %s", forbidden, settingsTag)
		}
	}
	if strings.Contains(body, `style="display:block"`) {
		t.Error("chat SVG still has inline style=display:block")
	}
	for _, id := range []string{"chat-btn", "new-run-btn", "settings-btn"} {
		tagStart := strings.Index(headerHTML, `id="`+id+`"`)
		btnStart := strings.LastIndex(headerHTML[:tagStart], "<button")
		btnEnd := strings.Index(headerHTML[btnStart:], "</button>")
		if btnStart < 0 || btnEnd < 0 {
			t.Fatalf("button #%s not found", id)
		}
		if strings.Contains(headerHTML[btnStart:btnStart+btnEnd], "style=") {
			t.Errorf("#%s button or SVG still has inline style=", id)
		}
	}

	for _, forbidden := range []string{
		"settings-dropdown", "settings-menu", "settings-item", `role="menuitem"`,
		"getEnabledSettingsItems", "isSettingsMenuOpen", "openSettingsMenu",
		"closeSettingsMenu", "toggleSettingsMenu", "handleSettingsMenuKeydown",
		"chat-end-btn", "chat-page-title", "chat-page-kicker", "keybindings-modal",
		"keybindings-btn", "projects-btn", "workflows-btn",
		"updateProjectsMenuButton", "updateWorkflowsMenuButton",
	} {
		if strings.Contains(body, forbidden) {
			t.Errorf("UI source still contains %q", forbidden)
		}
	}
}

func TestUIRouteVisibilityAndBreadcrumbs(t *testing.T) {
	body := uiBody(t)
	var fnSources []string
	for _, fnName := range []string{"syncRouteVisibility", "crumbsForRoute", "renderHeaderCrumbs", "handleViewClose"} {
		src, err := extractJSFunction(body, fnName)
		if err != nil {
			t.Fatalf("extract %s: %v", fnName, err)
		}
		if fnName == "syncRouteVisibility" && strings.Contains(src, "board-search") {
			t.Error("syncRouteVisibility must not toggle the legacy board-search control")
		}
		fnSources = append(fnSources, src)
	}
	script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const makeEl = () => {
  const attrs = {};
  return {
    hidden: false, textContent: "", innerHTML: "", attrs,
    setAttribute(k, v) { attrs[k] = String(v); },
    removeAttribute(k) { attrs[k] = null; }
  };
};
const elements = {};
for (const id of ["board-page", "board-view", "header-tools", "view-close-btn", "settings-view", "chat-view", "projects-view", "workflows-view", "settings-ui-panel", "settings-terminal-panel", "settings-keybindings-panel", "crumb-section", "crumb-section-label", "crumb-detail", "crumb-detail-label"]) {
  elements[id] = makeEl();
}
const document = {
  getElementById(id) { return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null; }
};
const table = {
  board: { board: false, tools: false, close: true, settings: true, chat: true },
  projects: { board: true, tools: true, close: false, settings: false, chat: true },
  "project-detail": { board: true, tools: true, close: false, settings: false, chat: true },
  workflows: { board: true, tools: true, close: false, settings: false, chat: true },
  "workflow-detail": { board: true, tools: true, close: false, settings: false, chat: true },
  "settings-ui": { board: true, tools: true, close: false, settings: false, chat: true },
  "settings-terminal": { board: true, tools: true, close: false, settings: false, chat: true },
  "settings-keybindings": { board: true, tools: true, close: false, settings: false, chat: true },
  "chat-terminal": { board: true, tools: true, close: false, settings: true, chat: false }
};
for (const [kind, want] of Object.entries(table)) {
  syncRouteVisibility({ kind, name: kind.endsWith("detail") ? "x" : null });
  assert(elements["board-page"].hidden === want.board, kind + " board-page");
  assert(elements["header-tools"].hidden === want.tools, kind + " header-tools");
  assert(elements["view-close-btn"].hidden === want.close, kind + " view-close-btn");
  assert(elements["settings-view"].hidden === want.settings, kind + " settings-view");
  assert(elements["chat-view"].hidden === want.chat, kind + " chat-view");
}
syncRouteVisibility({ kind: "projects", name: null });
assert(elements["projects-view"].hidden === false && elements["workflows-view"].hidden === true, "projects panels");
syncRouteVisibility({ kind: "workflows", name: null });
assert(elements["workflows-view"].hidden === false && elements["projects-view"].hidden === true, "workflows panels");
for (const kind of ["settings-ui", "settings-terminal", "settings-keybindings"]) {
  syncRouteVisibility({ kind, name: null });
  assert(elements["settings-view"].hidden === false, kind + " settings view");
  assert(elements["board-page"].hidden === true && elements["header-tools"].hidden === true && elements["view-close-btn"].hidden === false, kind + " chrome");
  assert(elements["settings-ui-panel"].hidden === (kind !== "settings-ui"), kind + " ui panel");
  assert(elements["settings-terminal-panel"].hidden === (kind !== "settings-terminal"), kind + " terminal panel");
  assert(elements["settings-keybindings-panel"].hidden === (kind !== "settings-keybindings"), kind + " keybindings panel");
  assert(elements["projects-view"].hidden === true && elements["workflows-view"].hidden === true, kind + " hides projects/workflows");
}

assert(JSON.stringify(crumbsForRoute({ kind: "board", name: null })) === "[]", "board crumbs");
assert(JSON.stringify(crumbsForRoute({ kind: "projects", name: null })) === JSON.stringify(["Settings"]), "project settings crumb");
assert(JSON.stringify(crumbsForRoute({ kind: "workflows", name: null })) === JSON.stringify(["Settings"]), "workflow settings crumb");
const dangerous = "<img src=x onerror=1>";
assert(JSON.stringify(crumbsForRoute({ kind: "chat-terminal", name: dangerous })) === JSON.stringify(["Chat", dangerous]), "chat crumbs");

renderHeaderCrumbs({ kind: "chat-terminal", name: dangerous });
assert(elements["crumb-section"].hidden === false, "chat section crumb visible");
assert(elements["crumb-detail"].hidden === false, "chat detail crumb visible");
assert(elements["crumb-section-label"].textContent === "Chat", "chat section label");
assert(elements["crumb-detail-label"].textContent === dangerous, "project name must be plain textContent");
assert(elements["crumb-detail-label"].innerHTML === "", "project name must not use innerHTML");
assert(elements["crumb-detail"].attrs["aria-current"] === "page", "last crumb has aria-current");
assert(!elements["crumb-section"].attrs["aria-current"], "earlier crumb clears aria-current");

renderHeaderCrumbs({ kind: "projects", name: null });
assert(elements["crumb-section"].hidden === false, "settings section visible");
assert(elements["crumb-detail"].hidden === true, "settings detail hidden");
assert(elements["crumb-section-label"].textContent === "Settings", "settings label");
assert(elements["crumb-section"].attrs["aria-current"] === "page", "settings crumb current");
assert(!elements["crumb-detail"].attrs["aria-current"], "hidden detail clears aria-current");

renderHeaderCrumbs({ kind: "board", name: null });
assert(elements["crumb-section"].hidden === true && elements["crumb-detail"].hidden === true, "board hides crumbs");
assert(!elements["crumb-section"].attrs["aria-current"] && !elements["crumb-detail"].attrs["aria-current"], "board clears aria-current");

const navigateCalls = [];
function navigateHash(hash) { navigateCalls.push(hash); }
handleViewClose();
assert(navigateCalls.length === 1 && navigateCalls[0] === "#/", "Close must navigate home once, got " + JSON.stringify(navigateCalls));
`
	runHeaderNode(t, script)
}

func TestUIRenderRouteClosesChat(t *testing.T) {
	body := uiBody(t)
	fnSource, err := extractJSFunction(body, "renderRoute")
	if err != nil {
		t.Fatalf("extract renderRoute: %v", err)
	}
	script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
let currentHash = "#/";
const events = [];
const state = {
  routeKind: "chat-terminal", workflowName: null, projectName: null, appliedHash: "#/",
  pendingNewWorkflow: null, workflowEditor: null, pendingNewProject: null, projectEditor: null,
  workflowSearchQuery: "", projectSearchQuery: "", selectedRunId: null, lastDrawerSig: ""
};
function currentLocationHash() { return currentHash; }
function canonicalizeLocationHash() { return currentHash; }
function renderSettingsView() {}
function parseHashRoute(hash) {
  if (hash === "#/") return { kind: "board", name: null };
  if (hash.startsWith("#/chat/")) return { kind: "chat-terminal", name: decodeURIComponent(hash.slice("#/chat/".length)) };
  if (hash === "#/projects") return { kind: "projects", name: null };
  if (hash.startsWith("#/projects/")) return { kind: "project-detail", name: decodeURIComponent(hash.slice("#/projects/".length)) };
  if (hash === "#/workflows") return { kind: "workflows", name: null };
  if (hash.startsWith("#/workflows/")) return { kind: "workflow-detail", name: decodeURIComponent(hash.slice("#/workflows/".length)) };
  if (hash === "#/settings/ui") return { kind: "settings-ui", name: null };
  if (hash === "#/settings/terminal") return { kind: "settings-terminal", name: null };
  if (hash === "#/settings/keybindings") return { kind: "settings-keybindings", name: null };
  return { kind: "board", name: null };
}
function routeHash(route) {
  if (route.kind === "projects") return "#/projects";
  if (route.kind === "project-detail") return "#/projects/" + encodeURIComponent(route.name || "");
  if (route.kind === "chat-terminal") return "#/chat/" + encodeURIComponent(route.name || "");
  if (route.kind === "workflows") return "#/workflows";
  if (route.kind === "workflow-detail") return "#/workflows/" + encodeURIComponent(route.name || "");
  if (route.kind === "settings-ui") return "#/settings/ui";
  if (route.kind === "settings-terminal") return "#/settings/terminal";
  if (route.kind === "settings-keybindings") return "#/settings/keybindings";
  return "#/";
}
function closeChatTerminal() { events.push("close"); }
function openChatTerminal(name) { events.push("open:" + name); }
function syncRouteVisibility() {}
function renderHeaderCrumbs() {}
function updateWorkflowsMenuButton() {}
function updateProjectsMenuButton() {}
function renderAll() { events.push("renderAll"); }
function renderDrawer() {}
function renderProjectListPage() {}
function loadProjectCatalog() {}
function renderProjectDetailLoading() {}
function loadProjectDetail() {}
function renderWorkflowListPage() {}
function loadWorkflowCatalog() {}
function renderWorkflowDetailLoading() {}
function loadWorkflowDetail() {}

// Leaving a chat route for the board closes the chat once and never opens another.
state.routeKind = "chat-terminal";
currentHash = "#/";
events.length = 0;
renderRoute();
assert(events.filter(e => e === "close").length === 1, "chat -> board must call closeChatTerminal once");
assert(!events.some(e => e.startsWith("open:")), "chat -> board must not call openChatTerminal");

// Entering chat closes any previous terminal before opening the new one.
state.routeKind = "board";
currentHash = "#/chat/alpha";
events.length = 0;
renderRoute();
assert(events[0] === "close" && events[1] === "open:alpha", "entering chat must close then open, got " + JSON.stringify(events));

// Leaving chat for another page closes the chat.
state.routeKind = "chat-terminal";
currentHash = "#/projects";
events.length = 0;
renderRoute();
assert(events.filter(e => e === "close").length === 1, "chat -> projects must close chat");
assert(!events.some(e => e.startsWith("open:")), "chat -> projects must not open chat");

state.routeKind = "chat-terminal";
currentHash = "#/settings/ui";
events.length = 0;
renderRoute();
assert(events.filter(e => e === "close").length === 1, "chat -> settings-ui must close chat");
assert(!events.some(e => e.startsWith("open:")), "chat -> settings-ui must not open chat");
`
	runHeaderNode(t, script)
}
