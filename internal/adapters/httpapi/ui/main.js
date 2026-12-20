import "./board.js";
import "./chat.js";
import "./components.js";
import "./composers.js";
import "./drawer.js";
import { applyDoctorFailure, fetchDoctorReport, renderDoctorError, renderDoctorPanel } from "./doctor.js";
import { connectEventStream, pollAll } from "./events.js";
import { computeStepDurations, formatDuration, relativeTime } from "./format.js";
import { applyTheme, updateDesktopNotifButton } from "./header.js";
import "./keyboard.js";
import "./markdown.js";
import "./modals.js";
import "./projects.js";
import { renderRoute } from "./router.js";
import { drawerEl, state } from "./state.js";
import "./toast.js";
import "./workflows.js";


  // Rewrite live duration text in place (no re-render, no scroll/focus churn)
  function updatePipelineDurations() {
    const drawerEl = document.getElementById("drawer");
    if (!drawerEl || drawerEl.hidden) return;
    const run = state.runs.find(r => r.id === state.selectedRunId);
    if (!run) return;
    const liveEls = document.querySelectorAll("#drawer-body [data-live-duration]");
    if (liveEls.length === 0) return;
    const now = Date.now();
    const createdMs = run.created_at ? new Date(run.created_at).getTime() : NaN;
    let stepDurations = null;
    liveEls.forEach(el => {
      const key = el.dataset.liveDuration || "";
      if (key === "total") {
        if (!isNaN(createdMs)) el.textContent = `total ${formatDuration(now - createdMs)}`;
        return;
      }
      if (!key.startsWith("step:")) return;
      if (!stepDurations) stepDurations = computeStepDurations(state.eventsByRun[run.id] || [], now);
      const duration = stepDurations[key.slice(5)];
      if (duration) el.textContent = formatDuration(duration.totalMs);
    });
  }

  // Rewrite card timestamps in place (no re-render, no scroll/focus churn)
  function updateRelTimes() {
    document.querySelectorAll("[data-rel-time]").forEach(el => {
      el.textContent = relativeTime(el.dataset.relTime);
    });
  }

  async function bootstrap() {
    applyTheme(state.theme);
    updateDesktopNotifButton();
    const board = document.getElementById("board-view");
    let report;
    try {
      // GET /v1/doctor is the first request: a failed setup check must not load the board.
      report = await fetchDoctorReport();
    } catch (err) {
      applyDoctorFailure();
      renderDoctorError(err && err.message ? err.message : String(err), board);
      return;
    }
    if (!report.ok) {
      applyDoctorFailure();
      renderDoctorPanel(report, board);
      return;
    }
    // Fetch right away instead of waiting for the stream to open; opening it
    // refreshes again, covering events committed in between.
    renderRoute();
    pollAll();
    connectEventStream();
    setInterval(updatePipelineDurations, 1000);
    setInterval(updateRelTimes, 1000);
  }
  bootstrap();
