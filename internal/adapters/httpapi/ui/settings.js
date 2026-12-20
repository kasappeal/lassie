import { updateDesktopNotifButton, updateSwimLanesButton } from "./header.js";
import { resetTerminalPrefs, setTerminalPref, SETTINGS_TABS, settingsTabForKind, state, terminalPrefsListeners } from "./state.js";


  function setControlValue(id, value) {
    const el = document.getElementById(id);
    if (el) el.value = value;
  }

  function setBlinkButton(value) {
    const btn = document.getElementById("terminal-cursor-blink");
    if (!btn) return;
    btn.setAttribute("aria-pressed", value ? "true" : "false");
    btn.textContent = value ? "On" : "Off";
  }

  export function refreshTerminalPrefsForm() {
    const prefs = state.terminalPrefs;
    setControlValue("terminal-font-size", String(prefs.fontSize));
    setControlValue("terminal-line-height", String(prefs.lineHeight));
    setControlValue("terminal-font-family", prefs.fontFamily);
    setControlValue("terminal-cursor-style", prefs.cursorStyle);
    setControlValue("terminal-scrollback", String(prefs.scrollback));
    setBlinkButton(Boolean(prefs.cursorBlink));
  }

  export function handleTerminalPrefChange(field, value) {
    if (field === "cursorBlink") {
      setTerminalPref("cursorBlink", value === true || value === "true" || value === "on");
    } else {
      setTerminalPref(field, value);
    }
    refreshTerminalPrefsForm();
  }

  function resetTerminalPrefsForm() {
    resetTerminalPrefs();
    refreshTerminalPrefsForm();
  }

  terminalPrefsListeners.add(refreshTerminalPrefsForm);

  const fontSizeEl = document.getElementById("terminal-font-size");
  if (fontSizeEl) fontSizeEl.addEventListener("change", e => handleTerminalPrefChange("fontSize", e.target.value));
  const lineHeightEl = document.getElementById("terminal-line-height");
  if (lineHeightEl) lineHeightEl.addEventListener("change", e => handleTerminalPrefChange("lineHeight", e.target.value));
  const fontFamilyEl = document.getElementById("terminal-font-family");
  if (fontFamilyEl) fontFamilyEl.addEventListener("change", e => handleTerminalPrefChange("fontFamily", e.target.value));
  const cursorStyleEl = document.getElementById("terminal-cursor-style");
  if (cursorStyleEl) cursorStyleEl.addEventListener("input", e => handleTerminalPrefChange("cursorStyle", e.target.value));
  const cursorBlinkEl = document.getElementById("terminal-cursor-blink");
  if (cursorBlinkEl) cursorBlinkEl.addEventListener("click", () => handleTerminalPrefChange("cursorBlink", !state.terminalPrefs.cursorBlink));
  const scrollbackEl = document.getElementById("terminal-scrollback");
  if (scrollbackEl) scrollbackEl.addEventListener("change", e => handleTerminalPrefChange("scrollback", e.target.value));
  const resetEl = document.getElementById("terminal-reset-btn");
  if (resetEl) resetEl.addEventListener("click", resetTerminalPrefsForm);

  export function renderSettingsView(route) {
    const kind = route ? route.kind : "";
    const activeKey = settingsTabForKind(kind);
    for (const tab of SETTINGS_TABS) {
      const link = document.getElementById(`settings-tab-${tab.key}`);
      if (!link) continue;
      if (tab.key === activeKey) {
        link.setAttribute("aria-current", "page");
      } else if (typeof link.removeAttribute === "function") {
        link.removeAttribute("aria-current");
      }
    }
    if (kind === "settings-ui") {
      updateDesktopNotifButton();
      updateSwimLanesButton();
    } else if (kind === "settings-terminal") {
      refreshTerminalPrefsForm();
    }
  }
