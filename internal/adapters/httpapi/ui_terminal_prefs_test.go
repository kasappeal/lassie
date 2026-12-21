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

func runNodeScript(t *testing.T, dir, name, script string, args ...string) {
	t.Helper()
	nodePath, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not found in PATH; skipping JS execution check")
	}
	scriptPath := filepath.Join(dir, name)
	if err := os.WriteFile(scriptPath, []byte(script), 0o644); err != nil {
		t.Fatalf("write node script: %v", err)
	}
	cmdArgs := append([]string{scriptPath}, args...)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, nodePath, cmdArgs...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node script %s failed: %v\n%s", name, err, string(out))
	}
}

func TestTerminalPrefsPureFunctions(t *testing.T) {
	dir, _ := copyUIModules(t)
	script := `import assert from "node:assert/strict";

const storageMap = new Map();
const makeStorage = (map, shouldThrow) => ({
  getItem(k) { if (shouldThrow) throw new Error("boom"); return map.has(k) ? map.get(k) : null; },
  setItem(k, v) { if (shouldThrow) throw new Error("boom"); map.set(String(k), String(v)); },
  removeItem(k) { if (shouldThrow) throw new Error("boom"); map.delete(String(k)); },
});
globalThis.document = { getElementById() { return null; } };
globalThis.localStorage = makeStorage(storageMap, false);
const mod = await import("./state.js");

const defaults = {
  fontSize: 13,
  lineHeight: 1,
  fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
  cursorStyle: "block",
  cursorBlink: true,
  scrollback: 1000,
};
assert.deepEqual(mod.TERMINAL_PREF_DEFAULTS, defaults);
assert.deepEqual(mod.loadTerminalPrefs(), defaults);

const garbageProxy = new Proxy({}, { get() { return "18"; } });
const garbage = mod.normalizeTerminalPrefs({
  fontSize: "abc", lineHeight: "nope", fontFamily: null,
  cursorStyle: "triangle", cursorBlink: "maybe", scrollback: "NaN",
});
assert.deepEqual(garbage, defaults);
assert.deepEqual(mod.normalizeTerminalPrefs(null), defaults);
assert.deepEqual(mod.normalizeTerminalPrefs({ fontSize: garbageProxy }), defaults);
assert.deepEqual(mod.normalizeTerminalPrefs({ fontSize: "18", lineHeight: 1.5 }), { ...defaults, fontSize: 18 });

assert.equal(mod.normalizeTerminalPrefs({ fontSize: "-5" }).fontSize, 8);
assert.equal(mod.normalizeTerminalPrefs({ fontSize: "999" }).fontSize, 32);
assert.equal(mod.normalizeTerminalPrefs({ lineHeight: "0.5" }).lineHeight, 1);
assert.equal(mod.normalizeTerminalPrefs({ lineHeight: "5" }).lineHeight, 2);
assert.equal(mod.normalizeTerminalPrefs({ lineHeight: "1.567" }).lineHeight, 1.57);
assert.equal(mod.normalizeTerminalPrefs({ scrollback: "-1" }).scrollback, 0);
assert.equal(mod.normalizeTerminalPrefs({ scrollback: "999999" }).scrollback, 100000);
assert.equal(mod.normalizeTerminalPrefs({ cursorStyle: "underline" }).cursorStyle, "underline");
assert.equal(mod.normalizeTerminalPrefs({ cursorStyle: "bar" }).cursorStyle, "bar");
assert.equal(mod.normalizeTerminalPrefs({ cursorBlink: "off" }).cursorBlink, false);
assert.equal(mod.normalizeTerminalPrefs({ cursorBlink: "on" }).cursorBlink, true);
assert.equal(mod.normalizeTerminalPrefs({ fontFamily: "  Fira Code  " }).fontFamily, "Fira Code");
assert.equal(mod.normalizeTerminalPrefs({ fontFamily: "x".repeat(250) }).fontFamily.length, 200);
assert.equal(mod.normalizeTerminalPrefs({ fontFamily: "'JetBrains Mono', \"Fira Code\", monospace" }).fontFamily, "'JetBrains Mono', \"Fira Code\", monospace");
// xterm writes fontFamily unescaped into a <style> element: values that could
// break out of the declaration or rule, or leave a quote open, fall back.
for (const bad of ["x;}body{display:none}.a{", "a; color: red", "a}", "{", "a\\22 b", "url(//evil/x)", "</style><b>", "a/*", "'open", "\"open", "a\nb", "a@import"]) {
  assert.equal(mod.normalizeTerminalPrefs({ fontFamily: bad }).fontFamily, defaults.fontFamily, "unsafe font family must fall back: " + JSON.stringify(bad));
}

storageMap.set("lassie.terminal.fontSize", "20");
storageMap.set("lassie.terminal.lineHeight", "1.5");
storageMap.set("lassie.terminal.fontFamily", "Fira Code");
storageMap.set("lassie.terminal.cursorStyle", "bar");
storageMap.set("lassie.terminal.cursorBlink", "off");
storageMap.set("lassie.terminal.scrollback", "5000");
const stored = mod.loadTerminalPrefs();
assert.deepEqual(stored, {
  fontSize: 20, lineHeight: 1.5, fontFamily: "Fira Code",
  cursorStyle: "bar", cursorBlink: false, scrollback: 5000,
});
globalThis.localStorage = makeStorage(storageMap, true);
assert.deepEqual(mod.loadTerminalPrefs(), defaults);
globalThis.localStorage = makeStorage(storageMap, false);

const opts = mod.terminalOptionsFromPrefs(stored);
assert.deepEqual(opts, {
  cursorBlink: false, cursorStyle: "bar", fontSize: 20,
  fontFamily: "Fira Code", lineHeight: 1.5, scrollback: 5000,
});

let calls = 0;
const listener = () => { calls++; };
mod.terminalPrefsListeners.add(listener);
const freshMap = new Map();
globalThis.localStorage = makeStorage(freshMap, false);
mod.resetTerminalPrefs();
assert.equal(calls, 1);
for (const k of ["lassie.terminal.fontSize", "lassie.terminal.lineHeight", "lassie.terminal.fontFamily", "lassie.terminal.cursorStyle", "lassie.terminal.cursorBlink", "lassie.terminal.scrollback"]) freshMap.set(k, "17");
mod.reloadTerminalPrefs();
assert.equal(mod.state.terminalPrefs.fontSize, 17);

mod.setTerminalPref("fontSize", 18);
assert.equal(freshMap.get("lassie.terminal.fontSize"), "18");
assert.equal(mod.state.terminalPrefs.fontSize, 18);
assert.equal(calls, 3);
mod.setTerminalPref("fontSize", "999");
assert.equal(freshMap.get("lassie.terminal.fontSize"), "32");
mod.setTerminalPref("cursorBlink", false);
assert.equal(freshMap.get("lassie.terminal.cursorBlink"), "off");
assert.equal(mod.state.terminalPrefs.cursorBlink, false);
mod.setTerminalPref("cursorBlink", true);
assert.equal(freshMap.get("lassie.terminal.cursorBlink"), "on");
mod.setTerminalPref("fontFamily", "   ");
assert.equal(freshMap.has("lassie.terminal.fontFamily"), false);
assert.equal(mod.state.terminalPrefs.fontFamily, defaults.fontFamily);

for (const [k, v] of Object.entries({
  "lassie.terminal.fontSize": "20",
  "lassie.terminal.lineHeight": "1.5",
  "lassie.terminal.fontFamily": "Fira Code",
  "lassie.terminal.cursorStyle": "bar",
  "lassie.terminal.cursorBlink": "off",
  "lassie.terminal.scrollback": "5000",
})) freshMap.set(k, v);
const beforeReset = calls;
mod.resetTerminalPrefs();
assert.equal(calls, beforeReset + 1);
assert.deepEqual(mod.state.terminalPrefs, defaults);
for (const k of ["lassie.terminal.fontSize", "lassie.terminal.lineHeight", "lassie.terminal.fontFamily", "lassie.terminal.cursorStyle", "lassie.terminal.cursorBlink", "lassie.terminal.scrollback"]) {
  assert.equal(freshMap.has(k), false, "reset should remove " + k);
}
process.exit(0);
`
	runNodeScript(t, dir, "terminal_prefs_pure.mjs", script)
}

const chatHarnessPreamble = `import assert from "node:assert/strict";

const makeStub = () => {
  let stub;
  const target = function () {};
  stub = new Proxy(target, {
    get(_target, prop) {
      if (prop === Symbol.toPrimitive) return () => "";
      if (prop === "then") return undefined;
      return stub;
    },
    set() { return true; },
    apply() { return stub; },
    construct() { return stub; },
    has() { return true; },
  });
  return stub;
};
const stub = makeStub();

const initial = JSON.parse(process.argv[2] || "{}");
const storageMap = new Map(Object.entries(initial));
globalThis.localStorage = {
  getItem(k) { return storageMap.has(k) ? storageMap.get(k) : null; },
  setItem(k, v) { storageMap.set(String(k), String(v)); },
  removeItem(k) { storageMap.delete(String(k)); },
};

const elements = {};
const makeElement = (id) => {
  const listeners = {};
  const el = {
    id, hidden: false, textContent: "", innerHTML: "", value: "", dataset: {},
    classList: { add() {}, remove() {}, toggle() {} },
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    removeEventListener() {},
    setAttribute() {}, removeAttribute() {}, getAttribute() { return null; },
    focus() {}, blur() {}, click() {}, contains() { return false; },
    querySelector() { return null; }, querySelectorAll() { return []; },
    closest() { return null; }, style: {}, options: [],
  };
  return new Proxy(el, {
    get(t, p) { if (p in t) return t[p]; return stub; },
    set(t, p, v) { t[p] = v; return true; },
  });
};
const windowListeners = {};
const win = new Proxy({
  location: { protocol: "http:", host: "localhost", hash: "#/" },
  history: { replaceState() {} },
  addEventListener(type, fn) { (windowListeners[type] ||= []).push(fn); },
}, {
  get(t, p) { if (p in t) return t[p]; return stub; },
  set(t, p, v) { t[p] = v; return true; },
});
globalThis.window = win;
globalThis.document = new Proxy({
  getElementById(id) { if (!elements[id]) elements[id] = makeElement(id); return elements[id]; },
  querySelector() { return null; },
  querySelectorAll() { return []; },
  addEventListener() {},
  createElement() { return makeElement("created"); },
  documentElement: makeElement("html"),
}, {
  get(t, p) { if (p in t) return t[p]; return stub; },
});

const terminalInstances = [];
class Terminal {
  constructor(options = {}) {
    this.options = { ...options };
    this.disposed = false;
    terminalInstances.push(this);
  }
  loadAddon() {}
  open() {}
  focus() {}
  write() {}
  onData() {}
  onResize() {}
  dispose() { this.disposed = true; }
}
globalThis.Terminal = Terminal;
const fitInstances = [];
globalThis.FitAddon = {
  FitAddon: class {
    constructor() { this.fitCount = 0; fitInstances.push(this); }
    fit() { this.fitCount += 1; }
  },
};
const webSocketInstances = [];
globalThis.WebSocket = class {
  static OPEN = 1;
  constructor(url) {
    this.url = url;
    this.readyState = 1;
    this.closeCalls = 0;
    webSocketInstances.push(this);
  }
  send() {}
  close() { this.closeCalls += 1; this.readyState = 3; }
};
globalThis.ResizeObserver = class {
  observe() {}
  disconnect() {}
};
`

func TestTerminalPrefsChatModuleHarness(t *testing.T) {
	dir, _ := copyUIModules(t)
	script := chatHarnessPreamble + `
const chat = await import("./chat.js");
const state = await import("./state.js");

assert.ok(Array.isArray(windowListeners.storage) && windowListeners.storage.length > 0, "storage listener must be registered");
assert.equal(typeof chat.applyTerminalPrefsToOpenTerminals, "function", "applyTerminalPrefsToOpenTerminals must be exported");

chat.openAttachModal("run-1", "");
assert.equal(terminalInstances.length, 1);
const defaults = {
  fontSize: 13, lineHeight: 1,
  fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
  cursorStyle: "block", cursorBlink: true, scrollback: 1000,
};
for (const [k, v] of Object.entries(defaults)) {
  assert.equal(terminalInstances[0].options[k], v, "default attach option " + k);
}
assert.equal(terminalInstances[0].options.theme.background, "#0d0f14");

chat.openChatTerminal("proj");
assert.equal(terminalInstances.length, 2);
for (const [k, v] of Object.entries(defaults)) {
  assert.equal(terminalInstances[1].options[k], v, "default chat option " + k);
}

assert.equal(fitInstances[0].fitCount, 1);
assert.equal(fitInstances[1].fitCount, 1);
state.setTerminalPref("fontSize", 18);
assert.equal(terminalInstances[0].options.fontSize, 18);
assert.equal(terminalInstances[1].options.fontSize, 18);
assert.equal(fitInstances[0].fitCount, 2);
assert.equal(fitInstances[1].fitCount, 2);

chat.closeChatTerminal();
assert.equal(terminalInstances[1].disposed, true);
state.setTerminalPref("fontSize", 20);
assert.equal(terminalInstances[0].options.fontSize, 20);
assert.equal(terminalInstances[1].options.fontSize, 18, "disposed terminal must not be updated");

storageMap.set("lassie.terminal.fontSize", "22");
for (const fn of windowListeners.storage) fn({ key: "lassie.terminal.fontSize" });
assert.equal(terminalInstances[0].options.fontSize, 22);
assert.equal(fitInstances[0].fitCount, 4);

storageMap.set("lassie.terminal.fontSize", "24");
for (const fn of windowListeners.storage) fn({ key: "unrelated.key" });
assert.equal(terminalInstances[0].options.fontSize, 22, "unrelated storage key must not reload");
for (const fn of windowListeners.storage) fn({ key: "lassie.theme" });
assert.equal(terminalInstances[0].options.fontSize, 22, "other lassie.* storage keys must not reload terminal prefs");

storageMap.set("lassie.terminal.fontSize", "25");
for (const fn of windowListeners.storage) fn({ key: null });
assert.equal(terminalInstances[0].options.fontSize, 25, "null storage key reloads");

storageMap.set("lassie.terminal.cursorStyle", "underline");
storageMap.set("lassie.terminal.cursorBlink", "off");
for (const fn of windowListeners.storage) fn({ key: "lassie.terminal.cursorStyle" });
assert.equal(terminalInstances[0].options.cursorStyle, "underline");
assert.equal(terminalInstances[0].options.cursorBlink, false);
state.state.terminalPrefs = { ...state.state.terminalPrefs, cursorStyle: "bar" };
chat.applyTerminalPrefsToOpenTerminals();
assert.equal(terminalInstances[0].options.cursorStyle, "bar", "exported apply updates open terminals directly");
process.exit(0);
`
	runNodeScript(t, dir, "terminal_prefs_chat.mjs", script, "{}")

	storedScript := chatHarnessPreamble + `
const chat = await import("./chat.js");
chat.openAttachModal("run-1", "");
chat.openChatTerminal("proj");
assert.equal(terminalInstances.length, 2);
for (const idx of [0, 1]) {
  const opts = terminalInstances[idx].options;
  assert.equal(opts.fontSize, 20);
  assert.equal(opts.lineHeight, 1.5);
  assert.equal(opts.fontFamily, "Fira Code");
  assert.equal(opts.cursorStyle, "bar");
  assert.equal(opts.cursorBlink, false);
  assert.equal(opts.scrollback, 5000);
}
process.exit(0);
`
	stored := `{"lassie.terminal.fontSize":"20","lassie.terminal.lineHeight":"1.5","lassie.terminal.fontFamily":"Fira Code","lassie.terminal.cursorStyle":"bar","lassie.terminal.cursorBlink":"off","lassie.terminal.scrollback":"5000"}`
	runNodeScript(t, dir, "terminal_prefs_chat_stored.mjs", storedScript, stored)
}

func TestTerminalPrefsDocs(t *testing.T) {
	// Guard the Task 1 documentation contract before the Settings tab exists.
	data, err := os.ReadFile("../../../docs/glossary.md")
	if err != nil {
		t.Fatalf("read glossary: %v", err)
	}
	text := string(data)
	for _, want := range []string{"**Terminal preferences**", "lassie.terminal.fontSize", "browser-local"} {
		if !strings.Contains(text, want) {
			t.Errorf("docs/glossary.md is missing %q", want)
		}
	}
}

func TestTerminalPrefsSettingsMarkup(t *testing.T) {
	body := uiBody(t)
	start := strings.Index(body, `id="settings-terminal-panel"`)
	if start < 0 {
		t.Fatal("GET / body missing #settings-terminal-panel")
	}
	end := start + strings.Index(body[start:], `</section>`)
	panel := body[start:end]
	for _, want := range []string{
		`<input type="number" id="terminal-font-size" min="8" max="32" step="1" placeholder="13">`,
		`<input type="number" id="terminal-line-height" min="1" max="2" step="0.05" placeholder="1">`,
		`<input type="text" id="terminal-font-family" maxlength="200" placeholder="ui-monospace, SFMono-Regular, Menlo, Consolas, monospace">`,
		`<select id="terminal-cursor-style">`,
		`<option value="block">Block</option>`,
		`<option value="underline">Underline</option>`,
		`<option value="bar">Bar</option>`,
		`<button type="button" id="terminal-cursor-blink" aria-pressed="true">On</button>`,
		`<input type="number" id="terminal-scrollback" min="0" max="100000" step="1" placeholder="1000">`,
		`<button type="button" id="terminal-reset-btn">Reset to defaults</button>`,
		`default 13`, `default 1`, `default Block`, `default On`, `default 1000`,
	} {
		if !strings.Contains(panel, want) {
			t.Errorf("#settings-terminal-panel missing %q", want)
		}
	}
}

func TestTerminalPrefsSettingsForm(t *testing.T) {
	dir, _ := copyUIModules(t)
	script := chatHarnessPreamble + `
function makeControl(id, tagName) {
  const attrs = {};
  const listeners = {};
  return {
    id, tagName, value: "", textContent: "", attrs, listeners,
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    setAttribute(k, v) { attrs[k] = String(v); },
    getAttribute(k) { return attrs[k] === undefined ? null : attrs[k]; },
    removeAttribute(k) { attrs[k] = null; }
  };
}
const fontSize = makeControl("terminal-font-size", "INPUT");
const lineHeight = makeControl("terminal-line-height", "INPUT");
const fontFamily = makeControl("terminal-font-family", "INPUT");
const cursorStyle = makeControl("terminal-cursor-style", "SELECT");
const cursorBlink = makeControl("terminal-cursor-blink", "BUTTON");
const scrollback = makeControl("terminal-scrollback", "INPUT");
const resetBtn = makeControl("terminal-reset-btn", "BUTTON");
const controls = {
  "terminal-font-size": fontSize,
  "terminal-line-height": lineHeight,
  "terminal-font-family": fontFamily,
  "terminal-cursor-style": cursorStyle,
  "terminal-cursor-blink": cursorBlink,
  "terminal-scrollback": scrollback,
  "terminal-reset-btn": resetBtn
};
for (const [id, el] of Object.entries(controls)) elements[id] = el;
function fire(el, type) {
  for (const fn of (el.listeners[type] || [])) fn({ target: el });
}

const settings = await import("./settings.js");
const state = await import("./state.js");
const defaults = state.TERMINAL_PREF_DEFAULTS;

settings.renderSettingsView({ kind: "settings-terminal", name: null });
assert.equal(fontSize.value, "13");
assert.equal(lineHeight.value, "1");
assert.equal(fontFamily.value, defaults.fontFamily);
assert.equal(cursorStyle.value, "block");
assert.equal(cursorBlink.getAttribute("aria-pressed"), "true");
assert.equal(cursorBlink.textContent, "On");
assert.equal(scrollback.value, "1000");

fontSize.value = "99";
fire(fontSize, "change");
assert.equal(state.state.terminalPrefs.fontSize, 32);
assert.equal(storageMap.get("lassie.terminal.fontSize"), "32");
assert.equal(fontSize.value, "32", "clamped font size must be written back");

lineHeight.value = "0.2";
fire(lineHeight, "change");
assert.equal(state.state.terminalPrefs.lineHeight, 1);
assert.equal(storageMap.get("lassie.terminal.lineHeight"), "1");
assert.equal(lineHeight.value, "1");
lineHeight.value = "1.567";
fire(lineHeight, "change");
assert.equal(state.state.terminalPrefs.lineHeight, 1.57);
assert.equal(storageMap.get("lassie.terminal.lineHeight"), "1.57");
assert.equal(lineHeight.value, "1.57");

fontFamily.value = "Fira Code";
fire(fontFamily, "change");
assert.equal(state.state.terminalPrefs.fontFamily, "Fira Code");
assert.equal(storageMap.get("lassie.terminal.fontFamily"), "Fira Code");
assert.equal(fontFamily.value, "Fira Code");
fontFamily.value = "   ";
fire(fontFamily, "change");
assert.equal(state.state.terminalPrefs.fontFamily, defaults.fontFamily);
assert.equal(storageMap.has("lassie.terminal.fontFamily"), false, "empty font family removes key");
assert.equal(fontFamily.value, defaults.fontFamily);

cursorStyle.value = "underline";
fire(cursorStyle, "input");
assert.equal(state.state.terminalPrefs.cursorStyle, "underline");
assert.equal(storageMap.get("lassie.terminal.cursorStyle"), "underline");
cursorStyle.value = "triangle";
fire(cursorStyle, "input");
assert.equal(state.state.terminalPrefs.cursorStyle, "block");
assert.equal(cursorStyle.value, "block");

fire(cursorBlink, "click");
assert.equal(state.state.terminalPrefs.cursorBlink, false);
assert.equal(storageMap.get("lassie.terminal.cursorBlink"), "off");
assert.equal(cursorBlink.getAttribute("aria-pressed"), "false");
assert.equal(cursorBlink.textContent, "Off");
fire(cursorBlink, "click");
assert.equal(state.state.terminalPrefs.cursorBlink, true);
assert.equal(storageMap.get("lassie.terminal.cursorBlink"), "on");
assert.equal(cursorBlink.getAttribute("aria-pressed"), "true");
assert.equal(cursorBlink.textContent, "On");

scrollback.value = "999999";
fire(scrollback, "change");
assert.equal(state.state.terminalPrefs.scrollback, 100000);
assert.equal(storageMap.get("lassie.terminal.scrollback"), "100000");
assert.equal(scrollback.value, "100000");
scrollback.value = "-10";
fire(scrollback, "change");
assert.equal(state.state.terminalPrefs.scrollback, 0);
assert.equal(scrollback.value, "0");

for (const key of ["lassie.terminal.fontSize", "lassie.terminal.lineHeight", "lassie.terminal.fontFamily", "lassie.terminal.cursorStyle", "lassie.terminal.cursorBlink", "lassie.terminal.scrollback"]) {
  storageMap.set(key, key === "lassie.terminal.fontFamily" ? "Fira Code" : key === "lassie.terminal.cursorStyle" ? "bar" : key === "lassie.terminal.cursorBlink" ? "off" : "20");
}
state.reloadTerminalPrefs();
assert.equal(fontSize.value, "20");
assert.equal(cursorStyle.value, "bar");
assert.equal(cursorBlink.getAttribute("aria-pressed"), "false");
fire(resetBtn, "click");
assert.deepEqual(state.state.terminalPrefs, defaults);
for (const key of ["lassie.terminal.fontSize", "lassie.terminal.lineHeight", "lassie.terminal.fontFamily", "lassie.terminal.cursorStyle", "lassie.terminal.cursorBlink", "lassie.terminal.scrollback"]) {
  assert.equal(storageMap.has(key), false, "Reset must remove " + key);
}
assert.equal(fontSize.value, "13");
assert.equal(lineHeight.value, "1");
assert.equal(fontFamily.value, defaults.fontFamily);
assert.equal(cursorStyle.value, "block");
assert.equal(cursorBlink.getAttribute("aria-pressed"), "true");
assert.equal(cursorBlink.textContent, "On");
assert.equal(scrollback.value, "1000");

// Another browser tab changes a stored preference: the storage event reloads and refreshes the form.
storageMap.set("lassie.terminal.fontSize", "24");
for (const fn of windowListeners.storage) fn({ key: "lassie.terminal.fontSize" });
assert.equal(fontSize.value, "24");
assert.equal(state.state.terminalPrefs.fontSize, 24);
process.exit(0);
`
	runNodeScript(t, dir, "terminal_prefs_settings_form.mjs", script, "{}")
}

func TestTerminalPrefsDocsMentionsSettingsTab(t *testing.T) {
	data, err := os.ReadFile("../../../docs/glossary.md")
	if err != nil {
		t.Fatalf("read glossary: %v", err)
	}
	text := string(data)
	if !strings.Contains(text, "Settings Terminal tab") {
		t.Error("docs/glossary.md Terminal preferences entry must reference the Settings Terminal tab")
	}
}
