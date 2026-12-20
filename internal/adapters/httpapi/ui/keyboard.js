import { findCardElementByRunId } from "./board.js";
import { selectRun } from "./events.js";
import { closeSettingsMenu, isSettingsMenuOpen, rollProjectFilter } from "./header.js";
import { closeCancelRunModal, closeDeleteRunModal, closeKeybindingsModal, closeNewRunModal, confirmCancelRun, confirmDeleteRun, directCancelRun, openCancelRunModal, openDeleteRunModal, openNewRunModal } from "./modals.js";
import { closeProjectConfirmModal, closeProjectNameModal, confirmProjectModal, saveProjectEditor } from "./projects.js";
import { COLUMNS, state } from "./state.js";
import { closeWorkflowConfirmModal, closeWorkflowNameModal, confirmWorkflowModal, saveWorkflowEditor } from "./workflows.js";


  function isTypingElement(el) {
    if (!el) return false;
    const tag = String(el.tagName || "").toUpperCase();
    return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || Boolean(el.isContentEditable);
  }

  function isNewRunModalOpen() {
    const modal = document.getElementById("new-run-modal");
    return Boolean(modal && !modal.hidden);
  }

  function isCancellableRun(run) {
    if (!run) return false;
    return run.status === "queued" || run.status === "running" || run.status === "waiting_for_user";
  }

  function isCancelRunModalOpen() {
    const modal = document.getElementById("cancel-run-modal");
    return Boolean(modal && !modal.hidden);
  }

  function isDeletableRun(run) {
    if (!run) return false;
    return run.status === "succeeded" || run.status === "failed" || run.status === "cancelled";
  }

  function isDeleteRunModalOpen() {
    const modal = document.getElementById("delete-run-modal");
    return Boolean(modal && !modal.hidden);
  }

  function isKeybindingsModalOpen() {
    const modal = document.getElementById("keybindings-modal");
    return Boolean(modal && !modal.hidden);
  }

  function getNonEmptyCardColumns() {
    const boardEl = document.getElementById("board-view");
    if (!boardEl || typeof boardEl.querySelectorAll !== "function") return [];
    const cols = [];
    for (const col of COLUMNS) {
      const cards = Array.from(boardEl.querySelectorAll(
        `[data-col="${col.key}"] .kcard[data-run-id]`));
      if (cards.length > 0) cols.push(cards);
    }
    return cols;
  }

  function navigateBoardCards(dir) {
    const cols = getNonEmptyCardColumns();
    if (cols.length === 0) return null;

    const activeEl = document.activeElement;
    const activeRunId = (activeEl && activeEl.dataset && activeEl.dataset.runId) || state.focusedRunId || null;

    let colIdx = -1;
    let rowIdx = -1;
    if (activeRunId) {
      for (let c = 0; c < cols.length; c++) {
        for (let r = 0; r < cols[c].length; r++) {
          if (cols[c][r].dataset && cols[c][r].dataset.runId === activeRunId) {
            colIdx = c;
            rowIdx = r;
            break;
          }
        }
        if (colIdx !== -1) break;
      }
    }

    let targetCard = null;
    if (colIdx === -1) {
      targetCard = cols[0][0];
    } else if (dir === "down") {
      const nextRow = Math.min(rowIdx + 1, cols[colIdx].length - 1);
      targetCard = cols[colIdx][nextRow];
    } else if (dir === "up") {
      const nextRow = Math.max(rowIdx - 1, 0);
      targetCard = cols[colIdx][nextRow];
    } else if (dir === "right") {
      const nextCol = Math.min(colIdx + 1, cols.length - 1);
      const nextRow = Math.min(rowIdx, cols[nextCol].length - 1);
      targetCard = cols[nextCol][nextRow];
    } else if (dir === "left") {
      const nextCol = Math.max(colIdx - 1, 0);
      const nextRow = Math.min(rowIdx, cols[nextCol].length - 1);
      targetCard = cols[nextCol][nextRow];
    }

    if (targetCard) {
      state.focusedRunId = (targetCard.dataset && targetCard.dataset.runId) || null;
      if (typeof targetCard.focus === "function") {
        targetCard.focus();
      }
      if (typeof targetCard.scrollIntoView === "function") {
        targetCard.scrollIntoView({ block: "nearest", inline: "nearest" });
      }
    }
    return targetCard;
  }

  function handleBoardKeydown(e) {
    if (state.doctorFailed && e.key !== "Escape") return;
    if (e.isComposing) return;
    // Every key typed into a terminal belongs to the program in it: Escape,
    // letters, and Ctrl combinations must not trigger board shortcuts.
    if (e.target && typeof e.target.closest === "function" && e.target.closest(".xterm")) return;

    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && (e.key === "s" || e.key === "S")) {
      const editorEl = document.getElementById("workflow-editor");
      const projectEditorEl = document.getElementById("project-editor");
      if (editorEl) {
        const nameModal = document.getElementById("workflow-name-modal");
        const confirmModal = document.getElementById("workflow-confirm-modal");
        if (!(nameModal && !nameModal.hidden) && !(confirmModal && !confirmModal.hidden)) {
          e.preventDefault();
          saveWorkflowEditor();
        }
      } else if (projectEditorEl) {
        const nameModal = document.getElementById("project-name-modal");
        const confirmModal = document.getElementById("project-confirm-modal");
        if (!(nameModal && !nameModal.hidden) && !(confirmModal && !confirmModal.hidden)) {
          e.preventDefault();
          saveProjectEditor();
        }
      }
      return;
    }

    if (e.key === "Escape") {
      if (isSettingsMenuOpen()) {
        e.preventDefault();
        closeSettingsMenu({ returnFocus: true });
        return;
      }
      if (isCancelRunModalOpen()) {
        e.preventDefault();
        closeCancelRunModal();
        return;
      }
      if (isDeleteRunModalOpen()) {
        e.preventDefault();
        closeDeleteRunModal();
        return;
      }
      if (isKeybindingsModalOpen()) {
        e.preventDefault();
        closeKeybindingsModal();
        return;
      }
      const chatProjectModal = document.getElementById("chat-project-modal");
      if (chatProjectModal && !chatProjectModal.hidden) {
        e.preventDefault();
        chatProjectModal.hidden = true;
        return;
      }
      if (isNewRunModalOpen()) {
        closeNewRunModal();
        return;
      }
      const wfConfirmModal = document.getElementById("workflow-confirm-modal");
      if (wfConfirmModal && !wfConfirmModal.hidden) {
        e.preventDefault();
        closeWorkflowConfirmModal();
        return;
      }
      const wfNameModal = document.getElementById("workflow-name-modal");
      if (wfNameModal && !wfNameModal.hidden) {
        e.preventDefault();
        closeWorkflowNameModal();
        return;
      }
      const projectConfirmModal = document.getElementById("project-confirm-modal");
      if (projectConfirmModal && !projectConfirmModal.hidden) {
        e.preventDefault();
        closeProjectConfirmModal();
        return;
      }
      const projectNameModal = document.getElementById("project-name-modal");
      if (projectNameModal && !projectNameModal.hidden) {
        e.preventDefault();
        closeProjectNameModal();
        return;
      }
      if (state.selectedRunId) {
        const prevFocusedId = state.focusedRunId;
        selectRun(null);
        if (prevFocusedId) {
          const cardEl = findCardElementByRunId(prevFocusedId);
          if (cardEl && typeof cardEl.focus === "function") {
            cardEl.focus({ preventScroll: true });
          }
        }
        return;
      }
      const activeEl = document.activeElement;
      const targetEl = isTypingElement(activeEl) ? activeEl : (isTypingElement(e.target) ? e.target : null);
      if (targetEl) {
        if (typeof targetEl.blur === "function") targetEl.blur();
        return;
      }
      const focusedCard = (activeEl && activeEl.dataset && activeEl.dataset.runId)
        ? activeEl
        : (e.target && e.target.dataset && e.target.dataset.runId ? e.target : null);
      if (focusedCard) {
        if (typeof focusedCard.blur === "function") focusedCard.blur();
        state.focusedRunId = null;
        return;
      }
      if (state.focusedRunId) {
        state.focusedRunId = null;
      }
      return;
    }

    if (e.ctrlKey || e.metaKey || e.altKey) return;
    const wfConfirmOpen = document.getElementById("workflow-confirm-modal");
    if (wfConfirmOpen && !wfConfirmOpen.hidden) {
      if (e.key === "y") {
        e.preventDefault();
        confirmWorkflowModal();
      } else if (e.key === "n") {
        e.preventDefault();
        closeWorkflowConfirmModal();
      }
      return;
    }
    const projectConfirmOpen = document.getElementById("project-confirm-modal");
    if (projectConfirmOpen && !projectConfirmOpen.hidden) {
      if (e.key === "y") {
        e.preventDefault();
        confirmProjectModal();
      } else if (e.key === "n") {
        e.preventDefault();
        closeProjectConfirmModal();
      }
      return;
    }
    if (isCancelRunModalOpen()) {
      if (e.key === "y") {
        e.preventDefault();
        confirmCancelRun();
      } else if (e.key === "n") {
        e.preventDefault();
        closeCancelRunModal();
      }
      return;
    }
    if (isDeleteRunModalOpen()) {
      if (e.key === "y") {
        e.preventDefault();
        confirmDeleteRun();
      } else if (e.key === "n") {
        e.preventDefault();
        closeDeleteRunModal();
      }
      return;
    }
    if (isSettingsMenuOpen() || isKeybindingsModalOpen() || isNewRunModalOpen()) return;
    const wfNameModalOpen = document.getElementById("workflow-name-modal");
    if (wfNameModalOpen && !wfNameModalOpen.hidden) return;
    const wfConfirmModalOpen = document.getElementById("workflow-confirm-modal");
    if (wfConfirmModalOpen && !wfConfirmModalOpen.hidden) return;
    const projectNameModalOpen = document.getElementById("project-name-modal");
    if (projectNameModalOpen && !projectNameModalOpen.hidden) return;
    const projectConfirmModalOpen = document.getElementById("project-confirm-modal");
    if (projectConfirmModalOpen && !projectConfirmModalOpen.hidden) return;
    if (state.routeKind && state.routeKind !== "board") return;
    if (isTypingElement(e.target) || isTypingElement(document.activeElement)) return;
    if (state.selectedRunId) {
      const run = Array.isArray(state.runs) ? state.runs.find(r => r && r.id === state.selectedRunId) : null;
      if (e.key === "d" && isDeletableRun(run)) {
        e.preventDefault();
        openDeleteRunModal(state.selectedRunId);
      } else if (e.key === "d" && isCancellableRun(run)) {
        e.preventDefault();
        openCancelRunModal(state.selectedRunId);
      } else if (e.key === "c" && isCancellableRun(run)) {
        e.preventDefault();
        directCancelRun(state.selectedRunId);
      } else if (e.key === "x") {
        if (isCancellableRun(run)) {
          e.preventDefault();
          openCancelRunModal(state.selectedRunId);
        } else if (isDeletableRun(run)) {
          e.preventDefault();
          openDeleteRunModal(state.selectedRunId);
        }
      }
      return;
    }

    if (e.key === "/") {
      e.preventDefault();
      const searchEl = document.getElementById("search-input");
      if (searchEl && typeof searchEl.focus === "function") searchEl.focus();
      return;
    }
    if (e.key === "n") {
      e.preventDefault();
      openNewRunModal();
      return;
    }
    if (e.key === "p") {
      e.preventDefault();
      rollProjectFilter(1);
      return;
    }
    if (e.key === "P") {
      e.preventDefault();
      rollProjectFilter(-1);
      return;
    }
    if (e.key === "j" || e.key === "ArrowDown") {
      e.preventDefault();
      navigateBoardCards("down");
      return;
    }
    if (e.key === "k" || e.key === "ArrowUp") {
      e.preventDefault();
      navigateBoardCards("up");
      return;
    }
    if (e.key === "l" || e.key === "ArrowRight") {
      e.preventDefault();
      navigateBoardCards("right");
      return;
    }
    if (e.key === "h" || e.key === "ArrowLeft") {
      e.preventDefault();
      navigateBoardCards("left");
      return;
    }
    if (e.key === "d" || e.key === "x") {
      const activeEl = document.activeElement;
      const activeCardId = (activeEl && activeEl.dataset && activeEl.dataset.runId) || null;
      if (activeCardId) {
        const run = Array.isArray(state.runs) ? state.runs.find(r => r && r.id === activeCardId) : null;
        if (isDeletableRun(run)) {
          e.preventDefault();
          state.focusedRunId = activeCardId;
          openDeleteRunModal(activeCardId);
        } else if (e.key === "x" && isCancellableRun(run)) {
          e.preventDefault();
          state.focusedRunId = activeCardId;
          openCancelRunModal(activeCardId);
        }
      }
      return;
    }
    if (e.key === " " || e.key === "Enter") {
      const activeEl = document.activeElement;
      const activeCardId = (activeEl && activeEl.dataset && activeEl.dataset.runId) || null;
      if (activeCardId) {
        e.preventDefault();
        state.focusedRunId = activeCardId;
        selectRun(activeCardId);
      }
    }
  }
  document.addEventListener("keydown", handleBoardKeydown);
