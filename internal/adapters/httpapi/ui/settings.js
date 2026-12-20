import { updateDesktopNotifButton, updateSwimLanesButton } from "./header.js";
import { SETTINGS_TABS, settingsTabForKind, state } from "./state.js";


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
    }
  }
