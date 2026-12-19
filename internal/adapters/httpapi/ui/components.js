import { escapeHTML, formatBytes } from "./format.js";
import { state } from "./state.js";


  export function stateIconSVG(status) {
    switch (status) {
      case "waiting_for_user":
        // Amber/pink attention circle with exclamation
        return `<span class="state-icon s-waiting_for_user" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.2" stroke="currentColor" stroke-width="1.8"/><path d="M8 4.5v4.2" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/><circle cx="8" cy="11.4" r="1" fill="currentColor"/></svg></span>`;
      case "running":
        // Orange half-circle
        return `<span class="state-icon s-running" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6" stroke="currentColor" stroke-width="1.8"/><path d="M8 2a6 6 0 0 1 0 12z" fill="currentColor"/></svg></span>`;
      case "queued":
      case "pending":
        // Blue/gray empty circle
        return `<span class="state-icon s-${escapeHTML(status)}" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6" stroke="currentColor" stroke-width="1.8"/></svg></span>`;
      case "succeeded":
        // Green check circle
        return `<span class="state-icon s-succeeded" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.5" fill="currentColor" fill-opacity="0.18" stroke="currentColor" stroke-width="1.6"/><path d="M5.2 8.2l2 2 3.8-4" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg></span>`;
      case "failed":
        // Red cross circle
        return `<span class="state-icon s-failed" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6.5" fill="currentColor" fill-opacity="0.18" stroke="currentColor" stroke-width="1.6"/><path d="M5.5 5.5l5 5M10.5 5.5l-5 5" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"/></svg></span>`;
      case "cancelled":
      case "skipped":
      default:
        // Gray slash circle
        return `<span class="state-icon s-${escapeHTML(status || "cancelled")}" aria-hidden="true"><svg viewBox="0 0 16 16" fill="none"><circle cx="8" cy="8" r="6" stroke="currentColor" stroke-width="1.8"/><path d="M4.2 4.2l7.6 7.6" stroke="currentColor" stroke-width="1.8"/></svg></span>`;
    }
  }

  export function statusBadgeHTML(status) {
    const s = status || "queued";
    const label = s === "waiting_for_user" ? "waiting for user" : s;
    return `<span class="badge s-${escapeHTML(s)}">${stateIconSVG(s)}<span>${escapeHTML(label)}</span></span>`;
  }

  export function workflowBadgeHTML(workflow) {
    if (!workflow) {
      return `<span class="chip triage" title="Coordinated run awaiting workflow triage">triage…</span>`;
    }
    return `<span class="chip mono">${escapeHTML(workflow)}</span>`;
  }

  function slugBadgeHTML(task) {
    const slug = ((task && task.slug) || "").toLowerCase();
    if (!slug) return "";
    return `<span class="chip slug" data-copy="${escapeHTML(slug)}" data-copy-label="slug" title="Click to copy slug: ${escapeHTML(slug)}">${escapeHTML(slug)}</span>`;
  }

  export function renderDrawerTopBadgesHTML(run) {
    const shortUuid = String(run.id || "").split("-")[0];
    return `
      <div class="drawer-top-badges">
        <span class="chip">${escapeHTML(run.project)}</span>
        ${workflowBadgeHTML(run.workflow)}
        ${slugBadgeHTML(run.task)}
        ${run.source ? `<span class="chip mono" title="Source: ${escapeHTML(run.source)}">${escapeHTML(run.source)}</span>` : ""}
        <span id="drawer-run-id" class="cid" data-copy="${escapeHTML(run.id)}" data-copy-label="ID" title="Click to copy ID: ${escapeHTML(run.id)}">${escapeHTML(shortUuid)}</span>
        <span id="drawer-status-badge">${statusBadgeHTML(run.status)}</span>
      </div>
    `;
  }

  export function renderTaskPromptHTML(run) {
    const input = (run.task && run.task.input) || "";
    const promptKey = `${run.id}:prompt`;
    const isExpanded = Boolean(state.openDetailsKeys && state.openDetailsKeys.has(promptKey));
    const lineCount = input ? input.split(/\r\n|\r|\n/).length : 0;
    const isLong = lineCount > 30 || input.length > 2400;
    const boxClass = isExpanded ? "task-box expanded" : "task-box clamped";
    const toggleBtn = (isLong || isExpanded)
      ? `<button type="button" id="task-prompt-toggle" class="task-prompt-toggle" data-prompt-key="${escapeHTML(promptKey)}" aria-expanded="${isExpanded ? "true" : "false"}">${isExpanded ? "Show less" : "Show all"}</button>`
      : `<button type="button" id="task-prompt-toggle" class="task-prompt-toggle" data-prompt-key="${escapeHTML(promptKey)}" aria-expanded="false" hidden>Show all</button>`;
    return `<div id="drawer-task-box" class="${boxClass}">${escapeHTML(input)}</div>${toggleBtn}`;
  }

  export async function copyTextToClipboard(text) {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      try {
        await navigator.clipboard.writeText(text);
        return true;
      } catch (_) {}
    }
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.setAttribute("readonly", "");
    ta.style.position = "fixed";
    ta.style.top = "-9999px";
    ta.style.left = "-9999px";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try {
      ok = document.execCommand("copy");
    } catch (_) {
      ok = false;
    }
    document.body.removeChild(ta);
    return ok;
  }

  export function renderStepProgressHTML(steps) {
    if (!steps || steps.length === 0) {
      return `<span class="rel-time">no steps yet</span>`;
    }
    const done = steps.filter(st => (st.status || "pending") === "succeeded").length;
    const pct = Math.round((done / steps.length) * 100);
    const label = `${done} of ${steps.length} steps done (${pct}%)`;
    return `<div class="step-progress" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="${pct}" aria-label="${escapeHTML(label)}" title="${escapeHTML(label)}">` +
      `<div class="step-progress-fill" style="width:${pct}%"></div></div>`;
  }

  export function artifactsBadgeHTML(artifacts) {
    const count = (artifacts || []).length;
    if (!count) return "";
    const paperclipSVG = `<svg width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l9.19-9.19a4 4 0 0 1 5.66 5.66l-9.2 9.19a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>`;
    const label = `${count} artifact${count === 1 ? "" : "s"}`;
    return `<span class="chip artifacts-chip" title="${label}" aria-label="${label}">${paperclipSVG}${count}</span>`;
  }

  function artifactGroupLabel(artifact) {
    if (artifact.origin === "task") return "Attached to the task";
    if (artifact.origin === "run") return "Run";
    return `Step ${artifact.step} · attempt ${artifact.attempt}`;
  }

  // groupArtifacts keeps the API order and groups artifacts by origin (and
  // step attempt), each group placed where its first artifact appears.
  function groupArtifacts(artifacts) {
    const groups = [];
    const byLabel = {};
    (artifacts || []).forEach(artifact => {
      const label = artifactGroupLabel(artifact);
      if (!byLabel[label]) {
        byLabel[label] = { label, items: [] };
        groups.push(byLabel[label]);
      }
      byLabel[label].items.push(artifact);
    });
    return groups;
  }

  function artifactURL(runId, artifact, download) {
    return `/v1/runs/${encodeURIComponent(runId)}/artifacts/${encodeURIComponent(artifact.id)}${download ? "?download=1" : ""}`;
  }

  export function renderArtifactsHTML(run) {
    const artifacts = run.artifacts || [];
    if (!artifacts.length) return "";
    const groupsHTML = groupArtifacts(artifacts).map(group => {
      const itemsHTML = group.items.map(artifact => {
        const url = artifactURL(run.id, artifact, false);
        const name = String(artifact.name || "");
        const isImage = String(artifact.content_type || "").startsWith("image/");
        const ext = name.includes(".") ? name.split(".").pop().slice(0, 4) : "file";
        const preview = isImage
          ? `<a class="artifact-thumb" href="${escapeHTML(url)}" target="_blank" rel="noopener" tabindex="-1"><img src="${escapeHTML(url)}" alt="" loading="lazy"></a>`
          : `<span class="artifact-icon" aria-hidden="true">${escapeHTML(ext)}</span>`;
        return `
          <li class="artifact-item">
            ${preview}
            <span class="artifact-text">
              <a class="artifact-name" href="${escapeHTML(url)}" target="_blank" rel="noopener" title="Open ${escapeHTML(name)}">${escapeHTML(name)}</a>
              <span class="artifact-meta">${escapeHTML(formatBytes(artifact.size))} · ${escapeHTML(String(artifact.content_type || "").split(";")[0])}</span>
            </span>
            <a class="artifact-download" href="${escapeHTML(artifactURL(run.id, artifact, true))}" download="${escapeHTML(name)}" aria-label="Download ${escapeHTML(name)}" title="Download">↓</a>
          </li>`;
      }).join("");
      return `
        <div class="artifact-group">
          <div class="artifact-group-title">${escapeHTML(group.label)}</div>
          <ul class="artifact-list">${itemsHTML}</ul>
        </div>`;
    }).join("");
    return `
      <section id="drawer-artifacts">
        <div class="section-title">
          <span>Artifacts</span>
          <span class="chip">${artifacts.length} file${artifacts.length === 1 ? "" : "s"}</span>
        </div>
        ${groupsHTML}
      </section>
    `;
  }
