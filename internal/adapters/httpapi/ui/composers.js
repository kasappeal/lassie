import { syncAllDAGRowFades } from "./drawer.js";
import { pollAll, selectRun } from "./events.js";
import { shortID } from "./format.js";
import { renderComposerMarkdownHTML } from "./markdown.js";
import { addNewRunFiles, closeNewRunModal, renderNewRunFiles } from "./modals.js";
import { errEl, newRunHighlightEl, newRunInputEl, state } from "./state.js";
import { showToast } from "./toast.js";


  function setButtonDisabledState(btn, isDisabled) {
    if (!btn) return;
    const disabled = Boolean(isDisabled);
    btn.disabled = disabled;
    btn.setAttribute("aria-disabled", disabled ? "true" : "false");
  }

  export function autoGrowComposer(ta, highlightEl, growWithContent) {
    if (!ta) return;
    if (!ta.style) ta.style = {};
    const savedScrollTop = ta.scrollTop || 0;
    const savedScrollLeft = ta.scrollLeft || 0;
    ta.style.height = "auto";
    let maxPx = 320;
    if (typeof window !== "undefined" && window && typeof window.innerHeight === "number" && window.innerHeight > 0) {
      maxPx = Math.max(120, Math.round(window.innerHeight * 0.4));
    }
    const scrollH = typeof ta.scrollHeight === "number" && ta.scrollHeight > 0 ? ta.scrollHeight : 0;
    const minPx = 64;
    const targetH = growWithContent ? Math.min(maxPx, Math.max(minPx, scrollH)) : maxPx;
    ta.style.height = targetH + "px";
    ta.style.overflowY = scrollH > maxPx ? "auto" : "hidden";
    ta.scrollTop = savedScrollTop;
    ta.scrollLeft = savedScrollLeft;
    if (highlightEl) {
      if (!highlightEl.style) highlightEl.style = {};
      highlightEl.style.height = targetH + "px";
      const sbGutter = (typeof ta.offsetWidth === "number" && typeof ta.clientWidth === "number")
        ? Math.max(0, ta.offsetWidth - ta.clientWidth)
        : 0;
      highlightEl.style.paddingRight = (10 + sbGutter) + "px";
      highlightEl.scrollTop = ta.scrollTop || 0;
      highlightEl.scrollLeft = ta.scrollLeft || 0;
    }
  }

  export function syncNewRunComposer() {
    const ta = document.getElementById("new-run-input");
    const highlightEl = document.getElementById("new-run-input-highlight");
    const submitBtn = document.getElementById("modal-submit-btn");
    const projEl = document.getElementById("new-run-project");
    const val = ta ? String(ta.value || "") : "";
    if (highlightEl) {
      highlightEl.innerHTML = renderComposerMarkdownHTML(val);
    }
    autoGrowComposer(ta, highlightEl);
    const hasText = val.trim().length > 0;
    const hasProject = projEl ? Boolean(projEl.value) : true;
    const isBusy = Boolean(state && state.newRunSubmitting);
    setButtonDisabledState(submitBtn, isBusy || !hasText || !hasProject);
  }

  export function syncWaitingAnswerComposer() {
    const ta = document.getElementById("waiting-answer-input");
    const highlightEl = document.getElementById("waiting-answer-input-highlight");
    const sendBtn = document.getElementById("waiting-send-btn");
    const resumeBtn = document.getElementById("waiting-resume-btn");
    const val = ta ? String(ta.value || "") : "";
    if (highlightEl) {
      highlightEl.innerHTML = renderComposerMarkdownHTML(val);
    }
    autoGrowComposer(ta, highlightEl, true);
    const hasText = val.trim().length > 0;
    const isBusy = Boolean(state && state.answerSubmitting);
    setButtonDisabledState(sendBtn, isBusy || !hasText);
    setButtonDisabledState(resumeBtn, isBusy);
  }

  export function syncRunningMessageComposer() {
    const ta = document.getElementById("running-message-input");
    const highlightEl = document.getElementById("running-message-input-highlight");
    const sendBtn = document.getElementById("running-send-btn");
    const val = ta ? String(ta.value || "") : "";
    if (highlightEl) {
      highlightEl.innerHTML = renderComposerMarkdownHTML(val);
    }
    autoGrowComposer(ta, highlightEl, true);
    const hasText = val.trim().length > 0;
    const isBusy = Boolean(state && state.messageSubmitting);
    setButtonDisabledState(sendBtn, isBusy || !hasText);
  }

  export function syncFailedRerunComposer() {
    const ta = document.getElementById("failed-rerun-input");
    const highlightEl = document.getElementById("failed-rerun-input-highlight");
    const submitBtn = document.getElementById("failed-rerun-btn");
    const val = ta ? String(ta.value || "") : "";
    if (highlightEl) {
      highlightEl.innerHTML = renderComposerMarkdownHTML(val);
    }
    autoGrowComposer(ta, highlightEl, true);
    const hasText = val.trim().length > 0;
    const isBusy = Boolean(state && state.rerunSubmitting);
    setButtonDisabledState(submitBtn, isBusy || !hasText);
  }

  function handleComposerKeydown(e, submitBtnId, formId) {
    if (!e || e.key !== "Enter" || e.isComposing || e.keyCode === 229) return;
    if ((!e.ctrlKey && !e.metaKey) || e.shiftKey || e.altKey) {
      return;
    }
    e.preventDefault();
    const submitBtn = document.getElementById(submitBtnId);
    if (submitBtn && (submitBtn.disabled || submitBtn.getAttribute("aria-disabled") === "true")) {
      return;
    }
    const form = document.getElementById(formId);
    if (!form) return;
    if (typeof form.requestSubmit === "function") {
      form.requestSubmit();
    } else if (typeof Event === "function" && typeof form.dispatchEvent === "function") {
      form.dispatchEvent(new Event("submit", { cancelable: true }));
    }
  }

  function handleNewRunInputKeydown(e) {
    handleComposerKeydown(e, "modal-submit-btn", "new-run-form");
  }

  export function handleWaitingAnswerKeydown(e) {
    handleComposerKeydown(e, "waiting-send-btn", "waiting-answer-form");
  }

  export function handleRunningMessageKeydown(e) {
    handleComposerKeydown(e, "running-send-btn", "running-message-form");
  }

  export function handleFailedRerunKeydown(e) {
    handleComposerKeydown(e, "failed-rerun-btn", "failed-rerun-form");
  }

  function handleComposerWindowResize() {
    const newRunModal = document.getElementById("new-run-modal");
    if (newRunModal && !newRunModal.hidden) {
      syncNewRunComposer();
    }
    const drawer = document.getElementById("drawer");
    if (drawer && !drawer.hidden && document.getElementById("waiting-answer-input")) {
      syncWaitingAnswerComposer();
    }
    if (drawer && !drawer.hidden && document.getElementById("running-message-input")) {
      syncRunningMessageComposer();
    }
    if (drawer && !drawer.hidden && document.getElementById("failed-rerun-input")) {
      syncFailedRerunComposer();
    }
  }
  window.addEventListener("resize", handleComposerWindowResize);
  window.addEventListener("resize", syncAllDAGRowFades);

  newRunInputEl.addEventListener("input", syncNewRunComposer);
  newRunInputEl.addEventListener("scroll", () => {
    if (newRunHighlightEl) {
      newRunHighlightEl.scrollTop = newRunInputEl.scrollTop;
      newRunHighlightEl.scrollLeft = newRunInputEl.scrollLeft;
    }
  });
  newRunInputEl.addEventListener("keydown", handleNewRunInputKeydown);
  newRunInputEl.addEventListener("paste", (e) => {
    const files = e.clipboardData ? Array.from(e.clipboardData.files || []) : [];
    if (!files.length) return;
    e.preventDefault();
    addNewRunFiles(files);
  });
  document.getElementById("new-run-project").addEventListener("change", syncNewRunComposer);

  document.getElementById("new-run-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    errEl.hidden = true;
    const project = document.getElementById("new-run-project").value;
    const workflow = document.getElementById("new-run-workflow").value;
    const input = newRunInputEl.value.trim();
    if (!project || !input || state.newRunSubmitting) return;

    const submitBtn = document.getElementById("modal-submit-btn");
    state.newRunSubmitting = true;
    syncNewRunComposer();
    submitBtn.textContent = "Submitting…";
    try {
      let request;
      if (state.newRunFiles.length) {
        const form = new FormData();
        form.append("project", project);
        form.append("workflow", workflow);
        form.append("input", input);
        state.newRunFiles.forEach(file => form.append("file", file, file.name));
        request = { method: "POST", body: form };
      } else {
        const payload = { project, workflow, input };
        request = {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(payload)
        };
      }
      const res = await fetch("/v1/runs", request);
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        errEl.textContent = data.error || `Submission failed (status ${res.status})`;
        errEl.hidden = false;
        return;
      }
      newRunInputEl.value = "";
      state.newRunFiles = [];
      renderNewRunFiles();
      closeNewRunModal();
      showToast(`Submitted run ${shortID(data.id)}`);
      await pollAll();
      if (data.id) selectRun(data.id);
    } catch (err) {
      errEl.textContent = "Network error submitting run";
      errEl.hidden = false;
    } finally {
      state.newRunSubmitting = false;
      submitBtn.textContent = "Submit Run";
      syncNewRunComposer();
    }
  });
