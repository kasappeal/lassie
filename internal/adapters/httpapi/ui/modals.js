import { findCardElementByRunId } from "./board.js";
import { syncNewRunComposer } from "./composers.js";
import { pollAll, selectRun } from "./events.js";
import { escapeHTML, formatBytes, shortID } from "./format.js";
import { closeSettingsMenu } from "./header.js";
import { drawerEl, errEl, newRunInputEl, state } from "./state.js";
import { showToast } from "./toast.js";

  drawerEl.addEventListener("click", (e) => {
    if (e.target === drawerEl) selectRun(null);
  });

  document.getElementById("drawer-close-btn").addEventListener("click", () => {
    selectRun(null);
  });

  // Cancel Run Confirmation Modal
  const cancelModalEl = document.getElementById("cancel-run-modal");
  export function openCancelRunModal(targetRunId) {
    const runId = (typeof targetRunId === "string" && targetRunId) ? targetRunId : state.selectedRunId;
    if (!runId) return;
    state.cancelTargetRunId = runId;
    const modal = document.getElementById("cancel-run-modal");
    const msgEl = document.getElementById("cancel-modal-message");
    const confirmBtn = document.getElementById("cancel-modal-confirm-btn");
    const cancelBtn = document.getElementById("cancel-modal-cancel-btn");
    const closeBtn = document.getElementById("cancel-modal-close-btn");
    if (msgEl) {
      msgEl.textContent = `Cancel run ${shortID(runId)}?`;
    }
    if (confirmBtn) {
      confirmBtn.disabled = false;
      confirmBtn.textContent = "YES";
    }
    if (cancelBtn) cancelBtn.disabled = false;
    if (closeBtn) closeBtn.disabled = false;
    if (modal) modal.hidden = false;
    if (cancelBtn && typeof cancelBtn.focus === "function") cancelBtn.focus();
  }
  export function closeCancelRunModal() {
    const confirmBtn = document.getElementById("cancel-modal-confirm-btn");
    if (confirmBtn && confirmBtn.disabled) return;
    const modal = document.getElementById("cancel-run-modal");
    if (modal) modal.hidden = true;
    state.cancelTargetRunId = null;
    if (state.selectedRunId) {
      const cancelBtn = document.getElementById("drawer-cancel-btn");
      if (cancelBtn && !cancelBtn.hidden && typeof cancelBtn.focus === "function") {
        cancelBtn.focus();
      }
    } else if (state.focusedRunId) {
      const cardEl = findCardElementByRunId(state.focusedRunId);
      if (cardEl && typeof cardEl.focus === "function") {
        cardEl.focus({ preventScroll: true });
      }
    }
  }
  export async function confirmCancelRun() {
    const runId = state.cancelTargetRunId || state.selectedRunId;
    if (!runId) return;
    const modal = document.getElementById("cancel-run-modal");
    const confirmBtn = document.getElementById("cancel-modal-confirm-btn");
    if (confirmBtn && confirmBtn.disabled) return;
    const cancelBtn = document.getElementById("cancel-modal-cancel-btn");
    const closeBtn = document.getElementById("cancel-modal-close-btn");
    const drawerCancelBtn = document.getElementById("drawer-cancel-btn");
    if (confirmBtn) {
      confirmBtn.disabled = true;
      confirmBtn.textContent = "Cancelling…";
    }
    if (cancelBtn) cancelBtn.disabled = true;
    if (closeBtn) closeBtn.disabled = true;
    if (drawerCancelBtn) drawerCancelBtn.disabled = true;
    try {
      const res = await fetch(`/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST" });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (confirmBtn) {
          confirmBtn.disabled = false;
          confirmBtn.textContent = "YES";
        }
        if (cancelBtn) cancelBtn.disabled = false;
        if (closeBtn) closeBtn.disabled = false;
        if (drawerCancelBtn) drawerCancelBtn.disabled = false;
        closeCancelRunModal();
        showToast(data.error || `Cancel failed (${res.status})`);
      } else {
        if (confirmBtn) {
          confirmBtn.disabled = false;
          confirmBtn.textContent = "YES";
        }
        if (cancelBtn) cancelBtn.disabled = false;
        if (closeBtn) closeBtn.disabled = false;
        if (drawerCancelBtn) drawerCancelBtn.disabled = false;
        if (modal) modal.hidden = true;
        state.cancelTargetRunId = null;
        showToast(`Run ${shortID(runId)} cancelled`);
        await pollAll();
      }
    } catch (_) {
      if (confirmBtn) {
        confirmBtn.disabled = false;
        confirmBtn.textContent = "YES";
      }
      if (cancelBtn) cancelBtn.disabled = false;
      if (closeBtn) closeBtn.disabled = false;
      if (drawerCancelBtn) drawerCancelBtn.disabled = false;
      closeCancelRunModal();
      showToast("Network error cancelling run");
    }
  }

  export async function directCancelRun(runId) {
    if (!runId) return;
    const drawerCancelBtn = document.getElementById("drawer-cancel-btn");
    if (drawerCancelBtn) drawerCancelBtn.disabled = true;
    try {
      const res = await fetch(`/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST" });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (drawerCancelBtn) drawerCancelBtn.disabled = false;
        showToast(data.error || `Cancel failed (${res.status})`);
        return;
      }
      if (drawerCancelBtn) drawerCancelBtn.disabled = false;
      showToast(`Run ${shortID(runId)} cancelled`);
      await pollAll();
    } catch (_) {
      if (drawerCancelBtn) drawerCancelBtn.disabled = false;
      showToast("Network error cancelling run");
    }
  }

  document.getElementById("drawer-cancel-btn").addEventListener("click", openCancelRunModal);
  document.getElementById("cancel-modal-close-btn").addEventListener("click", closeCancelRunModal);
  document.getElementById("cancel-modal-cancel-btn").addEventListener("click", closeCancelRunModal);
  document.getElementById("cancel-modal-confirm-btn").addEventListener("click", confirmCancelRun);
  cancelModalEl.addEventListener("click", (e) => {
    if (e.target === cancelModalEl) closeCancelRunModal();
  });

  // Delete Run Confirmation Modal
  const deleteModalEl = document.getElementById("delete-run-modal");
  export function openDeleteRunModal(targetRunId) {
    const runId = (typeof targetRunId === "string" && targetRunId) ? targetRunId : state.selectedRunId;
    if (!runId) return;
    state.deleteTargetRunId = runId;
    const modal = document.getElementById("delete-run-modal");
    const msgEl = document.getElementById("delete-modal-message");
    const confirmBtn = document.getElementById("delete-modal-confirm-btn");
    const cancelBtn = document.getElementById("delete-modal-cancel-btn");
    const closeBtn = document.getElementById("delete-modal-close-btn");
    if (msgEl) {
      msgEl.textContent = `Delete run ${shortID(runId)} and its worktree, branch, artifacts, and workspace?`;
    }
    if (confirmBtn) {
      confirmBtn.disabled = false;
      confirmBtn.textContent = "YES";
    }
    if (cancelBtn) cancelBtn.disabled = false;
    if (closeBtn) closeBtn.disabled = false;
    if (modal) modal.hidden = false;
    if (cancelBtn && typeof cancelBtn.focus === "function") cancelBtn.focus();
  }
  export function closeDeleteRunModal() {
    const confirmBtn = document.getElementById("delete-modal-confirm-btn");
    if (confirmBtn && confirmBtn.disabled) return;
    const modal = document.getElementById("delete-run-modal");
    if (modal) modal.hidden = true;
    state.deleteTargetRunId = null;
    if (state.selectedRunId) {
      const deleteBtn = document.getElementById("drawer-delete-btn");
      if (deleteBtn && !deleteBtn.hidden && typeof deleteBtn.focus === "function") {
        deleteBtn.focus({ preventScroll: true });
      }
    } else if (state.focusedRunId) {
      const cardEl = findCardElementByRunId(state.focusedRunId);
      if (cardEl && typeof cardEl.focus === "function") {
        cardEl.focus({ preventScroll: true });
      }
    }
  }
  export async function confirmDeleteRun() {
    const runId = state.deleteTargetRunId || state.selectedRunId;
    if (!runId) return;
    const modal = document.getElementById("delete-run-modal");
    const confirmBtn = document.getElementById("delete-modal-confirm-btn");
    if (confirmBtn && confirmBtn.disabled) return;
    const cancelBtn = document.getElementById("delete-modal-cancel-btn");
    const closeBtn = document.getElementById("delete-modal-close-btn");
    const drawerDeleteBtn = document.getElementById("drawer-delete-btn");
    if (confirmBtn) {
      confirmBtn.disabled = true;
      confirmBtn.textContent = "Deleting…";
    }
    if (cancelBtn) cancelBtn.disabled = true;
    if (closeBtn) closeBtn.disabled = true;
    if (drawerDeleteBtn) drawerDeleteBtn.disabled = true;
    try {
      const res = await fetch(`/v1/runs/${encodeURIComponent(runId)}`, { method: "DELETE" });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (confirmBtn) {
          confirmBtn.disabled = false;
          confirmBtn.textContent = "YES";
        }
        if (cancelBtn) cancelBtn.disabled = false;
        if (closeBtn) closeBtn.disabled = false;
        if (drawerDeleteBtn) drawerDeleteBtn.disabled = false;
        closeDeleteRunModal();
        showToast(data.error || `Delete failed (${res.status})`);
      } else {
        if (confirmBtn) {
          confirmBtn.disabled = false;
          confirmBtn.textContent = "YES";
        }
        if (cancelBtn) cancelBtn.disabled = false;
        if (closeBtn) closeBtn.disabled = false;
        if (drawerDeleteBtn) drawerDeleteBtn.disabled = false;
        if (modal) modal.hidden = true;
        state.deleteTargetRunId = null;
        delete state.eventsByRun[runId];
        delete state.selectedStepByRun[runId];
        state.openDetailsKeys.delete(`${runId}:prompt`);
        state.openDetailsKeys.delete(`${runId}:ledger`);
        state.runStatuses.delete(runId);
        if (state.focusedRunId === runId) {
          state.focusedRunId = null;
        }
        selectRun(null);
        showToast(`Run ${shortID(runId)} deleted`);
        await pollAll();
      }
    } catch (_) {
      if (confirmBtn) {
        confirmBtn.disabled = false;
        confirmBtn.textContent = "YES";
      }
      if (cancelBtn) cancelBtn.disabled = false;
      if (closeBtn) closeBtn.disabled = false;
      if (drawerDeleteBtn) drawerDeleteBtn.disabled = false;
      closeDeleteRunModal();
      showToast("Network error deleting run");
    }
  }

  document.getElementById("drawer-delete-btn").addEventListener("click", openDeleteRunModal);
  document.getElementById("delete-modal-close-btn").addEventListener("click", closeDeleteRunModal);
  document.getElementById("delete-modal-cancel-btn").addEventListener("click", closeDeleteRunModal);
  document.getElementById("delete-modal-confirm-btn").addEventListener("click", confirmDeleteRun);
  deleteModalEl.addEventListener("click", (e) => {
    if (e.target === deleteModalEl) closeDeleteRunModal();
  });

  // Keybindings Modal
  const keybindingsModalEl = document.getElementById("keybindings-modal");
  function openKeybindingsModal() {
    closeSettingsMenu({ returnFocus: false });
    const modal = document.getElementById("keybindings-modal");
    if (modal) modal.hidden = false;
    const closeBtn = document.getElementById("keybindings-modal-close-btn");
    if (closeBtn && typeof closeBtn.focus === "function") closeBtn.focus();
  }
  export function closeKeybindingsModal() {
    const modal = document.getElementById("keybindings-modal");
    if (modal) modal.hidden = true;
    const settingsBtn = document.getElementById("settings-btn");
    if (settingsBtn && typeof settingsBtn.focus === "function") settingsBtn.focus();
  }

  document.getElementById("keybindings-btn").addEventListener("click", openKeybindingsModal);
  document.getElementById("keybindings-modal-close-btn").addEventListener("click", closeKeybindingsModal);
  keybindingsModalEl.addEventListener("click", (e) => {
    if (e.target === keybindingsModalEl) closeKeybindingsModal();
  });

  // New Run Modal
  const modalEl = document.getElementById("new-run-modal");
  export function openNewRunModal() {
    errEl.hidden = true;
    errEl.textContent = "";
    if (state.projectFilter) {
      document.getElementById("new-run-project").value = state.projectFilter;
    }
    modalEl.hidden = false;
    syncNewRunComposer();
    newRunInputEl.focus();
  }
  export function closeNewRunModal() {
    modalEl.hidden = true;
  }

  function setNewRunDragging(on) {
    document.getElementById("new-run-dialog").classList.toggle("dragging", on);
  }

  // Task attachments: files dropped on the modal, pasted into the prompt, or
  // picked with the browse button. They are kept when the modal closes, like
  // the prompt, and cleared after a successful submission.
  const newRunFileListEl = document.getElementById("new-run-file-list");
  const newRunFileInputEl = document.getElementById("new-run-file-input");
  export function renderNewRunFiles() {
    newRunFileListEl.innerHTML = state.newRunFiles.map((file, index) => `
      <span class="chip attach-chip" title="${escapeHTML(file.name)}">
        ${escapeHTML(file.name)} · ${escapeHTML(formatBytes(file.size))}
        <button type="button" data-remove-file="${index}" aria-label="Remove ${escapeHTML(file.name)}" title="Remove">✕</button>
      </span>`).join("");
  }
  export function addNewRunFiles(files) {
    const list = Array.from(files || []);
    if (!list.length) return;
    state.newRunFiles = state.newRunFiles.concat(list);
    renderNewRunFiles();
  }
  newRunFileListEl.addEventListener("click", (e) => {
    const btn = e.target.closest("[data-remove-file]");
    if (!btn) return;
    state.newRunFiles.splice(Number(btn.dataset.removeFile), 1);
    renderNewRunFiles();
  });
  document.getElementById("new-run-browse-btn").addEventListener("click", () => newRunFileInputEl.click());
  newRunFileInputEl.addEventListener("change", () => {
    addNewRunFiles(newRunFileInputEl.files);
    newRunFileInputEl.value = "";
  });
  const hasDraggedFiles = (e) => Boolean(e.dataTransfer && Array.from(e.dataTransfer.types || []).includes("Files"));
  let newRunDragDepth = 0;
  modalEl.addEventListener("dragenter", (e) => {
    if (!hasDraggedFiles(e)) return;
    e.preventDefault();
    newRunDragDepth++;
    setNewRunDragging(true);
  });
  modalEl.addEventListener("dragover", (e) => {
    if (!hasDraggedFiles(e)) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = "copy";
  });
  modalEl.addEventListener("dragleave", (e) => {
    if (!hasDraggedFiles(e)) return;
    newRunDragDepth = Math.max(0, newRunDragDepth - 1);
    if (newRunDragDepth === 0) setNewRunDragging(false);
  });
  modalEl.addEventListener("drop", (e) => {
    if (!hasDraggedFiles(e)) return;
    e.preventDefault();
    newRunDragDepth = 0;
    setNewRunDragging(false);
    addNewRunFiles(e.dataTransfer.files);
  });

  document.getElementById("new-run-btn").addEventListener("click", openNewRunModal);
  document.getElementById("modal-close-btn").addEventListener("click", closeNewRunModal);
  document.getElementById("modal-cancel-btn").addEventListener("click", closeNewRunModal);
  modalEl.addEventListener("click", (e) => {
    if (e.target === modalEl) closeNewRunModal();
  });
