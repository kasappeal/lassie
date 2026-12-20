import { fetchJSON } from "./events.js";
import { escapeHTML, formatTimestamp } from "./format.js";
import { closeSettingsMenu } from "./header.js";
import { currentLocationHash, handleHashChange, navigateHash } from "./router.js";
import { state } from "./state.js";
import { showToast } from "./toast.js";
import { workflowHasUnsavedChanges } from "./workflows.js";


  export function projectHasUnsavedChanges() {
    return Boolean(state.projectEditor && state.projectEditor.dirty);
  }

  // Projects catalog and editor
  function projectWorktreeLabel(mode) {
    if (mode === "always") return "Always";
    if (mode === "never") return "Never";
    return "Auto";
  }

  function makeProjectEditorFromData(data, isNew) {
    const src = data || {};
    const inherited = src.inherited_defaults || {};
    return {
      name: src.name || "",
      isNew: Boolean(isNew),
      path: src.path || "",
      worktree: src.worktree || "auto",
      coordinator: src.coordinator || "",
      allowlist: Array.isArray(src.allowlist) ? src.allowlist.slice() : [],
      setup_script: src.setup_script || "",
      step_script: src.step_script || "",
      teardown_script: src.teardown_script || "",
      inherited_defaults: {
        setup_script: inherited.setup_script || "",
        step_script: inherited.step_script || "",
        teardown_script: inherited.teardown_script || "",
        coordinator: inherited.coordinator || "",
        worktree: inherited.worktree || "auto"
      },
      allowlist_details: Array.isArray(src.allowlist_details)
        ? src.allowlist_details.map(item => ({ name: (item && item.name) || "", description: (item && item.description) || "" }))
        : [],
      valid: src.valid !== false,
      diagnostics: Array.isArray(src.diagnostics) ? src.diagnostics.slice() : [],
      active_runs: Number.isFinite(Number(src.active_runs)) ? Number(src.active_runs) : 0,
      revision: src.revision || "",
      modified: src.modified || "",
      config_path: src.config_path || "",
      saving: false,
      saveError: "",
      serverErrors: []
    };
  }

  function markProjectDirty() {
    const editor = state.projectEditor;
    if (!editor) return;
    editor.dirty = true;
    editor.serverErrors = [];
  }

  function projectCoordinatorNames(editor) {
    const names = new Set();
    for (const project of state.projects || []) {
      if (project && project.coordinator) names.add(project.coordinator);
    }
    for (const project of state.projectCatalog || []) {
      if (project && project.coordinator) names.add(project.coordinator);
    }
    if (editor && editor.coordinator) names.add(editor.coordinator);
    return Array.from(names).sort((a, b) => String(a).localeCompare(String(b)));
  }

  function projectWorkflowCatalogItems(editor) {
    const byName = new Map();
    for (const workflow of state.workflows || []) {
      if (!workflow || !workflow.name) continue;
      byName.set(workflow.name, { name: workflow.name, description: workflow.description || "" });
    }
    for (const item of (editor && editor.allowlist_details) || []) {
      if (!item || !item.name) continue;
      const existing = byName.get(item.name);
      if (!existing) byName.set(item.name, { name: item.name, description: item.description || "" });
      else if (!existing.description && item.description) existing.description = item.description;
    }
    for (const name of (editor && editor.allowlist) || []) {
      if (name && !byName.has(name)) byName.set(name, { name, description: "" });
    }
    return Array.from(byName.values()).sort((a, b) => String(a.name).localeCompare(String(b.name)));
  }

  function projectAllowlistWarnings(editor) {
    const known = new Map();
    for (const workflow of state.workflows || []) {
      if (workflow && workflow.name) known.set(workflow.name, workflow.description || "");
    }
    if (known.size === 0) {
      for (const item of (editor && editor.allowlist_details) || []) {
        if (item && item.name) known.set(item.name, item.description || "");
      }
    }
    const warnings = [];
    for (const name of (editor && editor.allowlist) || []) {
      if (!name) {
        warnings.push("An empty allowlist entry is not allowed.");
        continue;
      }
      if (!known.has(name)) {
        warnings.push(`Workflow "${name}" is not in the catalog and will be rejected.`);
        continue;
      }
      if (!String(known.get(name) || "").trim()) {
        warnings.push(`Workflow "${name}" has no description and will be rejected.`);
      }
    }
    return warnings;
  }

  function projectFieldErrorHTML(field) {
    return `<div class="workflow-field-error" data-project-error-field="${escapeHTML(field)}" hidden></div>`;
  }

  function buildProjectCoordinatorOptionsHTML(editor) {
    const options = [`<option value=""${!editor.coordinator ? " selected" : ""}>Built-in</option>`];
    for (const name of projectCoordinatorNames(editor)) {
      options.push(`<option value="${escapeHTML(name)}"${editor.coordinator === name ? " selected" : ""}>${escapeHTML(name)}</option>`);
    }
    return options.join("");
  }

  function buildProjectAllowlistOptionsHTML(editor) {
    const selected = new Set(editor.allowlist || []);
    return projectWorkflowCatalogItems(editor).map(workflow => {
      const description = workflow.description ? ` — ${workflow.description}` : " — No description";
      return `<option value="${escapeHTML(workflow.name)}"${selected.has(workflow.name) ? " selected" : ""}>${escapeHTML(workflow.name + description)}</option>`;
    }).join("");
  }

  function projectEditorHTML(editor) {
    const diagnostics = (editor.diagnostics || []).map(item => `<li>${escapeHTML(item)}</li>`).join("");
    const diagnosticsHTML = diagnostics ? `<ul class="project-diagnostics">${diagnostics}</ul>` : "";
    const saveErrorHTML = editor.saveError ? `<div class="form-error project-save-error">${escapeHTML(editor.saveError)}</div>` : "";
    const warnings = projectAllowlistWarnings(editor);
    const warningHTML = warnings.length
      ? `<div id="project-allowlist-warning" class="form-error">${warnings.map(escapeHTML).join(" ")}</div>`
      : `<div id="project-allowlist-warning" class="form-error" hidden></div>`;
    const inherited = editor.inherited_defaults || {};
    const setupPlaceholder = inherited.setup_script || "Inherited default";
    const stepPlaceholder = inherited.step_script || "Inherited default";
    const teardownPlaceholder = inherited.teardown_script || "Inherited default";
    const meta = [
      `Revision: ${escapeHTML(editor.revision ? editor.revision.slice(0, 12) + (editor.revision.length > 12 ? "…" : "") : "not saved")}`,
      editor.modified ? `Modified: ${escapeHTML(formatTimestamp(editor.modified))}` : "",
      `Active runs: ${escapeHTML(editor.active_runs || 0)}`,
      `Config: ${escapeHTML(editor.config_path || "—")}`
    ].filter(Boolean).join(" · ");
    const deleteButton = editor.isNew ? "" : `<button type="button" class="danger" data-project-action="delete">Delete</button>`;
    const nameDisabled = editor.isNew ? "" : " disabled";
    const nameHint = editor.isNew ? "Name is immutable after creation." : "Name is immutable after creation.";
    const allowlistOptions = buildProjectAllowlistOptionsHTML(editor);
    const allowlistSize = Math.max(3, Math.min(8, projectWorkflowCatalogItems(editor).length || 3));
    return `
      <div id="project-editor" class="project-editor">
        <div class="workflow-detail-head">
          <div class="workflow-detail-title">
            <button type="button" class="ghost" data-project-action="back-to-list">← Projects</button>
            <span class="workflow-name">${escapeHTML(editor.name)}</span>
            ${editor.isNew ? `<span class="chip slug">new</span>` : `<span class="chip">${editor.valid ? "valid" : "invalid"}</span>`}
          </div>
          <div class="workflow-detail-actions">
            <span class="wf-apply-note">Changes apply to new submissions only.</span>
            ${deleteButton}
            <button type="button" class="primary" data-project-action="save"${editor.saving ? " disabled" : ""}>${editor.saving ? "Saving…" : "Save"}</button>
          </div>
        </div>
        ${saveErrorHTML}
        ${diagnosticsHTML}
        <div class="project-editor-grid">
          <div class="project-field">
            <label for="project-detail-name">Name</label>
            <input id="project-detail-name" type="text" data-project-field="name" value="${escapeHTML(editor.name || "")}" autocomplete="off"${nameDisabled}>
            <div class="hint">${nameHint}</div>
            ${projectFieldErrorHTML("name")}
          </div>
          <div class="project-field">
            <label for="project-path-input">Path</label>
            <input id="project-path-input" type="text" data-project-field="path" value="${escapeHTML(editor.path || "")}" autocomplete="off" placeholder="/path/to/project">
            ${projectFieldErrorHTML("path")}
          </div>
          <div class="project-field">
            <label for="project-worktree-select">Worktree</label>
            <select id="project-worktree-select" data-project-field="worktree">
              <option value="auto"${editor.worktree === "auto" ? " selected" : ""}>Auto</option>
              <option value="always"${editor.worktree === "always" ? " selected" : ""}>Always</option>
              <option value="never"${editor.worktree === "never" ? " selected" : ""}>Never</option>
            </select>
            ${projectFieldErrorHTML("worktree")}
          </div>
          <div class="project-field">
            <label for="project-coordinator-select">Coordinator</label>
            <select id="project-coordinator-select" data-project-field="coordinator">${buildProjectCoordinatorOptionsHTML(editor)}</select>
            ${projectFieldErrorHTML("coordinator")}
          </div>
          <div class="project-field">
            <label for="project-allowlist-select">Workflow allowlist</label>
            <select id="project-allowlist-select" class="project-allowlist-select" multiple size="${allowlistSize}" data-project-field="allowlist">${allowlistOptions}</select>
            ${warningHTML}
            ${projectFieldErrorHTML("allowlist")}
          </div>
          <div class="project-field">
            <label for="project-setup-script-input">Setup script</label>
            <input id="project-setup-script-input" type="text" data-project-field="setup_script" value="${escapeHTML(editor.setup_script || "")}" placeholder="${escapeHTML(setupPlaceholder)}" autocomplete="off">
            <div class="hint">Leave empty to inherit the default${inherited.setup_script ? ` (${escapeHTML(inherited.setup_script)})` : ""}.</div>
            ${projectFieldErrorHTML("setup_script")}
          </div>
          <div class="project-field">
            <label for="project-step-script-input">Step script</label>
            <input id="project-step-script-input" type="text" data-project-field="step_script" value="${escapeHTML(editor.step_script || "")}" placeholder="${escapeHTML(stepPlaceholder)}" autocomplete="off">
            <div class="hint">Leave empty to inherit the default${inherited.step_script ? ` (${escapeHTML(inherited.step_script)})` : ""}.</div>
            ${projectFieldErrorHTML("step_script")}
          </div>
          <div class="project-field">
            <label for="project-teardown-script-input">Teardown script</label>
            <input id="project-teardown-script-input" type="text" data-project-field="teardown_script" value="${escapeHTML(editor.teardown_script || "")}" placeholder="${escapeHTML(teardownPlaceholder)}" autocomplete="off">
            <div class="hint">Leave empty to inherit the default${inherited.teardown_script ? ` (${escapeHTML(inherited.teardown_script)})` : ""}.</div>
            ${projectFieldErrorHTML("teardown_script")}
          </div>
        </div>
        <input type="hidden" id="project-revision" value="${escapeHTML(editor.revision || "")}">
        <div class="workflow-detail-meta">${meta}</div>
        <div id="project-validation-summary" class="project-validation-summary"></div>
      </div>
    `;
  }

  function projectFieldFromServerPath(field, editor) {
    const name = (editor && editor.name) || "";
    const prefix = `projects.${name}.`;
    if (field && field.startsWith(prefix)) {
      const rest = field.slice(prefix.length);
      if (rest.startsWith("workflows[")) return "allowlist";
      return rest;
    }
    if (field === `projects.${name}`) return "name";
    if (field && field.startsWith("projects.") && field.endsWith(".name")) return "name";
    return field || "";
  }

  function updateProjectAllowlistWarning() {
    const editor = state.projectEditor;
    const el = document.getElementById("project-allowlist-warning");
    if (!editor || !el) return;
    const warnings = projectAllowlistWarnings(editor);
    if (warnings.length === 0) {
      el.hidden = true;
      el.textContent = "";
      return;
    }
    el.hidden = false;
    el.textContent = warnings.join(" ");
  }

  function updateProjectValidationUI() {
    const editor = state.projectEditor;
    const content = document.getElementById("projects-content");
    if (!editor || !content) return;
    const errors = (editor.serverErrors || []).slice();
    if (typeof content.querySelectorAll === "function") {
      content.querySelectorAll("[data-project-error-field]").forEach(el => {
        el.hidden = true;
        el.textContent = "";
      });
      for (const error of errors) {
        const local = projectFieldFromServerPath(error.field, editor);
        const el = content.querySelector(`[data-project-error-field="${local}"]`);
        if (!el) continue;
        el.hidden = false;
        el.textContent = el.textContent ? `${el.textContent}; ${error.message}` : error.message;
      }
    }
    const summary = document.getElementById("project-validation-summary");
    if (summary) {
      if (errors.length === 0) {
        summary.innerHTML = `<div class="workflow-validation-ok">No validation issues.</div>`;
      } else {
        summary.innerHTML = `<div class="workflow-validation-title">${errors.length} validation issue${errors.length === 1 ? "" : "s"}</div>` +
          `<ul class="workflow-validation-list">` +
          errors.map(err => `<li><span class="workflow-validation-field">${escapeHTML(err.field)}</span> — ${escapeHTML(err.message)}</li>`).join("") +
          `</ul>`;
      }
    }
    updateProjectAllowlistWarning();
  }

  function setProjectsPageHead(opts) {
    const titleEl = document.getElementById("projects-page-title");
    const kickerEl = document.getElementById("projects-page-kicker");
    const searchEl = document.getElementById("project-search-input");
    const newBtn = document.getElementById("new-project-btn");
    if (titleEl) titleEl.textContent = opts.title || "Projects";
    if (kickerEl) kickerEl.textContent = opts.kicker || "Configuration";
    if (searchEl) {
      searchEl.placeholder = opts.placeholder || "Filter projects…";
      if (document.activeElement !== searchEl && searchEl.value !== state.projectSearchQuery) {
        searchEl.value = state.projectSearchQuery;
      }
    }
    if (newBtn) newBtn.hidden = Boolean(opts.hideNew);
  }

  export function renderProjectListPage() {
    const content = document.getElementById("projects-content");
    if (!content) return;
    setProjectsPageHead({ title: "Projects", kicker: "Configuration", placeholder: "Filter projects…", hideNew: false });
    if (!state.projectCatalogLoaded && state.projectCatalogLoading) {
      content.innerHTML = `<div class="workflow-empty">Loading projects…</div>`;
      return;
    }
    if (state.projectCatalogError) {
      content.innerHTML = `<div class="workflow-empty">Could not load projects: ${escapeHTML(state.projectCatalogError)} <button type="button" data-project-action="reload-list">Retry</button></div>`;
      return;
    }
    const q = state.projectSearchQuery.trim().toLowerCase();
    const entries = (state.projectCatalog || []).filter(entry => {
      if (!q) return true;
      const coordinator = entry.coordinator || "Built-in";
      const hay = [entry.name, entry.path, coordinator, entry.coordinator || "", entry.worktree, (entry.diagnostics || []).join(" ")].join(" ").toLowerCase();
      return hay.includes(q);
    });
    if (entries.length === 0) {
      content.innerHTML = `<div class="workflow-empty">${(state.projectCatalog || []).length === 0 ? "No projects yet. Create the first one." : "No projects match this search."}<div style="margin-top:10px;"><button type="button" class="primary" data-project-action="new-project">New Project</button></div></div>`;
      return;
    }
    const cards = entries.map(entry => {
      const valid = entry.valid !== false;
      const coordinator = entry.coordinator ? entry.coordinator : "Built-in";
      const allowlistCount = Array.isArray(entry.allowlist) ? entry.allowlist.length : 0;
      const activeRuns = Number.isFinite(Number(entry.active_runs)) ? Number(entry.active_runs) : 0;
      const diagnostics = (entry.diagnostics || []).length
        ? `<ul class="project-diagnostics">${entry.diagnostics.map(item => `<li>${escapeHTML(item)}</li>`).join("")}</ul>`
        : "";
      return `
        <article class="workflow-card project-card" tabindex="0" role="button" data-project-name="${escapeHTML(entry.name)}" aria-label="Open project ${escapeHTML(entry.name)}">
          <div class="workflow-card-head">
            <h2 class="workflow-name">${escapeHTML(entry.name)}</h2>
            <span class="badge ${valid ? "s-succeeded" : "s-failed"}">${valid ? "valid" : "invalid"}</span>
          </div>
          <div class="workflow-summary">${escapeHTML(entry.path || "")}</div>
          <div class="workflow-meta-row">
            <span class="chip">Worktree: ${escapeHTML(projectWorktreeLabel(entry.worktree))}</span>
            <span class="chip">Coordinator: ${escapeHTML(coordinator)}</span>
            <span class="chip">Allowlist: ${allowlistCount}</span>
            <span class="chip">Active runs: ${activeRuns}</span>
          </div>
          ${diagnostics}
        </article>
      `;
    }).join("");
    content.innerHTML = `<div class="project-list">${cards}</div>`;
  }

  export function renderProjectDetailLoading(name) {
    setProjectsPageHead({ title: `Project ${name}`, kicker: "Configuration", placeholder: "Filter projects…", hideNew: true });
    const content = document.getElementById("projects-content");
    if (content) content.innerHTML = `<div class="workflow-empty">Loading project…</div>`;
  }

  function renderProjectDetailError(name, message) {
    setProjectsPageHead({ title: `Project ${name}`, kicker: "Configuration", placeholder: "Filter projects…", hideNew: true });
    const content = document.getElementById("projects-content");
    if (!content) return;
    content.innerHTML = `<div class="workflow-empty"><div class="form-error">${escapeHTML(message)}</div><div style="margin-top:10px;"><button type="button" data-project-action="back-to-list">← Back to Projects</button></div></div>`;
  }

  function renderProjectDetailBody() {
    const editor = state.projectEditor;
    const content = document.getElementById("projects-content");
    if (!editor || !content) return;
    content.innerHTML = projectEditorHTML(editor);
    updateProjectValidationUI();
  }

  function renderProjectDetailPage() {
    const editor = state.projectEditor;
    if (!editor) return;
    setProjectsPageHead({ title: `Project ${editor.name}`, kicker: "Configuration", placeholder: "Filter projects…", hideNew: true });
    renderProjectDetailBody();
  }

  let projectCatalogRequest = 0;
  export async function loadProjectCatalog(force) {
    const request = ++projectCatalogRequest;
    state.projectCatalogLoading = true;
    state.projectCatalogError = "";
    if (force) state.projectCatalogLoaded = false;
    if (state.routeKind === "projects") renderProjectListPage();
    try {
      const data = await fetchJSON("/v1/projects");
      if (request !== projectCatalogRequest) return;
      state.projectCatalog = Array.isArray(data) ? data : [];
      state.projectCatalogLoaded = true;
      state.projectCatalogError = "";
    } catch (err) {
      if (request !== projectCatalogRequest) return;
      state.projectCatalogError = err && err.message ? err.message : "Failed to load projects";
    } finally {
      if (request === projectCatalogRequest) {
        state.projectCatalogLoading = false;
        if (state.routeKind === "projects") renderProjectListPage();
      }
    }
  }

  async function ensureProjectWorkflowsLoaded() {
    if (Array.isArray(state.workflows) && state.workflows.length > 0) return;
    try {
      const data = await fetchJSON("/v1/workflows");
      if (Array.isArray(data)) state.workflows = data;
    } catch (_) {}
  }

  let projectDetailRequest = 0;
  export async function loadProjectDetail(name) {
    const request = ++projectDetailRequest;
    if (state.pendingNewProject && state.pendingNewProject.name === name) {
      state.projectEditor = state.pendingNewProject;
      state.projectEditor.isNew = true;
      await ensureProjectWorkflowsLoaded();
      renderProjectDetailPage();
      return;
    }
    renderProjectDetailLoading(name);
    try {
      const res = await fetch(`/v1/projects/${encodeURIComponent(name)}`, { headers: { "Accept": "application/json" } });
      const data = await res.json().catch(() => ({}));
      if (request !== projectDetailRequest) return;
      if (state.routeKind !== "project-detail" || state.projectName !== name) return;
      if (!res.ok) {
        state.projectEditor = null;
        renderProjectDetailError(name, data.error || (res.status === 404 ? "Project not found." : `Failed to load project (${res.status})`));
        return;
      }
      await ensureProjectWorkflowsLoaded();
      if (request !== projectDetailRequest) return;
      state.projectEditor = makeProjectEditorFromData(data, false);
      renderProjectDetailPage();
    } catch (_) {
      if (request !== projectDetailRequest) return;
      state.projectEditor = null;
      renderProjectDetailError(name, "Network error loading project.");
    }
  }

  async function refreshProjectRevision(editor) {
    try {
      const res = await fetch(`/v1/projects/${encodeURIComponent(editor.name)}`, { headers: { "Accept": "application/json" } });
      if (!res.ok) return false;
      const data = await res.json().catch(() => ({}));
      if (!data.revision) return false;
      editor.revision = data.revision;
      editor.modified = data.modified || editor.modified;
      editor.diagnostics = Array.isArray(data.diagnostics) ? data.diagnostics.slice() : editor.diagnostics;
      editor.allowlist_details = Array.isArray(data.allowlist_details)
        ? data.allowlist_details.map(item => ({ name: (item && item.name) || "", description: (item && item.description) || "" }))
        : editor.allowlist_details;
      if (data.inherited_defaults) {
        editor.inherited_defaults = {
          setup_script: data.inherited_defaults.setup_script || "",
          step_script: data.inherited_defaults.step_script || "",
          teardown_script: data.inherited_defaults.teardown_script || "",
          coordinator: data.inherited_defaults.coordinator || "",
          worktree: data.inherited_defaults.worktree || "auto"
        };
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  export async function saveProjectEditor() {
    const editor = state.projectEditor;
    if (!editor || editor.saving) return;
    editor.saving = true;
    editor.saveError = "";
    renderProjectDetailBody();
    try {
      const payload = {
        path: editor.path || "",
        worktree: editor.worktree || "auto",
        coordinator: editor.coordinator || "",
        allowlist: Array.isArray(editor.allowlist) ? editor.allowlist.slice() : [],
        setup_script: editor.setup_script || "",
        step_script: editor.step_script || "",
        teardown_script: editor.teardown_script || ""
      };
      let url = `/v1/projects/${encodeURIComponent(editor.name)}`;
      let method = "PUT";
      if (editor.isNew) {
        url = "/v1/projects";
        method = "POST";
        payload.name = editor.name;
      } else {
        payload.revision = editor.revision || "";
      }
      const res = await fetch(url, {
        method,
        headers: { "Content-Type": "application/json", "Accept": "application/json" },
        body: JSON.stringify(payload)
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (res.status === 409 && !editor.isNew) {
          const refreshed = await refreshProjectRevision(editor);
          editor.saving = false;
          editor.serverErrors = [];
          editor.saveError = data.error || `Save failed (${res.status})`;
          if (refreshed) {
            editor.saveError += " — reloaded the latest revision; review and save again.";
          }
          renderProjectDetailBody();
          showToast(editor.saveError);
          return;
        }
        editor.saving = false;
        if (res.status === 400 && Array.isArray(data.fields)) {
          editor.serverErrors = data.fields.map(item => ({ field: item.field, message: item.message }));
          editor.saveError = "";
          renderProjectDetailBody();
          showToast(data.error || "Project validation failed");
        } else {
          editor.serverErrors = [];
          editor.saveError = data.error || `Save failed (${res.status})`;
          renderProjectDetailBody();
          showToast(editor.saveError);
        }
        return;
      }
      const wasNew = editor.isNew;
      state.projectEditor = makeProjectEditorFromData(data, false);
      state.pendingNewProject = null;
      state.projectCatalogLoaded = false;
      loadProjectCatalog(true);
      const targetHash = `#/projects/${encodeURIComponent(state.projectEditor.name)}`;
      if (wasNew && currentLocationHash() !== targetHash) {
        window.location.hash = targetHash;
      } else {
        renderProjectDetailPage();
      }
      showToast(`Project "${state.projectEditor.name}" saved — changes apply to new submissions only`);
    } catch (_) {
      editor.saving = false;
      editor.saveError = "Network error saving project";
      renderProjectDetailBody();
      showToast(editor.saveError);
    }
  }

  async function deleteCurrentProject() {
    const editor = state.projectEditor;
    if (!editor || editor.isNew) return;
    try {
      const res = await fetch(`/v1/projects/${encodeURIComponent(editor.name)}?revision=${encodeURIComponent(editor.revision || "")}`, { method: "DELETE" });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        if (res.status === 409) {
          const refreshed = await refreshProjectRevision(editor);
          editor.saveError = data.error || `Delete failed (${res.status})`;
          if (refreshed) editor.saveError += " — reloaded the latest revision; review and try again.";
        } else {
          editor.saveError = data.error || `Delete failed (${res.status})`;
        }
        renderProjectDetailBody();
        showToast(editor.saveError);
        return;
      }
      const name = editor.name;
      editor.dirty = false;
      state.projectEditor = null;
      state.projectCatalogLoaded = false;
      showToast(`Project "${name}" deleted`);
      window.location.hash = "#/projects";
    } catch (_) {
      editor.saveError = "Network error deleting project";
      renderProjectDetailBody();
      showToast(editor.saveError);
    }
  }

  function confirmDeleteCurrentProject() {
    const editor = state.projectEditor;
    if (!editor) return;
    if (editor.isNew) {
      openProjectConfirmModal("Discard Project", "Discard this unsaved project?", () => {
        editor.dirty = false;
        state.projectEditor = null;
        navigateHash("#/projects");
      }, "Discard");
      return;
    }
    const message = `Delete project "${editor.name}"? This removes only the config.yaml entry. Existing runs remain in the ledger.`;
    openProjectConfirmModal("Delete Project", message, deleteCurrentProject, "Delete");
  }

  function handleProjectFieldEdit(target) {
    const editor = state.projectEditor;
    if (!editor || !target) return;
    const field = target.dataset.projectField;
    if (field === "allowlist") {
      if (target.multiple) {
        editor.allowlist = Array.from(target.selectedOptions || target.options || []).filter(option => option.selected).map(option => option.value);
      } else {
        editor.allowlist = target.value ? [target.value] : [];
      }
    } else if (field && Object.prototype.hasOwnProperty.call(editor, field)) {
      editor[field] = target.value;
    }
    markProjectDirty();
    updateProjectValidationUI();
  }

  function handleProjectAction(action, btn) {
    if (action === "new-project") {
      openNewProjectModal();
      return;
    }
    if (action === "reload-list") {
      loadProjectCatalog(true);
      return;
    }
    if (action === "back-to-list") {
      navigateHash("#/projects");
      return;
    }
    const editor = state.projectEditor;
    if (!editor) return;
    if (action === "save") {
      saveProjectEditor();
      return;
    }
    if (action === "delete") {
      confirmDeleteCurrentProject();
    }
  }

  function openNewProjectModal() {
    openProjectNameModal({
      title: "New Project",
      initialValue: "",
      onSubmit: name => {
        state.pendingNewProject = makeProjectEditorFromData({
          name,
          path: "",
          worktree: "auto",
          coordinator: "",
          allowlist: [],
          setup_script: "",
          step_script: "",
          teardown_script: "",
          inherited_defaults: {},
          allowlist_details: [],
          valid: true,
          diagnostics: [],
          active_runs: 0,
          revision: "",
          modified: "",
          config_path: ""
        }, true);
        state.projectEditor = state.pendingNewProject;
        state.projectSearchQuery = "";
        window.location.hash = `#/projects/${encodeURIComponent(name)}`;
      }
    });
  }

  function openProjectNameModal(opts) {
    const modal = document.getElementById("project-name-modal");
    const titleEl = document.getElementById("project-name-modal-title");
    const input = document.getElementById("project-name-input");
    const errorEl = document.getElementById("project-name-error");
    if (!modal || !input) return;
    state.projectNameModalAction = opts && typeof opts.onSubmit === "function" ? opts.onSubmit : null;
    if (titleEl) titleEl.textContent = (opts && opts.title) || "Project";
    input.value = (opts && opts.initialValue) || "";
    if (errorEl) {
      errorEl.hidden = true;
      errorEl.textContent = "";
    }
    modal.hidden = false;
    if (typeof input.focus === "function") input.focus();
    if (typeof input.select === "function") input.select();
  }

  export function closeProjectNameModal() {
    const modal = document.getElementById("project-name-modal");
    if (modal) modal.hidden = true;
    state.projectNameModalAction = null;
  }

  function submitProjectNameModal() {
    const input = document.getElementById("project-name-input");
    const errorEl = document.getElementById("project-name-error");
    const raw = input ? input.value : "";
    const name = raw.trim();
    const showError = message => {
      if (!errorEl) return;
      errorEl.textContent = message;
      errorEl.hidden = false;
    };
    if (!name) {
      showError("Project name is required.");
      return;
    }
    if (raw !== name) {
      showError("Project name must not have leading or trailing spaces.");
      return;
    }
    if (name.includes("/")) {
      showError('Project name must not contain "/".');
      return;
    }
    if ((state.projectCatalog || []).some(entry => entry && entry.name === name)) {
      showError(`Project "${name}" already exists.`);
      return;
    }
    const action = state.projectNameModalAction;
    closeProjectNameModal();
    if (typeof action === "function") action(name);
  }

  export function openProjectConfirmModal(title, message, onConfirm, confirmLabel) {
    const modal = document.getElementById("project-confirm-modal");
    const titleEl = document.getElementById("project-confirm-title");
    const messageEl = document.getElementById("project-confirm-message");
    const confirmBtn = document.getElementById("project-confirm-confirm-btn");
    const cancelBtn = document.getElementById("project-confirm-cancel-btn");
    if (!modal) return;
    state.projectConfirmAction = typeof onConfirm === "function" ? onConfirm : null;
    if (titleEl) titleEl.textContent = title || "Confirm";
    if (messageEl) messageEl.textContent = message || "";
    if (confirmBtn) confirmBtn.textContent = confirmLabel || "YES";
    modal.hidden = false;
    if (cancelBtn && typeof cancelBtn.focus === "function") cancelBtn.focus();
  }

  export function closeProjectConfirmModal() {
    const modal = document.getElementById("project-confirm-modal");
    if (modal) modal.hidden = true;
    state.projectConfirmAction = null;
  }

  export function confirmProjectModal() {
    const action = state.projectConfirmAction;
    closeProjectConfirmModal();
    if (typeof action === "function") action();
  }

  const projectSearchInputEl = document.getElementById("project-search-input");
  if (projectSearchInputEl) {
    projectSearchInputEl.addEventListener("input", e => {
      state.projectSearchQuery = e.target.value;
      if (state.routeKind === "projects") renderProjectListPage();
    });
  }
  const newProjectBtnEl = document.getElementById("new-project-btn");
  if (newProjectBtnEl) {
    newProjectBtnEl.addEventListener("click", openNewProjectModal);
  }
  const projectsMenuBtnEl = document.getElementById("projects-btn");
  if (projectsMenuBtnEl) {
    projectsMenuBtnEl.addEventListener("click", () => {
      closeSettingsMenu({ returnFocus: false });
      navigateHash("#/projects");
    });
  }
  const projectsViewEl = document.getElementById("projects-view");
  if (projectsViewEl) {
    projectsViewEl.addEventListener("click", e => {
      if (!e.target || typeof e.target.closest !== "function") return;
      const actionBtn = e.target.closest("[data-project-action]");
      if (actionBtn) {
        e.preventDefault();
        handleProjectAction(actionBtn.dataset.projectAction, actionBtn);
        return;
      }
      const card = e.target.closest("[data-project-name]");
      if (card) {
        navigateHash(`#/projects/${encodeURIComponent(card.dataset.projectName)}`);
      }
    });
    projectsViewEl.addEventListener("input", e => {
      if (!e.target || typeof e.target.closest !== "function") return;
      const target = e.target.closest("[data-project-field]");
      if (!target) return;
      if (target.tagName === "SELECT" || target.type === "checkbox" || target.type === "radio") return;
      handleProjectFieldEdit(target);
    });
    projectsViewEl.addEventListener("change", e => {
      if (!e.target || typeof e.target.closest !== "function") return;
      const target = e.target.closest("[data-project-field]");
      if (!target) return;
      if (target.tagName === "SELECT" || target.multiple || target.type === "checkbox" || target.type === "radio") {
        handleProjectFieldEdit(target);
      }
    });
    projectsViewEl.addEventListener("keydown", e => {
      if ((e.key === "Enter" || e.key === " ") && e.target && typeof e.target.matches === "function" && e.target.matches("[data-project-name]")) {
        e.preventDefault();
        navigateHash(`#/projects/${encodeURIComponent(e.target.dataset.projectName)}`);
      }
    });
  }
  const projectNameFormEl = document.getElementById("project-name-form");
  if (projectNameFormEl) {
    projectNameFormEl.addEventListener("submit", e => {
      e.preventDefault();
      submitProjectNameModal();
    });
  }
  for (const id of ["project-name-modal-close-btn", "project-name-cancel-btn"]) {
    const el = document.getElementById(id);
    if (el) el.addEventListener("click", closeProjectNameModal);
  }
  const projectNameModalEl = document.getElementById("project-name-modal");
  if (projectNameModalEl) {
    projectNameModalEl.addEventListener("click", e => {
      if (e.target === projectNameModalEl) closeProjectNameModal();
    });
  }
  for (const id of ["project-confirm-close-btn", "project-confirm-cancel-btn"]) {
    const el = document.getElementById(id);
    if (el) el.addEventListener("click", closeProjectConfirmModal);
  }
  const projectConfirmConfirmBtn = document.getElementById("project-confirm-confirm-btn");
  if (projectConfirmConfirmBtn) projectConfirmConfirmBtn.addEventListener("click", confirmProjectModal);
  const projectConfirmModalEl = document.getElementById("project-confirm-modal");
  if (projectConfirmModalEl) {
    projectConfirmModalEl.addEventListener("click", e => {
      if (e.target === projectConfirmModalEl) closeProjectConfirmModal();
    });
  }

  window.addEventListener("hashchange", handleHashChange);
  window.addEventListener("beforeunload", e => {
    if (workflowHasUnsavedChanges() || projectHasUnsavedChanges()) {
      e.preventDefault();
      e.returnValue = "";
      return "";
    }
    return undefined;
  });
