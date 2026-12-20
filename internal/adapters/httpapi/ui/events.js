import { filteredRuns, renderBoardView } from "./board.js";
import { renderDrawer } from "./drawer.js";
import { syncProjectSelects, updateHeaderNotification } from "./header.js";
import { updateProjectsMenuButton, updateWorkflowsMenuButton } from "./router.js";
import { state } from "./state.js";
import { notifyRunWaiting } from "./toast.js";


  export function renderAll() {
    updateHeaderNotification();
    syncProjectSelects();
    updateWorkflowsMenuButton();
    updateProjectsMenuButton();

    if (state.routeKind && state.routeKind !== "board") {
      renderDrawer();
      return;
    }
    const runs = filteredRuns();
    renderBoardView(runs);
    renderDrawer();
  }

  export async function fetchJSON(url) {
    const res = await fetch(url, { headers: { "Accept": "application/json" } });
    if (!res.ok) throw new Error(`${url} returned ${res.status}`);
    return res.json();
  }

  let pollInFlight = false;
  let pollQueued = false;
  export async function pollAll() {
    // A call during a fetch runs once after it, so no event's update is lost.
    if (pollInFlight) {
      pollQueued = true;
      return;
    }
    pollInFlight = true;
    const syncInd = document.getElementById("sync-indicator");
    const syncText = document.getElementById("sync-text");
    try {
      const promises = [
        fetchJSON("/v1/runs"),
        fetchJSON("/v1/projects"),
        fetchJSON("/v1/workflows")
      ];
      const selId = state.selectedRunId;
      if (selId) {
        promises.push(fetchJSON(`/v1/runs/${encodeURIComponent(selId)}/events`).catch(() => null));
      }

      const [runs, projects, workflows, events] = await Promise.all(promises);
      const nextRuns = Array.isArray(runs) ? runs : [];

      if (!state.hasLoadedRuns) {
        nextRuns.forEach(r => {
          if (r && r.id) state.runStatuses.set(r.id, r.status);
        });
        state.hasLoadedRuns = true;
      } else {
        const newlyWaiting = [];
        const nextStatuses = new Map();
        nextRuns.forEach(r => {
          if (!r || !r.id) return;
          const prevStatus = state.runStatuses.get(r.id);
          if (r.status === "waiting_for_user" && prevStatus !== "waiting_for_user") {
            newlyWaiting.push(r);
          }
          nextStatuses.set(r.id, r.status);
        });
        state.runStatuses = nextStatuses;
        newlyWaiting.forEach(notifyRunWaiting);
      }

      state.runs = nextRuns;
      state.projects = Array.isArray(projects) ? projects : [];
      state.projectsLoaded = true;
      state.workflows = Array.isArray(workflows) ? workflows : [];
      if (selId && Array.isArray(events)) {
        state.eventsByRun[selId] = events;
      }

      syncInd.classList.remove("err");
      syncText.textContent = "Live";
      renderAll();
    } catch (err) {
      syncInd.classList.add("err");
      syncText.textContent = "Offline";
    } finally {
      pollInFlight = false;
      if (pollQueued) {
        pollQueued = false;
        pollAll();
      }
    }
  }

  // Live updates: every ledger event refreshes the board, a burst of events
  // costs one refresh, and each (re)connect refreshes too, so changes made
  // while offline are picked up.
  let refreshTimer = null;
  function scheduleRefresh() {
    if (refreshTimer) return;
    refreshTimer = setTimeout(() => {
      refreshTimer = null;
      pollAll();
    }, 100);
  }

  export function connectEventStream() {
    const source = new EventSource("/v1/events/stream");
    source.onopen = () => { pollAll(); };
    source.onmessage = () => { scheduleRefresh(); };
    source.onerror = () => {
      document.getElementById("sync-indicator").classList.add("err");
      document.getElementById("sync-text").textContent = "Offline";
      // EventSource retries dropped connections itself, but gives up for
      // good after an HTTP error response.
      if (source.readyState === EventSource.CLOSED) {
        setTimeout(connectEventStream, 3000);
      }
    };
  }

  export async function selectRun(runId) {
    state.selectedRunId = runId;
    renderAll();
    if (runId) {
      try {
        const events = await fetchJSON(`/v1/runs/${encodeURIComponent(runId)}/events`);
        if (Array.isArray(events)) {
          state.eventsByRun[runId] = events;
          renderDrawer();
        }
      } catch (_) {}
    }
  }
