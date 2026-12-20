import { selectRun } from "./events.js";
import { shortID } from "./format.js";
import { state } from "./state.js";


  let toastTimer = null;
  let toastClickHandler = null;
  export function showToast(msg, opts = {}) {
    const el = document.getElementById("toast");
    el.textContent = msg;
    if (typeof opts.onClick === "function") {
      toastClickHandler = opts.onClick;
      el.classList.add("clickable");
    } else {
      toastClickHandler = null;
      el.classList.remove("clickable");
    }
    el.hidden = false;
    clearTimeout(toastTimer);
    const duration = opts.duration || 3200;
    toastTimer = setTimeout(() => {
      el.hidden = true;
      el.classList.remove("clickable");
      toastClickHandler = null;
    }, duration);
  }

  document.getElementById("toast").addEventListener("click", () => {
    if (typeof toastClickHandler === "function") {
      const fn = toastClickHandler;
      toastClickHandler = null;
      const el = document.getElementById("toast");
      el.hidden = true;
      el.classList.remove("clickable");
      clearTimeout(toastTimer);
      fn();
    }
  });

  export function notifyRunWaiting(run) {
    const sid = shortID(run.id);
    const project = run.project || "project";
    const rawTask = ((run.task && run.task.input) || "").replace(/\s+/g, " ").trim();
    const taskSummary = rawTask.length > 90 ? rawTask.slice(0, 87) + "…" : (rawTask || "Waiting for your input");

    showToast(`Run ${sid} (${project}) is waiting for your input — click to open`, {
      duration: 6000,
      onClick: () => selectRun(run.id)
    });

    if ("Notification" in window && Notification.permission === "granted" && state.desktopNotifEnabled) {
      try {
        const notif = new Notification(`Lassie: ${project} waiting for input`, {
          body: `${sid} — ${taskSummary}`,
          tag: `lassie-waiting-${run.id}`
        });
        notif.onclick = () => {
          window.focus();
          selectRun(run.id);
          notif.close();
        };
      } catch (_) {}
    }
  }
