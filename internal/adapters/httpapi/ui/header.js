import { copyTextToClipboard } from "./components.js";
import { renderAll, selectRun } from "./events.js";
import { escapeHTML } from "./format.js";
import { navigateHash } from "./router.js";
import { saveDesktopNotifPref, saveStoredProjectFilter, saveStoredSwimLanesPref, saveStoredTheme, state } from "./state.js";
import { showToast } from "./toast.js";


  export function applyTheme(theme) {
    const resolved = theme === "light" ? "light" : "dark";
    state.theme = resolved;
    if (document.documentElement) {
      document.documentElement.setAttribute("data-theme", resolved);
    }
    const meta = document.querySelector && document.querySelector('meta[name="color-scheme"]');
    if (meta) {
      meta.setAttribute("content", resolved);
    }
    const btn = document.getElementById("theme-toggle-btn");
    const textEl = document.getElementById("theme-toggle-text");
    const isLight = resolved === "light";
    const actionLabel = isLight ? "Switch to dark theme" : "Switch to light theme";
    if (btn) {
      btn.setAttribute("aria-label", actionLabel);
      btn.setAttribute("aria-pressed", isLight ? "true" : "false");
      btn.title = actionLabel;
    }
    if (textEl) {
      textEl.textContent = isLight ? "Light" : "Dark";
    }
  }

  function toggleTheme() {
    const next = state.theme === "light" ? "dark" : "light";
    saveStoredTheme(next);
    applyTheme(next);
  }

  function getEnabledSettingsItems() {
    const items = [];
    for (const id of ["desktop-notif-btn", "swim-lanes-btn", "projects-btn", "workflows-btn", "theme-toggle-btn", "keybindings-btn"]) {
      const el = document.getElementById(id);
      if (el && !el.hidden && !el.disabled) {
        items.push(el);
      }
    }
    return items;
  }

  export function isSettingsMenuOpen() {
    const dropdown = document.getElementById("settings-dropdown");
    return Boolean(dropdown && !dropdown.hidden);
  }

  function openSettingsMenu() {
    const btn = document.getElementById("settings-btn");
    const dropdown = document.getElementById("settings-dropdown");
    if (!btn || !dropdown) return;
    updateDesktopNotifButton();
    updateSwimLanesButton();
    dropdown.hidden = false;
    btn.setAttribute("aria-expanded", "true");
    const items = getEnabledSettingsItems();
    if (items.length > 0 && typeof items[0].focus === "function") {
      items[0].focus();
    }
  }

  export function closeSettingsMenu(opts) {
    const returnFocus = Boolean(opts && opts.returnFocus);
    const btn = document.getElementById("settings-btn");
    const dropdown = document.getElementById("settings-dropdown");
    if (!btn || !dropdown) return;
    if (dropdown.hidden) return;
    dropdown.hidden = true;
    btn.setAttribute("aria-expanded", "false");
    if (returnFocus && typeof btn.focus === "function") {
      btn.focus();
    }
  }

  function toggleSettingsMenu() {
    if (isSettingsMenuOpen()) {
      closeSettingsMenu({ returnFocus: false });
    } else {
      openSettingsMenu();
    }
  }

  function handleSettingsMenuKeydown(e) {
    if (!isSettingsMenuOpen()) return;
    if (e.key === "Escape") {
      e.preventDefault();
      if (typeof e.stopPropagation === "function") e.stopPropagation();
      closeSettingsMenu({ returnFocus: true });
      return;
    }
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const items = getEnabledSettingsItems();
      if (items.length === 0) return;
      const currentIdx = items.indexOf(document.activeElement);
      let nextIdx = 0;
      if (e.key === "ArrowDown") {
        nextIdx = currentIdx < 0 ? 0 : (currentIdx + 1) % items.length;
      } else {
        nextIdx = currentIdx <= 0 ? items.length - 1 : currentIdx - 1;
      }
      if (typeof items[nextIdx].focus === "function") {
        items[nextIdx].focus();
      }
    }
  }

  export function updateDesktopNotifButton() {
    const btn = document.getElementById("desktop-notif-btn");
    const textEl = document.getElementById("desktop-notif-text");
    if (!btn || !textEl) return;
    if (!("Notification" in window)) {
      btn.hidden = true;
      return;
    }
    btn.hidden = false;
    const perm = Notification.permission;
    if (perm === "denied") {
      textEl.textContent = "Alerts Blocked";
      btn.disabled = true;
      btn.classList.remove("active");
      btn.title = "Browser desktop notifications are blocked for this origin";
    } else if (perm === "default") {
      textEl.textContent = "Enable Alerts";
      btn.disabled = false;
      btn.classList.remove("active");
      btn.title = "Enable browser desktop notifications when a run waits for your input";
    } else if (perm === "granted") {
      btn.disabled = false;
      if (state.desktopNotifEnabled) {
        textEl.textContent = "Alerts On";
        btn.classList.add("active");
        btn.title = "Desktop notifications enabled (click to mute)";
      } else {
        textEl.textContent = "Alerts Off";
        btn.classList.remove("active");
        btn.title = "Desktop notifications muted (click to enable)";
      }
    }
  }

  function updateSwimLanesButton() {
    const btn = document.getElementById("swim-lanes-btn");
    const textEl = document.getElementById("swim-lanes-text");
    if (btn) {
      btn.setAttribute("aria-pressed", state.swimLanes ? "true" : "false");
    }
    if (textEl) {
      textEl.textContent = state.swimLanes ? "On" : "Off";
    }
  }

  export function updateHeaderNotification() {
    const waitingCount = state.runs.filter(r => r.status === "waiting_for_user").length;
    document.title = waitingCount > 0 ? `(${waitingCount}) Lassie` : "Lassie";

    const badge = document.getElementById("waiting-badge");
    const badgeText = document.getElementById("waiting-badge-text");
    badgeText.textContent = `${waitingCount} waiting`;
    badge.classList.toggle("has-waiting", waitingCount > 0);
    badge.classList.toggle("active-filter", state.waitingOnlyFilter);
  }

  export function syncProjectSelects() {
    const filterEl = document.getElementById("project-filter");
    const modalProjEl = document.getElementById("new-run-project");
    const modalWfEl = document.getElementById("new-run-workflow");

    const projNames = state.projects.map(p => p.name);
    if (state.projectsLoaded && state.projectFilter && !projNames.includes(state.projectFilter)) {
      state.projectFilter = "";
      saveStoredProjectFilter("");
    }
    const currentFilterOptions = Array.from(filterEl.options).slice(1).map(o => o.value);
    if (JSON.stringify(projNames) !== JSON.stringify(currentFilterOptions)) {
      filterEl.innerHTML = `<option value="">All projects</option>` +
        projNames.map(name => `<option value="${escapeHTML(name)}">${escapeHTML(name)}</option>`).join("");

      const prevModalProj = modalProjEl.value;
      modalProjEl.innerHTML = projNames.length
        ? projNames.map(name => `<option value="${escapeHTML(name)}">${escapeHTML(name)}</option>`).join("")
        : `<option value="">No registered projects</option>`;
      if (projNames.includes(prevModalProj)) modalProjEl.value = prevModalProj;
    }
    if ((state.projectsLoaded || state.projectFilter === "" || projNames.includes(state.projectFilter)) && filterEl.value !== state.projectFilter) {
      filterEl.value = state.projectFilter;
    }

    const wfNames = (Array.isArray(state.workflows) ? state.workflows : []).map(w => w.name);
    const currentWfOptions = Array.from(modalWfEl.options).slice(1).map(o => o.value);
    if (JSON.stringify(wfNames) !== JSON.stringify(currentWfOptions)) {
      const prevWf = modalWfEl.value;
      modalWfEl.innerHTML = `<option value="">Coordinated (auto-triage)</option>` +
        wfNames.map(name => `<option value="${escapeHTML(name)}">${escapeHTML(name)}</option>`).join("");
      if (wfNames.includes(prevWf)) modalWfEl.value = prevWf;
    }
  }

  export function handleViewClose() {
    navigateHash("#/");
  }

  // Event Listeners
  const settingsMenuEl = document.getElementById("settings-menu");
  document.getElementById("settings-btn").addEventListener("click", (e) => {
    e.stopPropagation();
    toggleSettingsMenu();
  });
  settingsMenuEl.addEventListener("keydown", handleSettingsMenuKeydown);
  settingsMenuEl.addEventListener("focusout", (e) => {
    if (!isSettingsMenuOpen()) return;
    if (e.relatedTarget && settingsMenuEl.contains(e.relatedTarget)) return;
    closeSettingsMenu({ returnFocus: false });
  });

  document.addEventListener("click", (e) => {
    if (isSettingsMenuOpen() && settingsMenuEl && !settingsMenuEl.contains(e.target)) {
      closeSettingsMenu({ returnFocus: false });
    }
    const copyEl = e.target.closest("[data-copy]");
    if (copyEl) {
      const val = copyEl.dataset.copy;
      if (val) {
        const label = copyEl.dataset.copyLabel || "value";
        copyTextToClipboard(val).then((ok) => {
          if (ok) {
            copyEl.classList.add("copied");
            setTimeout(() => copyEl.classList.remove("copied"), 900);
            showToast("Copied " + label + ": " + val);
          } else {
            showToast("Failed to copy " + label);
          }
        });
      }
      return;
    }
    const card = e.target.closest("[data-run-id]");
    if (card) {
      state.focusedRunId = card.dataset.runId;
      selectRun(card.dataset.runId);
    }
  });

  document.addEventListener("focusin", (e) => {
    const t = e.target;
    if (t && t.dataset && t.dataset.runId) {
      state.focusedRunId = t.dataset.runId;
    }
  });

  document.getElementById("waiting-badge").addEventListener("click", () => {
    const waitingRuns = state.runs.filter(r => r.status === "waiting_for_user");
    if (waitingRuns.length === 1 && !state.waitingOnlyFilter) {
      selectRun(waitingRuns[0].id);
    }
    state.waitingOnlyFilter = !state.waitingOnlyFilter;
    state.lastBoardSig = "";
    renderAll();
  });

  document.getElementById("desktop-notif-btn").addEventListener("click", async () => {
    if (!("Notification" in window)) return;
    if (Notification.permission === "default") {
      try {
        const perm = await Notification.requestPermission();
        if (perm === "granted") {
          state.desktopNotifEnabled = true;
          saveDesktopNotifPref(true);
          showToast("Desktop notifications enabled");
        } else {
          showToast("Desktop notifications not granted");
        }
      } catch (_) {}
      updateDesktopNotifButton();
    } else if (Notification.permission === "granted") {
      state.desktopNotifEnabled = !state.desktopNotifEnabled;
      saveDesktopNotifPref(state.desktopNotifEnabled);
      updateDesktopNotifButton();
      showToast(state.desktopNotifEnabled ? "Desktop notifications enabled" : "Desktop notifications muted");
    }
  });

  export function rollProjectFilter(direction) {
    const filterEl = document.getElementById("project-filter");
    if (!filterEl || !filterEl.options || filterEl.options.length <= 1) return;
    const options = Array.from(filterEl.options);
    const nextIndex = (filterEl.selectedIndex + direction + options.length) % options.length;
    filterEl.value = options[nextIndex].value;
    state.projectFilter = filterEl.value;
    saveStoredProjectFilter(state.projectFilter);
    state.lastBoardSig = "";
    renderAll();
  }

  document.getElementById("project-filter").addEventListener("change", (e) => {
    state.projectFilter = e.target.value;
    saveStoredProjectFilter(state.projectFilter);
    state.lastBoardSig = "";
    renderAll();
  });

  document.getElementById("search-input").addEventListener("input", (e) => {
    state.searchQuery = e.target.value;
    state.lastBoardSig = "";
    renderAll();
  });

  const viewCloseBtnEl = document.getElementById("view-close-btn");
  if (viewCloseBtnEl) viewCloseBtnEl.addEventListener("click", handleViewClose);

  document.getElementById("theme-toggle-btn").addEventListener("click", () => {
    toggleTheme();
  });

  document.getElementById("swim-lanes-btn").addEventListener("click", () => {
    state.swimLanes = !state.swimLanes;
    saveStoredSwimLanesPref(state.swimLanes);
    updateSwimLanesButton();
    state.lastBoardSig = "";
    renderAll();
  });
