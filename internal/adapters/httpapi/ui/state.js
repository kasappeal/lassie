  export const COLUMNS = [
    { key: "queued",           label: "Queued",             statuses: ["queued"] },
    { key: "running",          label: "Running",            statuses: ["running"] },
    { key: "waiting_for_user", label: "Waiting for user",   statuses: ["waiting_for_user"] },
    { key: "succeeded",        label: "Succeeded",          statuses: ["succeeded"] },
    { key: "failed",           label: "Failed / Cancelled", statuses: ["failed", "cancelled"] }
  ];

  export const PROJECTS_HASH = "#/settings/projects";
  export const WORKFLOWS_HASH = "#/settings/workflows";

  export function projectHash(name) {
    return `${PROJECTS_HASH}/${encodeURIComponent(name || "")}`;
  }

  export function workflowHash(name) {
    return `${WORKFLOWS_HASH}/${encodeURIComponent(name || "")}`;
  }

  export const SETTINGS_TABS = [
    { key: "projects", label: "Projects", hash: "#/settings/projects", kinds: ["projects", "project-detail"] },
    { key: "workflows", label: "Workflows", hash: "#/settings/workflows", kinds: ["workflows", "workflow-detail"] },
    { key: "ui", label: "UI", hash: "#/settings/ui", kinds: ["settings-ui"] },
    { key: "terminal", label: "Terminal", hash: "#/settings/terminal", kinds: ["settings-terminal"] },
    { key: "keybindings", label: "Keybindings", hash: "#/settings/keybindings", kinds: ["settings-keybindings"] }
  ];

  export function settingsTabForKind(kind) {
    const tab = SETTINGS_TABS.find(item => item.kinds.includes(kind));
    return tab ? tab.key : null;
  }

  const PROJECT_FILTER_STORAGE_KEY = "lassie.projectFilter";
  const SWIM_LANES_STORAGE_KEY = "lassie.swimLanes";
  const THEME_STORAGE_KEY = "lassie.theme";

  function loadStoredTheme() {
    try {
      return localStorage.getItem(THEME_STORAGE_KEY) === "light" ? "light" : "dark";
    } catch (_) {
      return "dark";
    }
  }

  export function saveStoredTheme(theme) {
    try {
      localStorage.setItem(THEME_STORAGE_KEY, theme === "light" ? "light" : "dark");
    } catch (_) {}
  }

  function loadStoredProjectFilter() {
    try {
      return localStorage.getItem(PROJECT_FILTER_STORAGE_KEY) || "";
    } catch (_) {
      return "";
    }
  }

  export function saveStoredProjectFilter(value) {
    try {
      if (value) {
        localStorage.setItem(PROJECT_FILTER_STORAGE_KEY, value);
      } else {
        localStorage.removeItem(PROJECT_FILTER_STORAGE_KEY);
      }
    } catch (_) {}
  }
  
  function loadDesktopNotifPref() {
    try {
      return localStorage.getItem("lassie.desktopNotifications") !== "off";
    } catch (_) {
      return true;
    }
  }

  export function saveDesktopNotifPref(enabled) {
    try {
      localStorage.setItem("lassie.desktopNotifications", enabled ? "on" : "off");
    } catch (_) {}
  }

  function loadStoredSwimLanesPref() {
    try {
      return localStorage.getItem(SWIM_LANES_STORAGE_KEY) === "on";
    } catch (_) {
      return false;
    }
  }

  export function saveStoredSwimLanesPref(enabled) {
    try {
      localStorage.setItem(SWIM_LANES_STORAGE_KEY, enabled ? "on" : "off");
    } catch (_) {}
  }


  export const TERMINAL_PREF_DEFAULTS = {
    fontSize: 13,
    lineHeight: 1,
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
    cursorStyle: "block",
    cursorBlink: true,
    scrollback: 1000
  };

  const TERMINAL_PREF_KEYS = {
    fontSize: "lassie.terminal.fontSize",
    lineHeight: "lassie.terminal.lineHeight",
    fontFamily: "lassie.terminal.fontFamily",
    cursorStyle: "lassie.terminal.cursorStyle",
    cursorBlink: "lassie.terminal.cursorBlink",
    scrollback: "lassie.terminal.scrollback"
  };

  const TERMINAL_PREF_FIELDS = ["fontSize", "lineHeight", "fontFamily", "cursorStyle", "cursorBlink", "scrollback"];

  export const terminalPrefsListeners = new Set();

  // xterm's DOM renderer interpolates fontFamily unescaped into a <style>
  // element, so a value reaching it must not be able to close the declaration
  // or the rule. Allow only letters, digits, spaces, and , ' " . _ - with
  // balanced quotes; anything else falls back to the default.
  function isSafeFontFamily(value) {
    if (!/^[\p{L}\p{N} ,'"._-]+$/u.test(value)) return false;
    const count = (ch) => value.split(ch).length - 1;
    return count('"') % 2 === 0 && count("'") % 2 === 0;
  }

  function normalizeTerminalField(field, raw) {
    if (typeof raw !== "string") return TERMINAL_PREF_DEFAULTS[field];
    const value = raw.trim();
    if (field === "fontSize") {
      if (value === "") return TERMINAL_PREF_DEFAULTS.fontSize;
      const n = Number(value);
      if (!Number.isFinite(n)) return TERMINAL_PREF_DEFAULTS.fontSize;
      return Math.min(32, Math.max(8, Math.round(n)));
    }
    if (field === "lineHeight") {
      if (value === "") return TERMINAL_PREF_DEFAULTS.lineHeight;
      const n = Number(value);
      if (!Number.isFinite(n)) return TERMINAL_PREF_DEFAULTS.lineHeight;
      const clamped = Math.min(2, Math.max(1, n));
      return Math.round(clamped * 100) / 100;
    }
    if (field === "fontFamily") {
      if (value === "") return TERMINAL_PREF_DEFAULTS.fontFamily;
      const family = value.slice(0, 200);
      return isSafeFontFamily(family) ? family : TERMINAL_PREF_DEFAULTS.fontFamily;
    }
    if (field === "cursorStyle") {
      return value === "block" || value === "underline" || value === "bar" ? value : TERMINAL_PREF_DEFAULTS.cursorStyle;
    }
    if (field === "cursorBlink") {
      if (value === "on") return true;
      if (value === "off") return false;
      return TERMINAL_PREF_DEFAULTS.cursorBlink;
    }
    if (field === "scrollback") {
      if (value === "") return TERMINAL_PREF_DEFAULTS.scrollback;
      const n = Number(value);
      if (!Number.isFinite(n)) return TERMINAL_PREF_DEFAULTS.scrollback;
      return Math.min(100000, Math.max(0, Math.round(n)));
    }
    return TERMINAL_PREF_DEFAULTS[field];
  }

  export function normalizeTerminalPrefs(raw) {
    const source = raw && (typeof raw === "object" || typeof raw === "function") ? raw : {};
    const out = {};
    for (const field of TERMINAL_PREF_FIELDS) {
      let value;
      try {
        value = source[field];
      } catch (_) {
        value = undefined;
      }
      out[field] = normalizeTerminalField(field, value);
    }
    return out;
  }

  export function loadTerminalPrefs() {
    const raw = {};
    for (const field of TERMINAL_PREF_FIELDS) {
      try {
        raw[field] = localStorage.getItem(TERMINAL_PREF_KEYS[field]);
      } catch (_) {
        raw[field] = undefined;
      }
    }
    return normalizeTerminalPrefs(raw);
  }

  function notifyTerminalPrefsChanged() {
    for (const listener of Array.from(terminalPrefsListeners)) {
      try {
        listener();
      } catch (_) {}
    }
  }

  export function setTerminalPref(key, value) {
    if (!Object.prototype.hasOwnProperty.call(TERMINAL_PREF_KEYS, key)) return;
    let raw;
    if (key === "cursorBlink") {
      raw = value === true || value === "on" || value === "true" ? "on" : "off";
    } else if (value === null || value === undefined) {
      raw = undefined;
    } else {
      raw = typeof value === "string" ? value : String(value);
    }
    const normalized = normalizeTerminalField(key, raw);
    state.terminalPrefs = { ...state.terminalPrefs, [key]: normalized };
    try {
      if (key === "fontFamily" && (typeof raw !== "string" || raw.trim() === "")) {
        localStorage.removeItem(TERMINAL_PREF_KEYS[key]);
      } else if (key === "cursorBlink") {
        localStorage.setItem(TERMINAL_PREF_KEYS[key], normalized ? "on" : "off");
      } else {
        localStorage.setItem(TERMINAL_PREF_KEYS[key], String(normalized));
      }
    } catch (_) {}
    notifyTerminalPrefsChanged();
  }

  export function resetTerminalPrefs() {
    for (const field of TERMINAL_PREF_FIELDS) {
      try {
        localStorage.removeItem(TERMINAL_PREF_KEYS[field]);
      } catch (_) {}
    }
    state.terminalPrefs = { ...TERMINAL_PREF_DEFAULTS };
    notifyTerminalPrefsChanged();
  }

  export function reloadTerminalPrefs() {
    state.terminalPrefs = loadTerminalPrefs();
    notifyTerminalPrefsChanged();
  }

  export function terminalOptionsFromPrefs(prefs) {
    const p = prefs || TERMINAL_PREF_DEFAULTS;
    return {
      cursorBlink: p.cursorBlink,
      cursorStyle: p.cursorStyle,
      fontSize: p.fontSize,
      fontFamily: p.fontFamily,
      lineHeight: p.lineHeight,
      scrollback: p.scrollback
    };
  }

  export const state = {
    runs: [],
    projects: [],
    projectsLoaded: false,
    workflows: [],
    eventsByRun: {},
    runStatuses: new Map(),
    hasLoadedRuns: false,
    theme: loadStoredTheme(),
    terminalPrefs: loadTerminalPrefs(),
    desktopNotifEnabled: loadDesktopNotifPref(),
    swimLanes: loadStoredSwimLanesPref(),
    selectedRunId: null,
    focusedRunId: null,
    cancelTargetRunId: null,
    deleteTargetRunId: null,
    projectFilter: loadStoredProjectFilter(),
    waitingOnlyFilter: false,
    searchQuery: "",
    lastBoardSig: "",
    lastDrawerSig: "",
    openDetailsKeys: new Set(),
    selectedStepByRun: {},
    newRunSubmitting: false,
    newRunFiles: [],
    answerSubmitting: false,
    messageSubmitting: false,
    rerunSubmitting: false,
    routeKind: "board",
    workflowName: null,
    projectName: null,
    appliedHash: "#/",
    workflowCatalog: [],
    workflowCatalogLoaded: false,
    workflowCatalogLoading: false,
    workflowCatalogError: "",
    workflowSearchQuery: "",
    workflowEditor: null,
    harnessProfiles: null,
    pendingNewWorkflow: null,
    workflowConfirmAction: null,
    workflowNameModalAction: null,
    projectCatalog: [],
    projectCatalogLoaded: false,
    projectCatalogLoading: false,
    projectCatalogError: "",
    projectSearchQuery: "",
    projectEditor: null,
    pendingNewProject: null,
    projectConfirmAction: null,
    projectNameModalAction: null
  };

  export const drawerEl = document.getElementById("drawer");
  export const errEl = document.getElementById("new-run-error");
  export const newRunInputEl = document.getElementById("new-run-input");
  export const newRunHighlightEl = document.getElementById("new-run-input-highlight");
