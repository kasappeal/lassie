import { openAttachModal } from "./chat.js";
import { renderArtifactsHTML, renderDrawerTopBadgesHTML, renderTaskPromptHTML, stateIconSVG, statusBadgeHTML } from "./components.js";
import { handleFailedRerunKeydown, handleRunningMessageKeydown, handleWaitingAnswerKeydown, syncFailedRerunComposer, syncRunningMessageComposer, syncWaitingAnswerComposer } from "./composers.js";
import { pollAll, selectRun } from "./events.js";
import { computeStepDurations, displayTaskTitle, escapeHTML, formatDuration, formatTimestamp, shortID } from "./format.js";
import { drawerEl, state } from "./state.js";
import { showToast } from "./toast.js";


  function dagNodeHTML(st, selectedStepId, stepDurations, attachSteps) {
    const s = st.status || "pending";
    const isSelected = selectedStepId === st.step_id;
    const attemptHTML = st.attempts && st.attempts > 0
      ? `<span class="attempt-badge">attempt ${escapeHTML(st.attempts)}</span>`
      : "";
    const duration = stepDurations[st.step_id];
    const liveAttr = duration && duration.openStart !== null
      ? ` data-live-duration="step:${escapeHTML(st.step_id)}"`
      : "";
    const timeHTML = duration
      ? `<span class="dag-step-time" title="time spent on this step"${liveAttr}>${formatDuration(duration.totalMs)}</span>`
      : "";
    return `
        <div class="dag-node s-${escapeHTML(s)}${isSelected ? " selected" : ""}" role="button" tabindex="0" aria-pressed="${isSelected ? "true" : "false"}" data-step-id="${escapeHTML(st.step_id)}">
          <div class="dag-node-head">
            <span class="dag-step-id" title="${escapeHTML(st.step_id)}">${escapeHTML(st.step_id)}</span>
            ${attemptHTML}
            ${stateIconSVG(s)}
          </div>
          ${timeHTML}
          ${attachSteps && attachSteps.has(st.step_id) ? `<button type="button" class="dag-attach" data-attach-step="${escapeHTML(st.step_id)}" title="Open this step's terminal">Attach</button>` : ""}
        </div>
      `;
  }

  function dagArrowHTML(arrowClass) {
    return `
          <div class="dag-arrow ${arrowClass}" aria-hidden="true">
            <svg viewBox="0 0 28 16">
              <line x1="0" y1="8" x2="22" y2="8" stroke="currentColor" stroke-width="1.8"/>
              <path d="M18 3.5L24.5 8L18 12.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>
            </svg>
          </div>
        `;
  }

  // Consecutive steps sharing a non-empty group id form one parallel-branch
  // unit; groupless steps stay single-step units.
  function dagUnits(steps) {
    const units = [];
    steps.forEach(st => {
      const group = st.group || "";
      const last = units[units.length - 1];
      if (group && last && last.group === group) {
        last.steps.push(st);
        return;
      }
      units.push({ group, steps: [st] });
    });
    return units;
  }

  // A branch is one pseudo-node: done when all children succeeded, active when
  // any child runs, so its arrows colour like a single node's would.
  function dagUnitStatus(unit) {
    if (!unit.group) return unit.steps[0].status || "pending";
    const statuses = unit.steps.map(st => st.status || "pending");
    if (statuses.every(s => s === "succeeded")) return "succeeded";
    if (statuses.some(s => s === "running")) return "running";
    return "pending";
  }

  function dagUnitHTML(unit, selectedStepId, stepDurations, attachSteps) {
    if (!unit.group) return dagNodeHTML(unit.steps[0], selectedStepId, stepDurations, attachSteps);
    const nodes = unit.steps.map(st => dagNodeHTML(st, selectedStepId, stepDurations, attachSteps)).join("");
    return `
        <div class="dag-branch" data-group="${escapeHTML(unit.group)}">
          <div class="dag-branch-head"><span class="dag-step-id" title="${escapeHTML(unit.group)}">${escapeHTML(unit.group)}</span></div>${nodes}</div>
      `;
  }

  function renderDAGRowHTML(run) {
    const steps = run.steps || [];
    if (steps.length === 0) {
      return `
        <div class="dag-row-wrap">
          <div class="dag-row">
            <div class="dag-node s-${escapeHTML(run.status)}">
              <div class="dag-node-head">
                <span class="dag-step-id">${run.workflow ? escapeHTML(run.workflow) : "coordinator triage"}</span>
                ${stateIconSVG(run.status)}
              </div>
            </div>
          </div>
        </div>
      `;
    }

    const selectedStepId = (state.selectedStepByRun && state.selectedStepByRun[run.id]) || null;
    const stepDurations = computeStepDurations(state.eventsByRun[run.id] || [], Date.now());
    const units = dagUnits(steps);
    const attachSteps = new Set(run.attachable
      ? steps.filter(st => run.metadata && run.metadata["agent_name." + st.step_id]).map(st => st.step_id)
      : []);
    const parts = [];
    units.forEach((unit, idx) => {
      parts.push(dagUnitHTML(unit, selectedStepId, stepDurations, attachSteps));
      if (idx < units.length - 1) {
        const s = dagUnitStatus(unit);
        const arrowClass = s === "succeeded" ? "done" : (s === "running" ? "active" : "");
        parts.push(dagArrowHTML(arrowClass));
      }
    });
    return `<div class="dag-row-wrap"><div class="dag-row">${parts.join("")}</div></div>`;
  }

  function syncDAGRowFades(row) {
    const wrap = row.parentElement;
    if (!wrap || !wrap.classList.contains("dag-row-wrap")) return;
    const max = row.scrollWidth - row.clientWidth;
    const overflowing = max > 1;
    wrap.classList.toggle("fade-left", overflowing && row.scrollLeft > 1);
    wrap.classList.toggle("fade-right", overflowing && row.scrollLeft < max - 1);
  }

  export function syncAllDAGRowFades() {
    document.querySelectorAll(".dag-row").forEach(syncDAGRowFades);
  }

  function renderSelectedStepDetailHTML(run) {
    const steps = run.steps || [];
    const selectedStepId = (state.selectedStepByRun && state.selectedStepByRun[run.id]) || null;
    if (!selectedStepId) return "";
    const st = steps.find(item => item.step_id === selectedStepId);
    if (!st) return "";
    const s = st.status || "pending";
    const attemptHTML = st.attempts && st.attempts > 0
      ? `<span class="attempt-badge">attempt ${escapeHTML(st.attempts)}</span>`
      : "";
    const errHTML = st.error
      ? `<div class="step-error-box">${escapeHTML(st.error)}</div>`
      : "";
    const summaryHTML = st.result_summary
      ? `<pre>${escapeHTML(st.result_summary)}</pre>`
      : "";
    const faintNoteHTML = (!st.error && !st.result_summary)
      ? `<div class="step-status-note">Step is ${escapeHTML(s === "waiting_for_user" ? "waiting for user" : s)} — no result summary yet.</div>`
      : "";
    return `
      <div class="drawer-steps" style="margin-top:10px;">
        <div class="step-detail-card s-${escapeHTML(s)}" data-step-detail="${escapeHTML(st.step_id)}">
          <div class="step-detail-head">
            ${statusBadgeHTML(s)}
            <span class="dag-step-id">${escapeHTML(st.step_id)}</span>
            ${attemptHTML}
          </div>
          ${errHTML}
          ${summaryHTML}
          ${faintNoteHTML}
        </div>
      </div>
    `;
  }

  function toggleSelectedStep(runId, stepId) {
    if (!runId || !stepId) return;
    if (!state.selectedStepByRun) state.selectedStepByRun = {};
    const current = state.selectedStepByRun[runId] || null;
    state.selectedStepByRun[runId] = current === stepId ? null : stepId;
    state.lastDrawerSig = "";
    renderDrawer();
  }

  function findLatestNeedsUserEvent(events) {
    if (!Array.isArray(events)) return null;
    for (let i = events.length - 1; i >= 0; i--) {
      const ev = events[i];
      if (!ev) continue;
      if (ev.type === "user_answered") {
        return null;
      }
      if (ev.type === "run_needs_user" || ev.type === "run_recovered") {
        return ev;
      }
    }
    return null;
  }

  function formatEventDataBadges(ev) {
    const data = ev.data;
    if (!data || typeof data !== "object") {
      return data ? `<span class="json-badge"><span class="json-val">${escapeHTML(JSON.stringify(data))}</span></span>` : "";
    }
    const keys = Object.keys(data);
    if (keys.length === 0) return "";
    return `<div class="event-badges">` + keys.map(k => {
      const rawVal = data[k];
      const strVal = typeof rawVal === "string" ? rawVal : JSON.stringify(rawVal);
      return `<span class="json-badge"><span class="json-key">${escapeHTML(k)}:</span><span class="json-val">${escapeHTML(strVal)}</span></span>`;
    }).join("") + `</div>`;
  }

  export function renderDrawer() {
    const drawerEl = document.getElementById("drawer");
    const run = state.runs.find(r => r.id === state.selectedRunId);
    if (!run) {
      drawerEl.hidden = true;
      state.lastDrawerSig = "";
      return;
    }
    drawerEl.hidden = false;

    const events = state.eventsByRun[run.id] || [];
    const selectedStepId = (state.selectedStepByRun && state.selectedStepByRun[run.id]) || null;
    const promptExpanded = state.openDetailsKeys.has(`${run.id}:prompt`);
    const sig = JSON.stringify({ run, events, selectedStepId, promptExpanded });
    if (sig === state.lastDrawerSig) return;

    // Check if the user is actively typing in the answer textarea inside the drawer
    const answerInput = document.getElementById("waiting-answer-input");
    const savedAnswerText = answerInput ? answerInput.value : "";
    const savedAnswerScrollTop = answerInput ? (answerInput.scrollTop || 0) : 0;
    const savedAnswerScrollLeft = answerInput ? (answerInput.scrollLeft || 0) : 0;
    const hadAnswerFocus = answerInput && document.activeElement === answerInput;
    const selStart = hadAnswerFocus ? answerInput.selectionStart : null;
    const selEnd = hadAnswerFocus ? answerInput.selectionEnd : null;
    const messageInput = document.getElementById("running-message-input");
    const savedMessageText = messageInput ? messageInput.value : "";
    const savedMessageScrollTop = messageInput ? (messageInput.scrollTop || 0) : 0;
    const savedMessageScrollLeft = messageInput ? (messageInput.scrollLeft || 0) : 0;
    const hadMessageFocus = messageInput && document.activeElement === messageInput;
    const messageSelStart = hadMessageFocus ? messageInput.selectionStart : null;
    const messageSelEnd = hadMessageFocus ? messageInput.selectionEnd : null;
    const rerunInput = document.getElementById("failed-rerun-input");
    const savedRerunText = rerunInput ? rerunInput.value : null;
    const savedRerunScrollTop = rerunInput ? (rerunInput.scrollTop || 0) : 0;
    const savedRerunScrollLeft = rerunInput ? (rerunInput.scrollLeft || 0) : 0;
    const hadRerunFocus = rerunInput && document.activeElement === rerunInput;
    const rerunSelStart = hadRerunFocus ? rerunInput.selectionStart : null;
    const rerunSelEnd = hadRerunFocus ? rerunInput.selectionEnd : null;
    const rerunDraft = savedRerunText === null ? String((run.task && run.task.input) || "") : savedRerunText;

    // Remember open <details> elements before re-render
    const bodyEl = document.getElementById("drawer-body");
    const prevScroll = bodyEl.scrollTop;
    bodyEl.querySelectorAll("details[data-detail-key]").forEach(d => {
      if (d.open) state.openDetailsKeys.add(d.dataset.detailKey);
      else state.openDetailsKeys.delete(d.dataset.detailKey);
    });

    state.lastDrawerSig = sig;

    const taskTitle = displayTaskTitle(run.task);
    const titleEl = document.getElementById("drawer-title");
    if (titleEl) {
      titleEl.textContent = taskTitle || run.id;
      titleEl.title = taskTitle || run.id;
    }

    const attachBtn = document.getElementById("drawer-attach-btn");
    if (attachBtn) {
      attachBtn.hidden = !(run.attachable && run.metadata && run.metadata.agent_name);
      attachBtn.dataset.runId = run.id;
    }

    const cancelBtn = document.getElementById("drawer-cancel-btn");
    const cancellable = run.status === "queued" || run.status === "running" || run.status === "waiting_for_user";
    cancelBtn.hidden = !cancellable;

    const deleteBtn = document.getElementById("drawer-delete-btn");
    const deletable = run.status === "succeeded" || run.status === "failed" || run.status === "cancelled";
    deleteBtn.hidden = !deletable;

    const topBadgesHTML = renderDrawerTopBadgesHTML(run);

    // 1. Waiting for user inline question & answer form
    let waitingHTML = "";
    if (run.status === "waiting_for_user") {
      const needsEv = findLatestNeedsUserEvent(events);
      const isRecovered = Boolean(needsEv && needsEv.type === "run_recovered");
      const evData = (needsEv && needsEv.data) || {};
      const recoveryReason = evData.reason || "restart_interrupted";
      const reason = isRecovered
        ? `Run interrupted by service restart (${recoveryReason}). Send an answer to resume the coordinator.`
        : (evData.reason || "This run is waiting for your input to continue.");

      waitingHTML = `
        <section class="waiting-section">
          <div class="waiting-reason">${escapeHTML(reason)}</div>
          <form id="waiting-answer-form" class="waiting-form">
            <div class="composer-wrap">
              <div id="waiting-answer-input-highlight" class="composer-highlight" aria-hidden="true"></div>
              <textarea id="waiting-answer-input" class="composer-input" rows="2" aria-label="Answer for coordinator" placeholder="Type your answer for the coordinator…" required>${escapeHTML(savedAnswerText)}</textarea>
            </div>
            <div class="waiting-actions">
              ${isRecovered ? `<button type="button" id="waiting-resume-btn" aria-disabled="false">Resume Run</button>` : ""}
              <button type="submit" id="waiting-send-btn" class="amber" disabled aria-disabled="true" title="Send answer (Ctrl+Enter / ⌘+Enter; Enter for newline)">Send Answer</button>
            </div>
          </form>
        </section>
      `;
    }

    // 1b. Running-or-settled inline message form
    let runningHTML = "";
    const settledMessage = ["succeeded", "cancelled"].includes(run.status);
    const hasCoordinatorSession = Boolean(run.metadata && run.metadata.agent_name);
    if (run.status === "running" || (settledMessage && hasCoordinatorSession)) {
      const messagePlaceholder = settledMessage ? "Ask about the finished run…" : "Message the coordinator…";
      runningHTML = `
        <section class="waiting-section">
          <form id="running-message-form" class="waiting-form running-form">
            <div class="composer-wrap">
              <div id="running-message-input-highlight" class="composer-highlight" aria-hidden="true"></div>
              <textarea id="running-message-input" class="composer-input" rows="2" aria-label="Message for coordinator" placeholder="${messagePlaceholder}" required></textarea>
            </div>
            <div class="waiting-actions">
              <button type="submit" id="running-send-btn" class="amber" disabled aria-disabled="true" title="Send message (Ctrl+Enter / ⌘+Enter; Enter for newline)">Send Message</button>
            </div>
          </form>
        </section>
      `;
    }

    // 1c. Failed-run re-run prompt form
    let failedHTML = "";
    const taskArtifactCount = (run.artifacts || []).filter(a => a.origin === "task").length;
    if (run.status === "failed") {
      const copyNote = taskArtifactCount
        ? ` Its ${taskArtifactCount} attached file${taskArtifactCount === 1 ? " is" : "s are"} copied to the new run.`
        : "";
      failedHTML = `
        <section class="waiting-section">
          <div class="waiting-reason">This run failed. Edit the prompt and re-run it as a new run.${copyNote}</div>
          <form id="failed-rerun-form" class="waiting-form">
            <div class="composer-wrap">
              <div id="failed-rerun-input-highlight" class="composer-highlight" aria-hidden="true"></div>
              <textarea id="failed-rerun-input" class="composer-input" rows="2" aria-label="Prompt for the re-run" placeholder="Describe what the new run should do…" required>${escapeHTML(rerunDraft)}</textarea>
            </div>
            <div class="waiting-actions">
              <button type="submit" id="failed-rerun-btn" class="amber" disabled aria-disabled="true" title="Re-run (Ctrl+Enter / ⌘+Enter; Enter for newline)">Re-run</button>
            </div>
          </form>
        </section>
      `;
    }

    // 2. Task prompt
    const infoHTML = `
      <section>
        ${renderTaskPromptHTML(run)}
      </section>
    `;

    // 3. Visual Step Pipeline Graph + on-demand step detail card
    const steps = run.steps || [];
    const createdMs = run.created_at ? new Date(run.created_at).getTime() : NaN;
    const completedMs = run.completed_at ? new Date(run.completed_at).getTime() : NaN;
    const runIsFinal = run.status === "succeeded" || run.status === "failed" || run.status === "cancelled";
    let totalHTML = "";
    if (!isNaN(createdMs)) {
      if (runIsFinal) {
        const endMs = isNaN(completedMs) ? Date.now() : completedMs;
        totalHTML = `<span class="pipeline-total" id="pipeline-total">total ${formatDuration(endMs - createdMs)}</span>`;
      } else {
        totalHTML = `<span class="pipeline-total" id="pipeline-total" data-live-duration="total">total ${formatDuration(Date.now() - createdMs)}</span>`;
      }
    }
    const pipelineHTML = `
      <section>
        <div class="section-title">
          <span>Step Pipeline Graph${totalHTML}</span>
          <span class="chip">${steps.length} step${steps.length === 1 ? "" : "s"}</span>
        </div>
        ${renderDAGRowHTML(run)}
        ${renderSelectedStepDetailHTML(run)}
      </section>
    `;

    // 4. Append-only Events log (collapsed by default)
    const eventsHTML = events.length
      ? events.map(ev => `
          <div class="event-item ev-${escapeHTML(ev.type)}">
            <div class="event-head">
              <span class="event-type">${escapeHTML(ev.type)}</span>
              <span class="event-time" title="${escapeHTML(ev.created_at)}">${formatTimestamp(ev.created_at)}</span>
            </div>
            ${formatEventDataBadges(ev)}
          </div>
        `).join("")
      : `<div class="col-empty">No events recorded yet.</div>`;

    const ledgerKey = `${run.id}:ledger`;
    const isLedgerOpen = state.openDetailsKeys.has(ledgerKey);
    const ledgerHTML = `
      <section>
        <details class="ledger-details" data-detail-key="${escapeHTML(ledgerKey)}"${isLedgerOpen ? " open" : ""}>
          <summary class="section-title">
            <span class="ledger-summary-title">Events log</span>
            <span class="chip">${events.length} event${events.length === 1 ? "" : "s"}</span>
          </summary>
          <div class="ledger">${eventsHTML}</div>
        </details>
      </section>
    `;

    const composerHTML = waitingHTML + failedHTML + runningHTML;
    const artifactsHTML = renderArtifactsHTML(run);
    bodyEl.innerHTML = run.status === "waiting_for_user"
      ? topBadgesHTML + composerHTML + infoHTML + pipelineHTML + artifactsHTML + ledgerHTML
      : topBadgesHTML + infoHTML + pipelineHTML + artifactsHTML + composerHTML + ledgerHTML;
    bodyEl.scrollTop = prevScroll;

    // Detect visual overflow on clamped task prompt and bind Show all toggle
    const taskBoxEl = document.getElementById("drawer-task-box");
    const promptToggleBtn = document.getElementById("task-prompt-toggle");
    if (taskBoxEl && promptToggleBtn) {
      const promptKey = promptToggleBtn.dataset.promptKey;
      const isExpandedNow = state.openDetailsKeys.has(promptKey);
      if (!isExpandedNow && promptToggleBtn.hidden && taskBoxEl.scrollHeight > taskBoxEl.clientHeight + 1) {
        promptToggleBtn.hidden = false;
      }
      promptToggleBtn.addEventListener("click", () => {
        if (state.openDetailsKeys.has(promptKey)) {
          state.openDetailsKeys.delete(promptKey);
        } else {
          state.openDetailsKeys.add(promptKey);
        }
        state.lastDrawerSig = "";
        renderDrawer();
      });
    }

    // Bind step node click and keyboard activation
    bodyEl.querySelectorAll(".dag-node[data-step-id]").forEach(node => {
      node.addEventListener("click", () => {
        toggleSelectedStep(run.id, node.dataset.stepId);
      });
      node.addEventListener("keydown", (e) => {
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          toggleSelectedStep(run.id, node.dataset.stepId);
        }
      });
    });

    // Attach buttons on step nodes open that step's terminal without selecting the step
    bodyEl.querySelectorAll("[data-attach-step]").forEach(btn => {
      btn.addEventListener("click", e => {
        e.stopPropagation();
        openAttachModal(run.id, btn.dataset.attachStep);
      });
      btn.addEventListener("keydown", e => e.stopPropagation());
    });

    // Sync pipeline graph overflow fades and track horizontal scrolling
    bodyEl.querySelectorAll(".dag-row").forEach(row => {
      syncDAGRowFades(row);
      row.addEventListener("scroll", () => syncDAGRowFades(row), { passive: true });
    });

    // Bind details toggle tracking
    bodyEl.querySelectorAll("details[data-detail-key]").forEach(d => {
      d.addEventListener("toggle", () => {
        if (d.open) state.openDetailsKeys.add(d.dataset.detailKey);
        else state.openDetailsKeys.delete(d.dataset.detailKey);
      });
    });

    // Bind waiting answer form submission
    const answerForm = document.getElementById("waiting-answer-form");
    if (answerForm) {
      const ta = document.getElementById("waiting-answer-input");
      const highlightEl = document.getElementById("waiting-answer-input-highlight");
      const sendBtn = document.getElementById("waiting-send-btn");
      const resumeBtn = document.getElementById("waiting-resume-btn");

      if (ta) {
        ta.value = savedAnswerText;
        ta.scrollTop = savedAnswerScrollTop;
        ta.scrollLeft = savedAnswerScrollLeft;
      }

      syncWaitingAnswerComposer();

      if (ta) {
        ta.addEventListener("input", syncWaitingAnswerComposer);
        ta.addEventListener("scroll", () => {
          if (highlightEl) {
            highlightEl.scrollTop = ta.scrollTop;
            highlightEl.scrollLeft = ta.scrollLeft;
          }
        });
        ta.addEventListener("keydown", handleWaitingAnswerKeydown);
      }

      const submitAnswer = async (rawAnswer, activeBtn, busyText, idleText) => {
        const answer = (rawAnswer || "").trim();
        if (!answer || state.answerSubmitting) return;
        state.answerSubmitting = true;
        syncWaitingAnswerComposer();
        if (activeBtn) activeBtn.textContent = busyText;
        try {
          const res = await fetch(`/v1/runs/${encodeURIComponent(run.id)}/answer`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ answer })
          });
          const data = await res.json().catch(() => ({}));
          if (!res.ok) {
            showToast(data.error || `Answer failed (${res.status})`);
            state.answerSubmitting = false;
            syncWaitingAnswerComposer();
            if (activeBtn) activeBtn.textContent = idleText;
            return;
          }
          const liveTa = document.getElementById("waiting-answer-input") || ta;
          if (liveTa) {
            liveTa.value = "";
            liveTa.scrollTop = 0;
            liveTa.scrollLeft = 0;
          }
          state.answerSubmitting = false;
          syncWaitingAnswerComposer();
          showToast("Answer delivered to coordinator");
          await pollAll();
        } catch (err) {
          showToast("Network error delivering answer");
          state.answerSubmitting = false;
          syncWaitingAnswerComposer();
          if (activeBtn) activeBtn.textContent = idleText;
        }
      };

      answerForm.addEventListener("submit", async (e) => {
        e.preventDefault();
        await submitAnswer(ta ? ta.value : "", sendBtn, "Sending…", "Send Answer");
      });

      if (resumeBtn) {
        resumeBtn.addEventListener("click", async () => {
          const typed = ta ? ta.value.trim() : "";
          await submitAnswer(typed || "Resume interrupted run.", resumeBtn, "Resuming…", "Resume Run");
        });
      }
    }

    // Bind running-run message form submission
    const messageForm = document.getElementById("running-message-form");
    if (messageForm) {
      const ta = document.getElementById("running-message-input");
      const highlightEl = document.getElementById("running-message-input-highlight");
      const sendBtn = document.getElementById("running-send-btn");

      if (ta) {
        ta.value = savedMessageText;
        ta.scrollTop = savedMessageScrollTop;
        ta.scrollLeft = savedMessageScrollLeft;
      }

      syncRunningMessageComposer();

      if (ta) {
        ta.addEventListener("input", syncRunningMessageComposer);
        ta.addEventListener("scroll", () => {
          if (highlightEl) {
            highlightEl.scrollTop = ta.scrollTop;
            highlightEl.scrollLeft = ta.scrollLeft;
          }
        });
        ta.addEventListener("keydown", handleRunningMessageKeydown);
      }

      const submitMessage = async () => {
        const message = (ta ? ta.value : "").trim();
        if (!message || state.messageSubmitting) return;
        state.messageSubmitting = true;
        syncRunningMessageComposer();
        if (sendBtn) sendBtn.textContent = "Sending…";
        try {
          const res = await fetch(`/v1/runs/${encodeURIComponent(run.id)}/message`, {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify({ message })
          });
          const data = await res.json().catch(() => ({}));
          if (!res.ok) {
            showToast(data.error || `Message failed (${res.status})`);
            state.messageSubmitting = false;
            syncRunningMessageComposer();
            if (sendBtn) sendBtn.textContent = "Send Message";
            return;
          }
          const liveTa = document.getElementById("running-message-input") || ta;
          if (liveTa) {
            liveTa.value = "";
            liveTa.scrollTop = 0;
            liveTa.scrollLeft = 0;
          }
          state.messageSubmitting = false;
          syncRunningMessageComposer();
          if (sendBtn) sendBtn.textContent = "Send Message";
          showToast("Message delivered to coordinator");
          await pollAll();
        } catch (err) {
          showToast("Network error delivering message");
          state.messageSubmitting = false;
          syncRunningMessageComposer();
          if (sendBtn) sendBtn.textContent = "Send Message";
        }
      };

      messageForm.addEventListener("submit", async (e) => {
        e.preventDefault();
        await submitMessage();
      });
    }

    // Bind failed-run re-run form submission
    const rerunForm = document.getElementById("failed-rerun-form");
    if (rerunForm) {
      const ta = document.getElementById("failed-rerun-input");
      const highlightEl = document.getElementById("failed-rerun-input-highlight");
      const submitBtn = document.getElementById("failed-rerun-btn");

      if (ta) {
        ta.value = rerunDraft;
        ta.scrollTop = savedRerunScrollTop;
        ta.scrollLeft = savedRerunScrollLeft;
      }

      syncFailedRerunComposer();

      if (ta) {
        ta.addEventListener("input", syncFailedRerunComposer);
        ta.addEventListener("scroll", () => {
          if (highlightEl) {
            highlightEl.scrollTop = ta.scrollTop;
            highlightEl.scrollLeft = ta.scrollLeft;
          }
        });
        ta.addEventListener("keydown", handleFailedRerunKeydown);
      }

      const submitRerun = async () => {
        const input = ta ? String(ta.value || "").trim() : "";
        if (!input || state.rerunSubmitting) return;
        state.rerunSubmitting = true;
        syncFailedRerunComposer();
        if (submitBtn) submitBtn.textContent = "Re-running…";
        try {
          const payload = { project: run.project, input };
          if (run.workflow) payload.workflow = run.workflow;
          if (taskArtifactCount) payload.artifacts_from = run.id;
          const res = await fetch("/v1/runs", {
            method: "POST",
            headers: { "Content-Type": "application/json" },
            body: JSON.stringify(payload)
          });
          const data = await res.json().catch(() => ({}));
          if (!res.ok) {
            showToast(data.error || `Re-run failed (${res.status})`);
            state.rerunSubmitting = false;
            syncFailedRerunComposer();
            if (submitBtn) submitBtn.textContent = "Re-run";
            return;
          }
          const liveTa = document.getElementById("failed-rerun-input") || ta;
          if (liveTa) {
            liveTa.value = "";
            liveTa.scrollTop = 0;
            liveTa.scrollLeft = 0;
          }
          state.rerunSubmitting = false;
          syncFailedRerunComposer();
          if (submitBtn) submitBtn.textContent = "Re-run";
          showToast(`Re-run started as ${shortID(data.id)}`);
          await pollAll();
          if (data.id) selectRun(data.id);
        } catch (err) {
          showToast("Network error starting the re-run");
          state.rerunSubmitting = false;
          syncFailedRerunComposer();
          if (submitBtn) submitBtn.textContent = "Re-run";
        }
      };

      rerunForm.addEventListener("submit", async (e) => {
        e.preventDefault();
        await submitRerun();
      });
    }

    // Restore focus if the user was typing an answer
    if (hadAnswerFocus) {
      const newTa = document.getElementById("waiting-answer-input");
      if (newTa) {
        newTa.focus();
        if (selStart !== null && selEnd !== null) {
          newTa.setSelectionRange(selStart, selEnd);
        }
      }
    }

    // Restore focus if the user was typing a message
    if (hadMessageFocus) {
      const newTa = document.getElementById("running-message-input");
      if (newTa) {
        newTa.focus();
        if (messageSelStart !== null && messageSelEnd !== null) {
          newTa.setSelectionRange(messageSelStart, messageSelEnd);
        }
      }
    }

    // Restore focus if the user was editing a re-run prompt
    if (hadRerunFocus) {
      const newTa = document.getElementById("failed-rerun-input");
      if (newTa) {
        newTa.focus();
        if (rerunSelStart !== null && rerunSelEnd !== null) {
          newTa.setSelectionRange(rerunSelStart, rerunSelEnd);
        }
      }
    }
  }
