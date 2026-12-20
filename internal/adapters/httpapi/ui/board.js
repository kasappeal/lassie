import { artifactsBadgeHTML, renderStepProgressHTML, stateIconSVG, workflowBadgeHTML } from "./components.js";
import { displayTaskTitle, escapeHTML, relativeTime } from "./format.js";
import { COLUMNS, state } from "./state.js";


  export function filteredRuns() {
    const q = state.searchQuery.trim().toLowerCase();
    return state.runs.filter(run => {
      if (state.projectFilter && run.project !== state.projectFilter) return false;
      if (state.waitingOnlyFilter && run.status !== "waiting_for_user") return false;
      if (q) {
        const idMatch = (run.id || "").toLowerCase().includes(q);
        const wfMatch = (run.workflow || "triage").toLowerCase().includes(q);
        const titleMatch = ((run.task && run.task.title) || "").toLowerCase().includes(q);
        const slugMatch = ((run.task && run.task.slug) || "").toLowerCase().includes(q);
        const taskMatch = ((run.task && run.task.input) || "").toLowerCase().includes(q);
        const projMatch = (run.project || "").toLowerCase().includes(q);
        if (!idMatch && !wfMatch && !titleMatch && !slugMatch && !taskMatch && !projMatch) return false;
      }
      return true;
    });
  }

  function renderRunCardHTML(run) {
    const isSel = state.selectedRunId === run.id;
    const taskTitle = displayTaskTitle(run.task);
    const ariaLabel = `${taskTitle} (${run.status || "queued"}, ${run.project || ""})`;
    return `
      <article class="kcard s-${escapeHTML(run.status)}${isSel ? " sel" : ""}" data-run-id="${escapeHTML(run.id)}" tabindex="-1" role="button" aria-label="${escapeHTML(ariaLabel)}">
        <div class="card-title" title="${escapeHTML(taskTitle)}">${escapeHTML(taskTitle)}</div>
        <div class="card-badges">
          <span class="chip">${escapeHTML(run.project)}</span>
          ${workflowBadgeHTML(run.workflow)}
          ${artifactsBadgeHTML(run.artifacts)}
        </div>
        <div class="card-foot">
          ${renderStepProgressHTML(run.steps)}
          <span class="rel-time" title="${escapeHTML(run.created_at)}" data-rel-time="${escapeHTML(run.created_at)}">${escapeHTML(relativeTime(run.created_at))}</span>
        </div>
      </article>
    `;
  }

  export function findCardElementByRunId(runId) {
    if (!runId) return null;
    const boardEl = document.getElementById("board-view");
    if (!boardEl || typeof boardEl.querySelectorAll !== "function") return null;
    const cards = Array.from(boardEl.querySelectorAll(".kcard[data-run-id]"));
    return cards.find(c => (c.dataset && c.dataset.runId) === runId) || null;
  }

  export function renderBoardView(runs) {
    const boardEl = document.getElementById("board-view");
    const sig = JSON.stringify({
      runs,
      selectedRunId: state.selectedRunId,
      relBucket: Math.floor(Date.now() / 15000),
      swimLanes: state.swimLanes
    });
    if (sig === state.lastBoardSig) return;
    state.lastBoardSig = sig;

    const activeEl = document.activeElement;
    const activeCardId = activeEl && activeEl.dataset && activeEl.dataset.runId ? activeEl.dataset.runId : null;
    if (activeCardId) {
      state.focusedRunId = activeCardId;
    }
    const shouldRestoreCardFocus = Boolean(activeCardId);

    const projectNames = [];
    runs.forEach(r => {
      const project = String(r.project || "");
      if (!projectNames.includes(project)) projectNames.push(project);
    });
    const lanesMode = Boolean(state.swimLanes) && projectNames.length > 1;

    // Preserve vertical scroll per column in flat mode, or per board in lanes mode
    const colScrolls = {};
    if (!lanesMode) {
      boardEl.querySelectorAll(".col-body[data-col]").forEach(el => {
        colScrolls[el.dataset.col] = el.scrollTop;
      });
    }
    const boardScrollTop = lanesMode ? boardEl.scrollTop : 0;

    const byCol = {};
    const statusToCol = {};
    const fallbackColKey = COLUMNS[COLUMNS.length - 1].key;
    COLUMNS.forEach(c => {
      byCol[c.key] = [];
      (c.statuses || [c.key]).forEach(st => { statusToCol[st] = c.key; });
    });
    runs.forEach(r => {
      const k = statusToCol[r.status] || fallbackColKey;
      byCol[k].push(r);
    });

    if (boardEl.classList && typeof boardEl.classList.toggle === "function") {
      boardEl.classList.toggle("lanes", lanesMode);
    }

    if (!lanesMode) {
      boardEl.innerHTML = COLUMNS.map(col => {
        const list = byCol[col.key] || [];
        const isWaitingCol = col.key === "waiting_for_user" && list.length > 0;
        return `
        <section class="col s-${escapeHTML(col.key)}${isWaitingCol ? " col-waiting" : ""}">
          <header class="col-head">
            ${stateIconSVG(col.icon || col.key)}
            <span>${escapeHTML(col.label)}</span>
            <span class="count">${list.length}</span>
          </header>
          <div class="col-body" data-col="${escapeHTML(col.key)}">
            ${list.length ? list.map(renderRunCardHTML).join("") : `<div class="col-empty">No runs</div>`}
          </div>
        </section>
      `;
      }).join("");
    } else {
      const sortedProjects = projectNames.slice().sort((a, b) => String(a).localeCompare(String(b)));
      const laneByProject = {};
      sortedProjects.forEach(project => {
        laneByProject[project] = {};
        COLUMNS.forEach(col => { laneByProject[project][col.key] = []; });
      });
      runs.forEach(r => {
        const project = String(r.project || "");
        const k = statusToCol[r.status] || fallbackColKey;
        laneByProject[project][k].push(r);
      });
      const head = COLUMNS.map(col => {
        const total = byCol[col.key] ? byCol[col.key].length : 0;
        return `
          <div class="col-head" data-col="${escapeHTML(col.key)}">
            ${stateIconSVG(col.icon || col.key)}
            <span>${escapeHTML(col.label)}</span>
            <span class="count">${total}</span>
          </div>
        `;
      }).join("");
      const lanes = sortedProjects.map(project => {
        const cells = COLUMNS.map(col => {
          const list = laneByProject[project][col.key] || [];
          return `
            <div class="lane-cell" data-col="${escapeHTML(col.key)}" data-project="${escapeHTML(project)}">
              ${list.length ? list.map(renderRunCardHTML).join("") : `<div class="col-empty">No runs</div>`}
            </div>
          `;
        }).join("");
        return `
          <div class="lane" data-project="${escapeHTML(project)}">
            <div class="col-head">${escapeHTML(project)}</div>
            <div class="lane-cols">
              ${cells}
            </div>
          </div>
        `;
      }).join("");
      boardEl.innerHTML = `<div class="lane-cols-head">${head}</div>${lanes}`;
    }

    if (!lanesMode) {
      boardEl.querySelectorAll(".col-body[data-col]").forEach(el => {
        if (colScrolls[el.dataset.col] !== undefined) {
          el.scrollTop = colScrolls[el.dataset.col];
        }
      });
    } else {
      boardEl.scrollTop = boardScrollTop;
    }

    if (state.focusedRunId) {
      const cardEl = findCardElementByRunId(state.focusedRunId);
      if (!cardEl) {
        state.focusedRunId = null;
      } else if (shouldRestoreCardFocus && typeof cardEl.focus === "function") {
        cardEl.focus({ preventScroll: true });
      }
    }
  }
