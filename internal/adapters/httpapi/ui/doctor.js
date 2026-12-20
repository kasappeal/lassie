import { escapeHTML } from "./format.js";
import { state } from "./state.js";

export async function fetchDoctorReport() {
  const res = await fetch("/v1/doctor", { headers: { "Accept": "application/json" } });
  if (!res.ok) {
    let reason = `HTTP ${res.status}`;
    try {
      const body = await res.json();
      if (body && typeof body.error === "string" && body.error) {
        reason = `${reason}: ${body.error}`;
      }
    } catch (_) {}
    throw new Error(reason);
  }
  let report;
  try {
    report = await res.json();
  } catch (_) {
    throw new Error("invalid response");
  }
  if (!report || typeof report !== "object" || typeof report.ok !== "boolean" || !Array.isArray(report.checks)) {
    throw new Error("invalid response");
  }
  return report;
}

export function renderDoctorPanel(report, container) {
  if (!container) return;
  const checks = Array.isArray(report.checks) ? report.checks : [];
  const failed = checks.filter(check => check && check.ok === false);
  const passed = checks.filter(check => check && check.ok === true).length;
  const rows = failed.map(check =>
    `<div class="doctor-row"><span class="doctor-name">${escapeHTML(check.name)}</span><span class="doctor-detail">${escapeHTML(check.detail)}</span></div>`
  ).join("");
  container.innerHTML = `<section class="doctor-panel" role="alert">
  <h2 class="doctor-title">Setup check failed</h2>
  <div class="doctor-failures">${rows}</div>
  <p class="doctor-summary">${passed} other checks passed.</p>
</section>`;
}

export function renderDoctorError(reason, container) {
  if (!container) return;
  container.innerHTML = `<section class="doctor-panel doctor-error" role="alert"><p>Could not run the setup check: ${escapeHTML(reason)}</p></section>`;
}

export function applyDoctorFailure() {
  state.doctorFailed = true;
  for (const id of ["new-run-btn", "chat-btn", "projects-btn", "workflows-btn"]) {
    const el = document.getElementById(id);
    if (el) el.hidden = true;
  }
  const board = document.getElementById("board-view");
  if (board) board.hidden = false;
  for (const id of ["workflows-view", "projects-view", "chat-view"]) {
    const el = document.getElementById(id);
    if (el) el.hidden = true;
  }
}
