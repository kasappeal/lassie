import { closeChatTerminal, openChatTerminal } from "./chat.js";
import { renderDrawer } from "./drawer.js";
import { renderAll } from "./events.js";
import { loadProjectCatalog, loadProjectDetail, openProjectConfirmModal, projectHasUnsavedChanges, renderProjectDetailLoading, renderProjectListPage } from "./projects.js";
import { state } from "./state.js";
import { loadWorkflowCatalog, loadWorkflowDetail, openWorkflowConfirmModal, renderWorkflowDetailLoading, renderWorkflowListPage, workflowHasUnsavedChanges } from "./workflows.js";


  export function currentLocationHash() {
    if (typeof window === "undefined" || !window.location) return "#/";
    return window.location.hash || "#/";
  }

  function parseHashRoute(hash) {
    const raw = String(hash || "");
    if (!raw || raw === "#" || raw === "#/") return { kind: "board", name: null };
    if (!raw.startsWith("#/")) return { kind: "board", name: null };
    const path = raw.slice(2);
    if (path === "projects" || path === "projects/") return { kind: "projects", name: null };
    if (path.startsWith("projects/")) {
      let name = path.slice("projects/".length);
      try {
        name = decodeURIComponent(name);
      } catch (_) {}
      if (name) return { kind: "project-detail", name };
    }
    if (path.startsWith("chat/")) {
      let name = path.slice("chat/".length);
      try {
        name = decodeURIComponent(name);
      } catch (_) {}
      if (name) return { kind: "chat-terminal", name };
    }
    if (path === "workflows" || path === "workflows/") return { kind: "workflows", name: null };
    if (path.startsWith("workflows/")) {
      let name = path.slice("workflows/".length);
      try {
        name = decodeURIComponent(name);
      } catch (_) {}
      if (name) return { kind: "workflow-detail", name };
    }
    return { kind: "board", name: null };
  }

  function routeHash(route) {
    if (!route) return "#/";
    if (route.kind === "projects") return "#/projects";
    if (route.kind === "project-detail") return `#/projects/${encodeURIComponent(route.name || "")}`;
    if (route.kind === "chat-terminal") return `#/chat/${encodeURIComponent(route.name || "")}`;
    if (route.kind === "workflows") return "#/workflows";
    if (route.kind === "workflow-detail") return `#/workflows/${encodeURIComponent(route.name || "")}`;
    return "#/";
  }

  function crumbsForRoute(route) {
    if (!route || !route.kind || route.kind === "board") return [];
    if (route.kind === "chat-terminal") return ["Chat", route.name || ""];
    return ["Settings"];
  }

  function renderHeaderCrumbs(route) {
    const crumbs = crumbsForRoute(route);
    const sectionLi = document.getElementById("crumb-section");
    const sectionLabel = document.getElementById("crumb-section-label");
    const detailLi = document.getElementById("crumb-detail");
    const detailLabel = document.getElementById("crumb-detail-label");
    if (sectionLi) {
      sectionLi.hidden = crumbs.length < 1;
      if (typeof sectionLi.removeAttribute === "function") sectionLi.removeAttribute("aria-current");
    }
    if (sectionLabel && crumbs.length >= 1) sectionLabel.textContent = crumbs[0];
    if (detailLi) {
      detailLi.hidden = crumbs.length < 2;
      if (typeof detailLi.removeAttribute === "function") detailLi.removeAttribute("aria-current");
    }
    if (detailLabel && crumbs.length >= 2) detailLabel.textContent = crumbs[1];
    const last = crumbs.length >= 2 ? detailLi : (crumbs.length === 1 ? sectionLi : null);
    if (last && typeof last.setAttribute === "function") last.setAttribute("aria-current", "page");
  }

  function syncRouteVisibility(route) {
    const kind = route ? route.kind : "board";
    const isBoard = !kind || kind === "board";
    const isWorkflows = kind === "workflows" || kind === "workflow-detail";
    const isProjects = kind === "projects" || kind === "project-detail";
    const isChat = kind === "chat-terminal";
    const isSettings = isProjects || isWorkflows;
    const setHidden = (id, hidden) => {
      const el = document.getElementById(id);
      if (el) el.hidden = hidden;
    };
    setHidden("board-page", !isBoard);
    setHidden("board-view", !isBoard);
    setHidden("header-tools", !isBoard);
    setHidden("view-close-btn", isBoard);
    setHidden("settings-view", !isSettings);
    setHidden("chat-view", !isChat);
    setHidden("workflows-view", !isWorkflows);
    setHidden("projects-view", !isProjects);
  }

  export function updateWorkflowsMenuButton() {
    const btn = document.getElementById("workflows-btn");
    if (!btn) return;
    const active = state.routeKind === "workflows" || state.routeKind === "workflow-detail";
    if (btn.classList && typeof btn.classList.toggle === "function") {
      btn.classList.toggle("active", active);
    }
    if (typeof btn.setAttribute === "function") {
      if (active) btn.setAttribute("aria-current", "page");
      else if (typeof btn.removeAttribute === "function") btn.removeAttribute("aria-current");
    }
    const textEl = document.getElementById("workflows-menu-text");
    if (textEl) textEl.textContent = active ? "Active" : "Open";
  }

  export function updateProjectsMenuButton() {
    const btn = document.getElementById("projects-btn");
    if (!btn) return;
    const active = state.routeKind === "projects" || state.routeKind === "project-detail";
    if (btn.classList && typeof btn.classList.toggle === "function") {
      btn.classList.toggle("active", active);
    }
    if (typeof btn.setAttribute === "function") {
      if (active) btn.setAttribute("aria-current", "page");
      else if (typeof btn.removeAttribute === "function") btn.removeAttribute("aria-current");
    }
    const textEl = document.getElementById("projects-menu-text");
    if (textEl) textEl.textContent = active ? "Active" : "Open";
  }

  export function renderRoute() {
    const route = parseHashRoute(currentLocationHash());
    const nextHash = routeHash(route);
    const routeName = route.name || null;
    const changed = state.routeKind !== route.kind || state.workflowName !== routeName || state.projectName !== routeName;
    state.routeKind = route.kind;
    state.workflowName = route.kind === "workflow-detail" ? route.name : null;
    state.projectName = route.kind === "project-detail" ? route.name : null;
    state.appliedHash = nextHash;
    if (changed) {
      state.workflowSearchQuery = "";
      state.projectSearchQuery = "";
    }
    closeChatTerminal();
    syncRouteVisibility(route);
    renderHeaderCrumbs(route);
    updateWorkflowsMenuButton();
    updateProjectsMenuButton();
    if (route.kind === "board") {
      state.pendingNewWorkflow = null;
      state.workflowEditor = null;
      state.pendingNewProject = null;
      state.projectEditor = null;
      renderAll();
      return;
    }
    state.selectedRunId = null;
    state.lastDrawerSig = "";
    renderDrawer();
    if (route.kind === "chat-terminal") {
      openChatTerminal(route.name);
      return;
    }
    if (route.kind === "projects") {
      state.pendingNewProject = null;
      state.projectEditor = null;
      renderProjectListPage();
      loadProjectCatalog(true);
      return;
    }
    if (route.kind === "project-detail") {
      renderProjectDetailLoading(route.name);
      loadProjectDetail(route.name);
      return;
    }
    if (route.kind === "workflows") {
      state.pendingNewWorkflow = null;
      state.workflowEditor = null;
      renderWorkflowListPage();
      loadWorkflowCatalog(true);
      return;
    }
    renderWorkflowDetailLoading(route.name);
    loadWorkflowDetail(route.name);
  }

  export function handleHashChange() {
    const targetRoute = parseHashRoute(currentLocationHash());
    const targetHash = routeHash(targetRoute);
    const dirtyWorkflow = workflowHasUnsavedChanges();
    const dirtyProject = projectHasUnsavedChanges();
    if (state.appliedHash && targetHash !== state.appliedHash && (dirtyWorkflow || dirtyProject)) {
      const previousHash = state.appliedHash;
      if (window.history && typeof window.history.replaceState === "function") {
        window.history.replaceState(null, "", previousHash);
      }
      const openConfirm = dirtyProject ? openProjectConfirmModal : openWorkflowConfirmModal;
      openConfirm("Discard Unsaved Changes", "You have unsaved changes. Discard them and leave this page?", () => {
        if (state.workflowEditor) state.workflowEditor.dirty = false;
        if (state.projectEditor) state.projectEditor.dirty = false;
        window.location.hash = targetHash;
      }, "Discard");
      return;
    }
    renderRoute();
  }

  export function navigateHash(hash) {
    const target = hash || "#/";
    const current = currentLocationHash();
    if (current === target || (target === "#/" && current === "")) return;
    const dirtyWorkflow = workflowHasUnsavedChanges();
    const dirtyProject = projectHasUnsavedChanges();
    if (dirtyWorkflow || dirtyProject) {
      const openConfirm = dirtyProject ? openProjectConfirmModal : openWorkflowConfirmModal;
      openConfirm("Discard Unsaved Changes", "You have unsaved changes. Discard them and leave this page?", () => {
        if (state.workflowEditor) state.workflowEditor.dirty = false;
        if (state.projectEditor) state.projectEditor.dirty = false;
        window.location.hash = target;
      }, "Discard");
      return;
    }
    window.location.hash = target;
  }
