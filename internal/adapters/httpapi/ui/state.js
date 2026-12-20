  export const COLUMNS = [
    { key: "queued",           label: "Queued",             statuses: ["queued"] },
    { key: "running",          label: "Running",            statuses: ["running"] },
    { key: "waiting_for_user", label: "Waiting for user",   statuses: ["waiting_for_user"] },
    { key: "succeeded",        label: "Succeeded",          statuses: ["succeeded"] },
    { key: "failed",           label: "Failed / Cancelled", statuses: ["failed", "cancelled"] }
  ];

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

  export const state = {
    runs: [],
    projects: [],
    projectsLoaded: false,
    workflows: [],
    eventsByRun: {},
    runStatuses: new Map(),
    hasLoadedRuns: false,
    doctorFailed: false,
    theme: loadStoredTheme(),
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
