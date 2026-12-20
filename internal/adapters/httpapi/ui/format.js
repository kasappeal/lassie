
  export function escapeHTML(val) {
    if (val === null || val === undefined) return "";
    return String(val)
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  export function shortID(id) {
    if (!id) return "";
    if (id.length <= 12) return id;
    return id.slice(0, 8) + "…" + id.slice(-4);
  }

  export function relativeTime(iso) {
    if (!iso) return "";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return "";
    const diffSec = Math.max(0, Math.floor((Date.now() - d.getTime()) / 1000));
    if (diffSec < 5) return "just now";
    if (diffSec < 60) return diffSec + "s ago";
    const diffMin = Math.floor(diffSec / 60);
    if (diffMin < 60) return diffMin + "m ago";
    const diffHr = Math.floor(diffMin / 60);
    if (diffHr < 24) return diffHr + "h ago";
    const diffDay = Math.floor(diffHr / 24);
    if (diffDay < 7) return diffDay + "d ago";
    if (diffDay < 30) return Math.floor(diffDay / 7) + "w ago";
    if (diffDay < 365) return Math.min(11, Math.floor(diffDay / 30)) + "mo ago";
    return Math.floor(diffDay / 365) + "y ago";
  }

  export function formatTimestamp(iso) {
    if (!iso) return "—";
    const d = new Date(iso);
    if (isNaN(d.getTime())) return escapeHTML(iso);
    return escapeHTML(d.toISOString().replace("T", " ").replace(/\.\d+Z$/, " UTC"));
  }

  export function formatDuration(ms) {
    if (!(ms >= 1000)) return "0s";
    const units = [
      ["d", 24 * 3600],
      ["h", 3600],
      ["m", 60],
      ["s", 1],
    ];
    let rem = Math.floor(ms / 1000);
    const parts = [];
    units.forEach(([suffix, size]) => {
      const value = Math.floor(rem / size);
      rem -= value * size;
      if (value > 0) parts.push(value + suffix);
    });
    return parts.length ? parts.join(" ") : "0s";
  }

  export function computeStepDurations(events, nowMs) {
    const acc = {};
    (events || []).forEach(ev => {
      if (!ev || !ev.data) return;
      const stepId = ev.data.step;
      const t = ev.created_at ? new Date(ev.created_at).getTime() : NaN;
      if (!stepId || isNaN(t)) return;
      const entry = acc[stepId] || (acc[stepId] = { closedMs: 0, openStart: null });
      if (ev.type === "step_started") {
        entry.openStart = t;
      } else if (ev.type === "step_reported" && entry.openStart !== null) {
        entry.closedMs += Math.max(0, t - entry.openStart);
        entry.openStart = null;
      }
    });
    Object.keys(acc).forEach(stepId => {
      const entry = acc[stepId];
      entry.totalMs = entry.closedMs + (entry.openStart !== null ? Math.max(0, nowMs - entry.openStart) : 0);
    });
    return acc;
  }

  export function displayTaskTitle(task) {
    if (!task) return "";
    if (task.title) return task.title;
    const raw = (task.input || "").trim();
    if (!raw) return "";
    const firstLine = raw.split("\n").map(l => l.trim()).find(Boolean) || raw;
    return firstLine.length > 60 ? firstLine.slice(0, 59).trimEnd() + "…" : firstLine;
  }

  export function formatBytes(n) {
    const size = Number(n) || 0;
    if (size < 1024) return `${size} B`;
    const units = ["KB", "MB", "GB", "TB"];
    let value = size / 1024;
    let unit = 0;
    while (value >= 1024 && unit < units.length - 1) {
      value /= 1024;
      unit++;
    }
    return `${value < 10 ? value.toFixed(1) : Math.round(value)} ${units[unit]}`;
  }
