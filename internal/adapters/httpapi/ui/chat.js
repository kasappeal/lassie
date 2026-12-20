import { escapeHTML } from "./format.js";
import { navigateHash } from "./router.js";
import { reloadTerminalPrefs, state, terminalOptionsFromPrefs, terminalPrefsListeners } from "./state.js";

  // Chat: a real terminal in the browser running the harness from
  // defaults.chat.harness in the project's checkout. Nothing is persisted;
  // leaving the page or ending the chat kills the process.
  let chatSession = null;
  const openTerminals = new Set();

  export function applyTerminalPrefsToOpenTerminals() {
    const options = terminalOptionsFromPrefs(state.terminalPrefs);
    for (const session of Array.from(openTerminals)) {
      const term = session.term;
      if (!term || !term.options) continue;
      for (const key of Object.keys(options)) {
        if (term.options[key] !== options[key]) {
          term.options[key] = options[key];
        }
      }
      try { session.fit.fit(); } catch (_) {}
    }
  }

  terminalPrefsListeners.add(applyTerminalPrefsToOpenTerminals);
  if (typeof window !== "undefined" && typeof window.addEventListener === "function") {
    window.addEventListener("storage", (e) => {
      if (!e || e.key === null || (typeof e.key === "string" && e.key.startsWith("lassie.terminal."))) {
        reloadTerminalPrefs();
      }
    });
  }

  // mountTerminal shows a server-side terminal in host over the WebSocket at
  // wsPath (a path with its query, without cols and rows). It is shared by the
  // chat and by attaching to a run's agent sessions. The returned object's
  // dispose() closes the socket, which ends or detaches the server process.
  function mountTerminal(host, status, wsPath, readyMessage, onEnded) {
    const term = new Terminal({ ...terminalOptionsFromPrefs(state.terminalPrefs), theme: { background: "#0d0f14" } });
    const fit = new FitAddon.FitAddon();
    term.loadAddon(fit);
    term.open(host);
    fit.fit();

    const scheme = window.location.protocol === "https:" ? "wss" : "ws";
    const sep = wsPath.includes("?") ? "&" : "?";
    const ws = new WebSocket(`${scheme}://${window.location.host}${wsPath}${sep}cols=${term.cols}&rows=${term.rows}`);
    ws.binaryType = "arraybuffer";
    const encoder = new TextEncoder();
    const observer = new ResizeObserver(() => { try { fit.fit(); } catch (_) {} });
    observer.observe(host);
    const session = { ws, term, fit, observer, closing: false };
    openTerminals.add(session);
    session.dispose = () => {
      session.closing = true;
      openTerminals.delete(session);
      try { ws.close(); } catch (_) {}
      try { observer.disconnect(); } catch (_) {}
      try { term.dispose(); } catch (_) {}
    };

    let opened = false;
    ws.onopen = () => {
      opened = true;
      if (readyMessage) status.textContent = readyMessage;
      term.focus();
    };
    ws.onmessage = ev => {
      term.write(typeof ev.data === "string" ? ev.data : new Uint8Array(ev.data));
    };
    ws.onclose = ev => {
      if (session.closing) return;
      status.hidden = false;
      status.classList.add("error");
      if (ev.reason) status.textContent = ev.reason;
      else status.textContent = opened ? "The session ended." : "Could not open the terminal.";
      if (onEnded) onEnded();
    };
    term.onData(data => {
      if (ws.readyState === WebSocket.OPEN) ws.send(encoder.encode(data));
    });
    term.onResize(({ cols, rows }) => {
      if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: "resize", cols, rows }));
    });
    return session;
  }

  export function closeChatTerminal() {
    const session = chatSession;
    if (!session) return;
    chatSession = null;
    session.dispose();
    const endBtn = document.getElementById("chat-end-btn");
    if (endBtn) endBtn.hidden = true;
  }

  // The Chat button opens the chat on the project the board is filtered to,
  // or asks which project to talk about.
  export function startChat() {
    if (state.projectFilter) {
      navigateHash(`#/chat/${encodeURIComponent(state.projectFilter)}`);
      return;
    }
    openChatProjectModal();
  }

  const chatProjectModalEl = document.getElementById("chat-project-modal");
  const chatProjectSearchEl = document.getElementById("chat-project-search");
  const chatProjectListEl = document.getElementById("chat-project-list");

  function renderChatProjectList() {
    const query = chatProjectSearchEl.value.trim().toLowerCase();
    const projects = (state.projects || []).filter(p => !query || p.name.toLowerCase().includes(query) || String(p.path || "").toLowerCase().includes(query));
    chatProjectListEl.innerHTML = projects.length
      ? projects.map(p => `<button type="button" data-chat-project="${escapeHTML(p.name)}"><strong>${escapeHTML(p.name)}</strong><br><span class="chat-path">${escapeHTML(p.path || "")}</span></button>`).join("")
      : `<div class="chat-status" style="border:0;background:none">No matching projects.</div>`;
  }

  function openChatProjectModal() {
    chatProjectSearchEl.value = "";
    renderChatProjectList();
    chatProjectModalEl.hidden = false;
    chatProjectSearchEl.focus();
  }

  function closeChatProjectModal() {
    chatProjectModalEl.hidden = true;
  }

  function chooseChatProject(name) {
    closeChatProjectModal();
    navigateHash(`#/chat/${encodeURIComponent(name)}`);
  }

  export function openChatTerminal(project) {
    const content = document.getElementById("chat-content");
    const title = document.getElementById("chat-page-title");
    const endBtn = document.getElementById("chat-end-btn");
    if (title) title.textContent = project;
    if (!content) return;
    if (typeof Terminal === "undefined" || typeof FitAddon === "undefined") {
      content.innerHTML = `<div class="chat-picker"><div class="chat-status error">The terminal could not be loaded.</div></div>`;
      return;
    }
    content.innerHTML = `<div class="chat-terminal-wrap"><div id="chat-terminal" class="chat-terminal"></div><div id="chat-status" class="chat-status" hidden></div></div>`;
    const host = document.getElementById("chat-terminal");
    const status = document.getElementById("chat-status");
    chatSession = mountTerminal(host, status,
      `/v1/chat/terminal?project=${encodeURIComponent(project)}`,
      "",
      () => { if (endBtn) endBtn.hidden = true; });
    if (endBtn) endBtn.hidden = false;
  }

  // Attach: open a live agent session of a run (the coordinator, or a step's
  // worker) as a terminal. Closing it only detaches; the agent keeps running.
  // Typing goes straight to the agent and is not recorded in the run's history.
  let attachSession = null;

  export function closeAttachModal() {
    if (attachSession) {
      attachSession.dispose();
      attachSession = null;
    }
    const modal = document.getElementById("attach-modal");
    if (modal) modal.hidden = true;
  }

  export function openAttachModal(runId, stepId) {
    if (typeof Terminal === "undefined" || typeof FitAddon === "undefined") return;
    closeAttachModal();
    const modal = document.getElementById("attach-modal");
    const title = document.getElementById("attach-title");
    const host = document.getElementById("attach-terminal");
    const status = document.getElementById("attach-status");
    status.classList.remove("error");
    status.textContent = "Connecting…";
    title.textContent = stepId ? `${runId} / ${stepId}` : `${runId} / coordinator`;
    host.innerHTML = "";
    modal.hidden = false;
    const query = stepId ? `?step=${encodeURIComponent(stepId)}` : "";
    attachSession = mountTerminal(host, status,
      `/v1/runs/${encodeURIComponent(runId)}/terminal${query}`,
      "Attached. What you type goes straight to the agent and is not recorded in the run's history. Closing detaches.");
  }

  const attachCloseBtnEl = document.getElementById("attach-close-btn");
  if (attachCloseBtnEl) attachCloseBtnEl.addEventListener("click", closeAttachModal);
  const drawerAttachBtnEl = document.getElementById("drawer-attach-btn");
  if (drawerAttachBtnEl) drawerAttachBtnEl.addEventListener("click", () => openAttachModal(drawerAttachBtnEl.dataset.runId, ""));

  const chatBtnEl = document.getElementById("chat-btn");
  if (chatBtnEl) chatBtnEl.addEventListener("click", startChat);
  const chatEndBtnEl = document.getElementById("chat-end-btn");
  if (chatEndBtnEl) chatEndBtnEl.addEventListener("click", () => navigateHash("#/"));
  if (chatProjectModalEl) {
    document.getElementById("chat-project-close-btn").addEventListener("click", closeChatProjectModal);
    chatProjectModalEl.addEventListener("click", e => {
      if (e.target === chatProjectModalEl) closeChatProjectModal();
      const btn = e.target && typeof e.target.closest === "function" ? e.target.closest("[data-chat-project]") : null;
      if (btn) chooseChatProject(btn.dataset.chatProject);
    });
    chatProjectSearchEl.addEventListener("input", renderChatProjectList);
    chatProjectSearchEl.addEventListener("keydown", e => {
      if (e.key !== "Enter") return;
      const first = chatProjectListEl.querySelector("[data-chat-project]");
      if (first) {
        e.preventDefault();
        chooseChatProject(first.dataset.chatProject);
      }
    });
  }
