import { autoGrowComposer } from "./composers.js";
import { fetchJSON } from "./events.js";
import { escapeHTML, formatTimestamp } from "./format.js";
import { closeSettingsMenu } from "./header.js";
import { renderComposerMarkdownHTML } from "./markdown.js";
import { navigateHash } from "./router.js";
import { state } from "./state.js";
import { showToast } from "./toast.js";


  const WORKFLOW_NAME_PATTERN = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;
  const WORKFLOW_THINKING_LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh", "max"];
  const CLAUDE_THINKING_LEVELS = ["low", "medium", "high", "xhigh", "max"];

  export function workflowHasUnsavedChanges() {
    return Boolean(state.workflowEditor && state.workflowEditor.dirty);
  }

  function markWorkflowDirty() {
    const editor = state.workflowEditor;
    if (!editor) return;
    editor.dirty = true;
    editor.serverErrors = [];
  }

  function workflowHarnessParamsText(params) {
    return Array.isArray(params) ? params.join("\n") : "";
  }

  function workflowHarnessParamsFromText(text) {
    const lines = String(text || "").split("\n").map(line => line.trim()).filter(line => line !== "");
    return lines.length ? lines : null;
  }

  function cloneWorkflowStep(step) {
    const src = step || {};
    const type = src.type || "agent";
    const isParallel = type === "parallel";
    const rawMax = src.max_attempts;
    let maxAttempts = 1;
    if (isParallel) maxAttempts = 0;
    else if (rawMax !== undefined && rawMax !== null && rawMax !== "" && Number.isFinite(Number(rawMax)) && Number(rawMax) > 0) {
      maxAttempts = Number(rawMax);
    }
    return {
      id: src.id || "",
      type,
      harness: src.harness || "",
      // Edited as text in the agent panel; an unedited [] is preserved as loaded.
      harness_params: Array.isArray(src.harness_params) ? src.harness_params.slice() : null,
      model: src.model || "",
      thinking: src.thinking || "",
      prompt: src.prompt || "",
      prompt_file: src.prompt_file || "",
      title: src.title || "",
      message: src.message || "",
      run: src.run || "",
      max_attempts: maxAttempts,
      steps: isParallel && Array.isArray(src.steps) ? src.steps.map(cloneWorkflowStep) : []
    };
  }

  function cloneWorkflowSteps(steps) {
    return Array.isArray(steps) ? steps.map(cloneWorkflowStep) : [];
  }

  function makeWorkflowEditorFromData(data, isNew) {
    const steps = cloneWorkflowSteps(data && data.steps);
    return {
      name: (data && data.name) || "",
      isNew: Boolean(isNew),
      description: (data && data.description) || "",
      steps,
      revision: (data && data.revision) || "",
      modified: (data && data.modified) || "",
      path: (data && data.path) || "",
      valid: !(data && data.valid === false),
      diagnostics: Array.isArray(data && data.diagnostics) ? data.diagnostics.slice() : [],
      allowing_projects: Array.isArray(data && data.allowing_projects) ? data.allowing_projects.slice() : [],
      step_summary: (data && data.step_summary) || "",
      selectedStepPath: steps.length ? "0" : null,
      serverErrors: [],
      saveError: "",
      saving: false,
      dirty: false
    };
  }

  function stepBarePath(path) {
    const segs = String(path || "").split(".");
    if (segs.length === 1) return `steps[${segs[0]}]`;
    return `steps[${segs[0]}].steps[${segs[1]}]`;
  }

  function stepFieldPath(path, field) {
    return `${stepBarePath(path)}.${field}`;
  }

  function workflowPathFromField(field) {
    const m = /^steps\[(\d+)\](?:\.steps\[(\d+)\])?/.exec(String(field || ""));
    if (!m) return null;
    return m[2] !== undefined ? `${m[1]}.${m[2]}` : m[1];
  }

  function collectStepIDs(steps, set) {
    (steps || []).forEach(step => {
      if (step && step.id) set.add(step.id);
      collectStepIDs(step && step.steps, set);
    });
  }

  function newWorkflowStep(existingSteps, type, idBase) {
    const used = new Set();
    collectStepIDs(existingSteps, used);
    const base = idBase || "step";
    let id = base;
    let n = 2;
    while (used.has(id)) {
      id = `${base}-${n++}`;
    }
    const stepType = type || "agent";
    return {
      id,
      type: stepType,
      harness: "",
      harness_params: null,
      model: "",
      thinking: "",
      prompt: "",
      prompt_file: "",
      title: "",
      message: "",
      run: "",
      max_attempts: stepType === "parallel" ? 0 : 1,
      steps: []
    };
  }

  function duplicateWorkflowStep(step, usedIDs) {
    const copy = cloneWorkflowStep(step);
    const base = `${(step && step.id) || "step"}-copy`;
    let id = base;
    let n = 2;
    while (usedIDs.has(id)) {
      id = `${base}-${n++}`;
    }
    usedIDs.add(id);
    copy.id = id;
    if (copy.type === "parallel") {
      copy.steps = (copy.steps || []).map(child => duplicateWorkflowStep(child, usedIDs));
    }
    return copy;
  }

  function normalizeWorkflowStepForType(step, isChild) {
    if (step.type === "parallel") {
      if (isChild) step.type = "agent";
      else {
        step.prompt = "";
        step.prompt_file = "";
        step.run = "";
        step.title = "";
        step.message = "";
        step.harness = "";
        step.harness_params = null;
        step.model = "";
        step.thinking = "";
        step.max_attempts = 0;
        if (!Array.isArray(step.steps)) step.steps = [];
        return;
      }
    }
    step.steps = [];
    if (!(Number(step.max_attempts) > 0)) step.max_attempts = 1;
    if (step.type === "agent") {
      step.run = "";
      step.title = "";
      step.message = "";
    } else if (step.type === "command") {
      step.prompt = "";
      step.prompt_file = "";
      step.harness = "";
      step.harness_params = null;
      step.model = "";
      step.thinking = "";
      step.title = "";
      step.message = "";
    } else if (step.type === "approval") {
      step.prompt = "";
      step.prompt_file = "";
      step.harness = "";
      step.harness_params = null;
      step.model = "";
      step.thinking = "";
      step.run = "";
    }
  }

  function getStepAtPath(steps, path) {
    if (!path) return null;
    const parts = String(path).split(".");
    const list = Array.isArray(steps) ? steps : [];
    if (parts.length === 1) {
      const index = Number(parts[0]);
      if (!Number.isInteger(index) || index < 0 || index >= list.length) return null;
      return { step: list[index], parent: list, index, isChild: false };
    }
    if (parts.length === 2) {
      const groupIndex = Number(parts[0]);
      const childIndex = Number(parts[1]);
      const group = list[groupIndex];
      if (!group || !Array.isArray(group.steps)) return null;
      if (!Number.isInteger(groupIndex) || !Number.isInteger(childIndex) || groupIndex < 0 || groupIndex >= list.length || childIndex < 0 || childIndex >= group.steps.length) return null;
      return { step: group.steps[childIndex], parent: group.steps, index: childIndex, isChild: true };
    }
    return null;
  }

  function validateWorkflowDraft(editor) {
    const fields = [];
    const add = (field, message) => fields.push({ field, message });
    const allowing = editor.allowing_projects || [];
    if ((!editor.description || !editor.description.trim()) && allowing.length > 0) {
      add("description", `required while project(s) ${allowing.join(", ")} allowlist this workflow`);
    }
    const steps = Array.isArray(editor.steps) ? editor.steps : [];
    if (steps.length === 0) {
      add("steps", "workflow must contain at least one step");
      return fields;
    }
    const seen = new Set();
    const previous = new Set();
    const validateTemplate = (text, field, prefix) => {
      const src = String(text || "");
      const pattern = /\{\{\s*([^{}]+?)\s*\}\}/g;
      const rest = src.replace(pattern, "");
      if (rest.includes("{{") || rest.includes("}}")) {
        add(field, prefix + "malformed template variable");
        return;
      }
      let match;
      pattern.lastIndex = 0;
      while ((match = pattern.exec(src)) !== null) {
        const variable = match[1].trim();
        if (variable === "task.input" || variable === "project.name") continue;
        if (variable.startsWith("steps.") && variable.endsWith(".summary")) {
          const stepID = variable.slice("steps.".length, -".summary".length);
          if (previous.has(stepID)) continue;
          add(field, prefix + `variable "${variable}" must reference a previous step`);
          return;
        }
        add(field, prefix + `unknown template variable "${variable}"`);
        return;
      }
    };
    const validateStep = (step, path, prefix) => {
      const base = stepBarePath(path);
      const field = leaf => stepFieldPath(path, leaf);
      const ownPrefix = prefix + `step "${step.id || ""}": `;
      if (step.id) {
        if (seen.has(step.id)) add(field("id"), ownPrefix + "duplicate id");
        seen.add(step.id);
      }
      const maxAttempts = Number(step.max_attempts);
      if (!Number.isFinite(maxAttempts) || maxAttempts < 1) {
        const got = step.max_attempts === "" ? 0 : step.max_attempts;
        add(field("max_attempts"), ownPrefix + `max_attempts must be at least 1, got ${got}`);
      }
      if (step.type !== "parallel" && Array.isArray(step.steps) && step.steps.length > 0) {
        add(field("steps"), ownPrefix + "only parallel groups declare steps");
      }
      const type = step.type || "";
      if (type === "agent") {
        const hasPrompt = String(step.prompt || "") !== "";
        const hasFile = String(step.prompt_file || "") !== "";
        if (hasPrompt === hasFile) add(field("prompt"), ownPrefix + "exactly one of prompt or prompt_file is required");
        if (/^\//.test(step.prompt_file || "") || /^[A-Za-z]:[\\/]/.test(step.prompt_file || "")) add(field("prompt_file"), ownPrefix + "prompt_file must be relative to the workflow file");
        if (step.harness && step.harness !== "pi" && step.harness !== "claude") add(field("harness"), ownPrefix + `unsupported harness "${step.harness}"`);
        if (step.thinking && !WORKFLOW_THINKING_LEVELS.includes(step.thinking)) add(field("thinking"), ownPrefix + `unsupported thinking level "${step.thinking}" (harness pi accepts off, minimal, low, medium, high, xhigh, max)`);
        else if (step.harness === "claude" && step.thinking && !CLAUDE_THINKING_LEVELS.includes(step.thinking)) add(field("thinking"), ownPrefix + `unsupported thinking level "${step.thinking}" (harness claude accepts low, medium, high, xhigh, max)`);
        validateTemplate(step.prompt, field("prompt"), ownPrefix);
      } else if (type === "approval") {
        if (String(step.title || "") === "") add(field("title"), ownPrefix + "approval title is required");
        if (step.harness || step.model || step.thinking || step.prompt || step.prompt_file) add(base, ownPrefix + "harness, model, thinking, and prompts are only valid for agent steps");
        validateTemplate(step.message, field("message"), ownPrefix);
      } else if (type === "command") {
        if (String(step.run || "") === "") add(field("run"), ownPrefix + "command run value is required");
        if (step.harness || step.model || step.thinking || step.prompt || step.prompt_file) add(base, ownPrefix + "harness, model, thinking, and prompts are only valid for agent steps");
        validateTemplate(step.run, field("run"), ownPrefix);
      } else {
        add(field("type"), ownPrefix + `unsupported type "${type}"`);
      }
    };
    steps.forEach((step, index) => {
      const path = String(index);
      const base = stepBarePath(path);
      if (!step.id) add(stepFieldPath(path, "id"), `step ${index + 1}: id is required`);
      if (step.type !== "parallel") {
        validateStep(step, path, "");
        if (step.id) previous.add(step.id);
        return;
      }
      const ownPrefix = `step "${step.id || ""}": `;
      if (step.id) {
        if (seen.has(step.id)) add(stepFieldPath(path, "id"), ownPrefix + "duplicate id");
        seen.add(step.id);
      }
      if (step.harness || step.model || step.thinking || step.prompt || step.prompt_file || step.title || step.message || step.run) {
        add(base, ownPrefix + "a parallel group only declares id, type, and steps");
      }
      if (Number(step.max_attempts) > 0) add(stepFieldPath(path, "max_attempts"), ownPrefix + "max_attempts belongs on the group's children, not on the group");
      const children = Array.isArray(step.steps) ? step.steps : [];
      if (children.length < 2) add(stepFieldPath(path, "steps"), ownPrefix + "a parallel group needs at least two steps");
      children.forEach((child, childIndex) => {
        const childPath = `${path}.${childIndex}`;
        if (!child.id) add(stepFieldPath(childPath, "id"), ownPrefix + `child ${childIndex + 1}: id is required`);
        if (child.type !== "agent" && child.type !== "command") {
          add(stepFieldPath(childPath, "type"), ownPrefix + `child "${child.id || ""}": a parallel group only holds agent and command steps, got "${child.type || ""}"`);
          return;
        }
        validateStep(child, childPath, ownPrefix);
      });
      children.forEach(child => {
        if (child.id) previous.add(child.id);
      });
    });
    return fields;
  }

  function collectWorkflowErrors(editor) {
    const errors = validateWorkflowDraft(editor);
    (editor.serverErrors || []).forEach(serverError => {
      if (!errors.some(existing => existing.field === serverError.field && existing.message === serverError.message)) {
        errors.push({ field: serverError.field, message: serverError.message });
      }
    });
    return errors;
  }

  function updateWorkflowValidationUI() {
    const editor = state.workflowEditor;
    if (!editor) return;
    const errors = collectWorkflowErrors(editor);
    const byField = new Map();
    errors.forEach(err => {
      if (!byField.has(err.field)) byField.set(err.field, []);
      byField.get(err.field).push(err.message);
    });
    const content = document.getElementById("workflows-content");
    if (content && typeof content.querySelectorAll === "function") {
      content.querySelectorAll("[data-error-field]").forEach(el => {
        const messages = byField.get(el.dataset.errorField);
        if (messages && messages.length) {
          el.textContent = messages.join(" • ");
          el.hidden = false;
        } else {
          el.textContent = "";
          el.hidden = true;
        }
      });
    }
    const summary = document.getElementById("workflow-validation-summary");
    if (!summary) return;
    if (errors.length === 0) {
      summary.innerHTML = `<div class="workflow-validation-ok">No validation issues.</div>`;
      return;
    }
    summary.innerHTML = `<div class="workflow-validation-title">${errors.length} validation issue${errors.length === 1 ? "" : "s"}</div>` +
      `<ul class="workflow-validation-list">` +
      errors.map(err => {
        const path = workflowPathFromField(err.field);
        const fieldHTML = path
          ? `<button type="button" class="workflow-validation-jump" data-workflow-error-path="${escapeHTML(path)}">${escapeHTML(err.field)}</button>`
          : `<span class="workflow-validation-field">${escapeHTML(err.field)}</span>`;
        return `<li>${fieldHTML}: ${escapeHTML(err.message)}</li>`;
      }).join("") +
      `</ul>`;
  }

  function workflowStepSearchText(step) {
    if (!step) return "";
    const parts = [step.id, step.type, step.harness, step.model, step.thinking, step.prompt, step.prompt_file, step.title, step.message, step.run];
    (step.steps || []).forEach(child => parts.push(workflowStepSearchText(child)));
    return parts.filter(Boolean).join(" ").toLowerCase();
  }

  function workflowStepSummaryText(step) {
    const type = (step && step.type) || "agent";
    if (type === "parallel") {
      const count = (step.steps || []).length;
      return `${count} child step${count === 1 ? "" : "s"}`;
    }
    if (type === "agent") {
      if (step.prompt_file) return `prompt_file: ${step.prompt_file}`;
      const prompt = String(step.prompt || "").trim();
      if (prompt) {
        const line = prompt.split(/\r?\n/).find(l => l.trim()) || prompt;
        return line.length > 84 ? line.slice(0, 81) + "…" : line;
      }
      return "No prompt yet";
    }
    if (type === "command") return step.run ? `run: ${step.run}` : "No command yet";
    if (type === "approval") return step.title ? `title: ${step.title}` : "No title yet";
    return "";
  }

  function workflowFieldErrorHTML(field) {
    return `<div class="workflow-field-error" data-error-field="${escapeHTML(field)}" hidden></div>`;
  }

  function workflowStepCardHTML(step, path, selectedPath, isChild, index, siblingCount) {
    const type = (step && step.type) || "agent";
    const selected = selectedPath === path;
    const id = step.id || "(unnamed)";
    const isParallel = type === "parallel";
    const upDisabled = index <= 0 ? " disabled" : "";
    const downDisabled = index >= siblingCount - 1 ? " disabled" : "";
    const actions = `
      <div class="wf-step-actions">
        <button type="button" class="ghost" data-workflow-action="move-up" data-path="${escapeHTML(path)}" title="Move up" aria-label="Move step up"${upDisabled}>↑</button>
        <button type="button" class="ghost" data-workflow-action="move-down" data-path="${escapeHTML(path)}" title="Move down" aria-label="Move step down"${downDisabled}>↓</button>
        <button type="button" class="ghost" data-workflow-action="insert-after" data-path="${escapeHTML(path)}" title="Insert a step below">+ Insert</button>
        <button type="button" class="ghost" data-workflow-action="duplicate-step" data-path="${escapeHTML(path)}" title="Duplicate step">Duplicate</button>
        <button type="button" class="ghost danger" data-workflow-action="delete-step" data-path="${escapeHTML(path)}" title="Delete step">Delete</button>
        ${!isChild && isParallel ? `<button type="button" class="ghost" data-workflow-action="add-child" data-path="${escapeHTML(path)}" title="Add a parallel child step">+ Child</button>` : ""}
      </div>
    `;
    const main = `
      <div class="wf-step-main" data-select-step-path="${escapeHTML(path)}">
        <span class="wf-step-index">${isChild ? "↳" : `#${index + 1}`}</span>
        <div class="wf-step-body">
          <div class="wf-step-title-row">
            <span class="wf-step-id">${escapeHTML(id)}</span>
            <span class="chip">${escapeHTML(type)}</span>
          </div>
          <div class="wf-step-summary">${escapeHTML(workflowStepSummaryText(step))}</div>
        </div>
      </div>
    `;
    if (!isParallel) {
      return `<div class="wf-step-card${selected ? " selected" : ""}${isChild ? " wf-child-card" : ""}" data-step-path="${escapeHTML(path)}">${main}${actions}</div>`;
    }
    const children = Array.isArray(step.steps) ? step.steps : [];
    const childCards = children.length
      ? children.map((child, childIndex) => workflowStepCardHTML(child, `${path}.${childIndex}`, selectedPath, true, childIndex, children.length)).join("")
      : `<div class="workflow-empty small">No children yet. Add at least two agent or command steps.</div>`;
    return `<div class="wf-step-card wf-group-card${selected ? " selected" : ""}" data-step-path="${escapeHTML(path)}">${main}${actions}<div class="wf-parallel-children">${childCards}</div></div>`;
  }

  function workflowPipelineHTML(editor) {
    const steps = Array.isArray(editor.steps) ? editor.steps : [];
    const q = state.workflowSearchQuery.trim().toLowerCase();
    const cards = [];
    steps.forEach((step, index) => {
      if (q && !workflowStepSearchText(step).includes(q)) return;
      cards.push(workflowStepCardHTML(step, String(index), editor.selectedStepPath, false, index, steps.length));
    });
    if (cards.length === 0) {
      return steps.length === 0
        ? `<div class="workflow-empty">No steps yet. Add the first step to build this workflow.</div>`
        : `<div class="workflow-empty">No steps match this search.</div>`;
    }
    return `<div class="workflow-pipeline">${cards.join("")}</div>`;
  }

  function workflowTypeOptionsHTML(current, isChild) {
    const types = isChild ? ["agent", "command"] : ["agent", "command", "approval", "parallel"];
    return types.map(type => `<option value="${type}"${type === current ? " selected" : ""}>${type}</option>`).join("");
  }

  function workflowStepPanelHTML(editor) {
    const found = getStepAtPath(editor.steps, editor.selectedStepPath);
    if (!found) {
      return `<div class="wf-panel-title">Step editor</div><div class="wf-panel-empty">Select a step to edit its fields.</div>`;
    }
    const step = found.step;
    const path = editor.selectedStepPath;
    const type = step.type || "agent";
    const isParallel = type === "parallel";
    const field = leaf => stepFieldPath(path, leaf);
    const idField = `
      <div class="workflow-field">
        <label for="wf-step-id">ID</label>
        <input id="wf-step-id" type="text" data-workflow-field="id" value="${escapeHTML(step.id || "")}" autocomplete="off">
        ${workflowFieldErrorHTML(field("id"))}
      </div>
    `;
    const typeField = `
      <div class="workflow-field">
        <label for="wf-step-type">Type</label>
        <select id="wf-step-type" data-workflow-field="type">${workflowTypeOptionsHTML(type, found.isChild)}</select>
        ${workflowFieldErrorHTML(field("type"))}
      </div>
    `;
    const maxAttemptsField = isParallel ? "" : `
      <div class="workflow-field">
        <label for="wf-step-max-attempts">Max attempts</label>
        <input id="wf-step-max-attempts" type="number" min="1" step="1" data-workflow-field="max_attempts" value="${escapeHTML(step.max_attempts)}">
        ${workflowFieldErrorHTML(field("max_attempts"))}
      </div>
    `;
    let fieldsHTML = "";
    if (type === "agent") {
      const mode = (step.prompt_file && !step.prompt) ? "file" : "inline";
      const promptModeField = `
        <div class="workflow-field">
          <label for="wf-step-prompt-mode">Prompt source</label>
          <select id="wf-step-prompt-mode" data-workflow-field="prompt_mode">
            <option value="inline"${mode === "inline" ? " selected" : ""}>Inline prompt</option>
            <option value="file"${mode === "file" ? " selected" : ""}>Prompt file</option>
          </select>
        </div>
      `;
      const promptField = mode === "file"
        ? `<div class="workflow-field">
            <label for="wf-step-prompt-file">Prompt file (relative path)</label>
            <input id="wf-step-prompt-file" type="text" data-workflow-field="prompt_file" value="${escapeHTML(step.prompt_file || "")}" placeholder="prompts/review.md" autocomplete="off">
            ${workflowFieldErrorHTML(field("prompt_file"))}
          </div>`
        : `<div class="workflow-field">
            <label for="wf-step-prompt">Inline prompt</label>
            <div class="composer-wrap">
              <div id="workflow-step-prompt-highlight" class="composer-highlight workflow-prompt-highlight" aria-hidden="true">${renderComposerMarkdownHTML(step.prompt || "")}</div>
              <textarea id="wf-step-prompt" class="composer-input workflow-prompt-input" data-workflow-field="prompt" rows="4" placeholder="Write the step prompt…">${escapeHTML(step.prompt || "")}</textarea>
            </div>
            ${workflowFieldErrorHTML(field("prompt"))}
          </div>`;
      const thinkingOptions = [""].concat(WORKFLOW_THINKING_LEVELS).map(level => `<option value="${level}"${level === (step.thinking || "") ? " selected" : ""}>${level || "default"}</option>`).join("");
      fieldsHTML = `
        ${promptModeField}
        ${promptField}
        <div class="workflow-field">
          <label for="wf-step-model">Model</label>
          <input id="wf-step-model" type="text" data-workflow-field="model" value="${escapeHTML(step.model || "")}" placeholder="OpenCode Go (default)" autocomplete="off">
          ${workflowFieldErrorHTML(field("model"))}
        </div>
        <div class="workflow-field">
          <label for="wf-step-thinking">Thinking</label>
          <select id="wf-step-thinking" data-workflow-field="thinking">${thinkingOptions}</select>
          ${workflowFieldErrorHTML(field("thinking"))}
        </div>
        <div class="workflow-field">
          <label for="wf-step-harness-params">Harness params</label>
          <textarea id="wf-step-harness-params" data-workflow-field="harness_params" rows="3" placeholder="--flag&#10;value" autocomplete="off" spellcheck="false">${escapeHTML(workflowHarnessParamsText(step.harness_params))}</textarea>
          <div class="hint">One launch argument per line, added after Lassie's own flags. Empty inherits defaults.harness_params unless the step sets its own harness.</div>
          ${workflowFieldErrorHTML(field("harness_params"))}
        </div>
        ${maxAttemptsField}
      `;
    } else if (type === "command") {
      fieldsHTML = `
        <div class="workflow-field">
          <label for="wf-step-run">Run</label>
          <textarea id="wf-step-run" data-workflow-field="run" rows="3" placeholder="make test">${escapeHTML(step.run || "")}</textarea>
          ${workflowFieldErrorHTML(field("run"))}
        </div>
        ${maxAttemptsField}
      `;
    } else if (type === "approval") {
      fieldsHTML = `
        <div class="workflow-field">
          <label for="wf-step-title">Title</label>
          <input id="wf-step-title" type="text" data-workflow-field="title" value="${escapeHTML(step.title || "")}" autocomplete="off">
          ${workflowFieldErrorHTML(field("title"))}
        </div>
        <div class="workflow-field">
          <label for="wf-step-message">Message</label>
          <textarea id="wf-step-message" data-workflow-field="message" rows="3" placeholder="Approve this plan?">${escapeHTML(step.message || "")}</textarea>
          ${workflowFieldErrorHTML(field("message"))}
        </div>
        ${maxAttemptsField}
      `;
    } else {
      fieldsHTML = `<div class="hint">Parallel groups only declare an id and child steps. Edit the children in the pipeline; they may only be agent or command steps.</div>`;
    }
    return `
      <div class="wf-panel-title"><span>Step editor</span><span class="chip">${escapeHTML(type)}</span></div>
      <div class="workflow-field-error" data-error-field="${escapeHTML(stepBarePath(path))}" hidden></div>
      ${idField}
      ${typeField}
      ${fieldsHTML}
    `;
  }

  function workflowEditorHTML(editor) {
    const allowing = (editor.allowing_projects || []).length ? editor.allowing_projects.join(", ") : "None";
    const diagnostics = (editor.diagnostics || []).map(item => `<li>${escapeHTML(item)}</li>`).join("");
    const diagnosticsHTML = diagnostics ? `<ul class="workflow-diagnostics">${diagnostics}</ul>` : "";
    const saveErrorHTML = editor.saveError ? `<div class="form-error workflow-save-error">${escapeHTML(editor.saveError)}</div>` : "";
    const meta = [
      `Revision: ${escapeHTML(editor.revision ? editor.revision.slice(0, 12) + (editor.revision.length > 12 ? "…" : "") : "not saved")}`,
      editor.modified ? `Modified: ${escapeHTML(formatTimestamp(editor.modified))}` : "",
      `Allowing projects: ${escapeHTML(allowing)}`,
      editor.path ? `Path: ${escapeHTML(editor.path)}` : ""
    ].filter(Boolean).join(" · ");
    const deleteButton = editor.isNew ? "" : `<button type="button" class="danger" data-workflow-action="delete">Delete</button>`;
    return `
      <div id="workflow-editor" class="workflow-editor">
        <div class="workflow-detail-head">
          <div class="workflow-detail-title">
            <button type="button" class="ghost" data-workflow-action="back-to-list">← Workflows</button>
            <span class="workflow-name">${escapeHTML(editor.name)}</span>
            ${editor.isNew ? `<span class="chip slug">new</span>` : `<span class="chip">${editor.valid ? "valid" : "invalid"}</span>`}
          </div>
          <div class="workflow-detail-actions">
            <span class="wf-apply-note">Changes apply to new runs only.</span>
            <button type="button" data-workflow-action="duplicate-workflow">Duplicate as new</button>
            ${deleteButton}
            <button type="button" class="primary" data-workflow-action="save"${editor.saving ? " disabled" : ""}>${editor.saving ? "Saving…" : "Save"}</button>
          </div>
        </div>
        ${saveErrorHTML}
        ${diagnosticsHTML}
        <div class="workflow-field">
          <label for="workflow-description-input">Description</label>
          <textarea id="workflow-description-input" data-workflow-field="description" rows="2" placeholder="What this workflow is for…">${escapeHTML(editor.description || "")}</textarea>
          ${workflowFieldErrorHTML("description")}
        </div>
        <div class="workflow-detail-meta">${meta}</div>
        <div id="workflow-validation-summary" class="workflow-validation-summary"></div>
        <div class="workflow-editor-grid">
          <div class="wf-pipeline-panel">
            <div class="section-title">
              <span>Step pipeline <span class="chip">${editor.steps.length} step${editor.steps.length === 1 ? "" : "s"}</span></span>
              <button type="button" data-workflow-action="add-step">+ Add step</button>
            </div>
            <div id="workflow-pipeline">${workflowPipelineHTML(editor)}</div>
          </div>
          <aside class="workflow-step-panel" id="workflow-step-panel">${workflowStepPanelHTML(editor)}</aside>
        </div>
      </div>
    `;
  }

  function renderWorkflowPipeline() {
    const editor = state.workflowEditor;
    const pipeline = document.getElementById("workflow-pipeline");
    if (!editor || !pipeline) return;
    pipeline.innerHTML = workflowPipelineHTML(editor);
  }

  function syncWorkflowPromptComposer() {
    const ta = document.getElementById("wf-step-prompt");
    const highlight = document.getElementById("workflow-step-prompt-highlight");
    if (!ta || !highlight) return;
    highlight.innerHTML = renderComposerMarkdownHTML(ta.value || "");
    autoGrowComposer(ta, highlight, true);
  }

  function renderWorkflowDetailBody() {
    const editor = state.workflowEditor;
    const content = document.getElementById("workflows-content");
    if (!editor || !content) return;
    content.innerHTML = workflowEditorHTML(editor);
    syncWorkflowPromptComposer();
    updateWorkflowValidationUI();
  }

  function setWorkflowsPageHead(opts) {
    const titleEl = document.getElementById("workflows-page-title");
    const kickerEl = document.getElementById("workflows-page-kicker");
    const searchEl = document.getElementById("workflow-search-input");
    const newBtn = document.getElementById("new-workflow-btn");
    if (titleEl) titleEl.textContent = opts.title || "Workflows";
    if (kickerEl) kickerEl.textContent = opts.kicker || "Catalog";
    if (searchEl) {
      searchEl.placeholder = opts.placeholder || "Filter workflows…";
      if (document.activeElement !== searchEl && searchEl.value !== state.workflowSearchQuery) {
        searchEl.value = state.workflowSearchQuery;
      }
    }
    if (newBtn) newBtn.hidden = Boolean(opts.hideNew);
  }

  export function renderWorkflowListPage() {
    const content = document.getElementById("workflows-content");
    if (!content) return;
    setWorkflowsPageHead({ title: "Workflows", kicker: "Catalog", placeholder: "Filter workflows…", hideNew: false });
    if (!state.workflowCatalogLoaded && state.workflowCatalogLoading) {
      content.innerHTML = `<div class="workflow-empty">Loading workflows…</div>`;
      return;
    }
    if (state.workflowCatalogError) {
      content.innerHTML = `<div class="workflow-empty">Could not load workflows: ${escapeHTML(state.workflowCatalogError)} <button type="button" data-workflow-action="reload-list">Retry</button></div>`;
      return;
    }
    const q = state.workflowSearchQuery.trim().toLowerCase();
    const entries = (state.workflowCatalog || []).filter(entry => {
      if (!q) return true;
      const hay = [entry.name, entry.description, entry.step_summary, (entry.allowing_projects || []).join(" "), (entry.diagnostics || []).join(" ")].join(" ").toLowerCase();
      return hay.includes(q);
    });
    if (entries.length === 0) {
      content.innerHTML = `<div class="workflow-empty">${(state.workflowCatalog || []).length === 0 ? "No workflows yet. Create the first one." : "No workflows match this search."}<div style="margin-top:10px;"><button type="button" class="primary" data-workflow-action="new-workflow">New Workflow</button></div></div>`;
      return;
    }
    const cards = entries.map(entry => {
      const valid = entry.valid !== false;
      const allowing = (entry.allowing_projects || []).length ? entry.allowing_projects.join(", ") : "None";
      const diagnostics = (entry.diagnostics || []).length
        ? `<ul class="workflow-diagnostics">${entry.diagnostics.map(item => `<li>${escapeHTML(item)}</li>`).join("")}</ul>`
        : "";
      return `
        <article class="workflow-card" tabindex="0" role="button" data-workflow-name="${escapeHTML(entry.name)}" aria-label="Open workflow ${escapeHTML(entry.name)}">
          <div class="workflow-card-head">
            <h2 class="workflow-name">${escapeHTML(entry.name)}</h2>
            <span class="badge ${valid ? "s-succeeded" : "s-failed"}">${valid ? "valid" : "invalid"}</span>
          </div>
          <p class="workflow-description">${escapeHTML(entry.description || "No description.")}</p>
          <div class="workflow-summary">${escapeHTML(entry.step_summary || "No steps")}</div>
          <div class="workflow-meta-row">
            <span class="chip">Allowing projects: ${escapeHTML(allowing)}</span>
            <span class="rel-time">Modified ${escapeHTML(entry.modified ? formatTimestamp(entry.modified) : "—")}</span>
          </div>
          ${diagnostics}
        </article>
      `;
    }).join("");
    content.innerHTML = `<div class="workflow-list">${cards}</div>`;
  }

  export function renderWorkflowDetailLoading(name) {
    setWorkflowsPageHead({ title: `Workflow ${name}`, kicker: "Workflow editor", placeholder: "Filter steps…", hideNew: true });
    const content = document.getElementById("workflows-content");
    if (content) content.innerHTML = `<div class="workflow-empty">Loading workflow…</div>`;
  }

  function renderWorkflowDetailError(name, message) {
    setWorkflowsPageHead({ title: `Workflow ${name}`, kicker: "Workflow editor", placeholder: "Filter steps…", hideNew: true });
    const content = document.getElementById("workflows-content");
    if (!content) return;
    content.innerHTML = `<div class="workflow-empty"><div class="form-error">${escapeHTML(message)}</div><div style="margin-top:10px;"><button type="button" data-workflow-action="back-to-list">← Back to Workflows</button></div></div>`;
  }

  function renderWorkflowDetailPage() {
    const editor = state.workflowEditor;
    if (!editor) return;
    setWorkflowsPageHead({ title: `Workflow ${editor.name}`, kicker: "Workflow editor", placeholder: "Filter steps…", hideNew: true });
    renderWorkflowDetailBody();
  }

  let workflowCatalogRequest = 0;
  export async function loadWorkflowCatalog(force) {
    const request = ++workflowCatalogRequest;
    state.workflowCatalogLoading = true;
    state.workflowCatalogError = "";
    if (force) state.workflowCatalogLoaded = false;
    if (state.routeKind === "workflows") renderWorkflowListPage();
    try {
      const data = await fetchJSON("/v1/workflows");
      if (request !== workflowCatalogRequest) return;
      state.workflowCatalog = Array.isArray(data) ? data : [];
      state.workflowCatalogLoaded = true;
      state.workflowCatalogError = "";
    } catch (err) {
      if (request !== workflowCatalogRequest) return;
      state.workflowCatalogError = err && err.message ? err.message : "Failed to load workflows";
    } finally {
      if (request === workflowCatalogRequest) {
        state.workflowCatalogLoading = false;
        if (state.routeKind === "workflows") renderWorkflowListPage();
      }
    }
  }

  let workflowDetailRequest = 0;
  export async function loadWorkflowDetail(name) {
    const request = ++workflowDetailRequest;
    if (state.pendingNewWorkflow && state.pendingNewWorkflow.name === name) {
      const pending = state.pendingNewWorkflow;
      state.workflowEditor = makeWorkflowEditorFromData({
        name: pending.name,
        description: pending.description || "",
        steps: pending.steps || [],
        valid: true,
        diagnostics: [],
        allowing_projects: [],
        revision: "",
        modified: "",
        path: "",
        step_summary: ""
      }, true);
      renderWorkflowDetailPage();
      return;
    }
    renderWorkflowDetailLoading(name);
    try {
      const res = await fetch(`/v1/workflows/${encodeURIComponent(name)}`, { headers: { "Accept": "application/json" } });
      const data = await res.json().catch(() => ({}));
      if (request !== workflowDetailRequest) return;
      if (state.routeKind !== "workflow-detail" || state.workflowName !== name) return;
      if (!res.ok) {
        state.workflowEditor = null;
        renderWorkflowDetailError(name, data.error || (res.status === 404 ? "Workflow not found." : `Failed to load workflow (${res.status})`));
        return;
      }
      state.workflowEditor = makeWorkflowEditorFromData(data, false);
      renderWorkflowDetailPage();
    } catch (_) {
      if (request !== workflowDetailRequest) return;
      state.workflowEditor = null;
      renderWorkflowDetailError(name, "Network error loading workflow.");
    }
  }

  function buildWorkflowStepPayload(step) {
    const type = (step && step.type) || "agent";
    const payload = { id: step.id || "", type };
    if (type === "agent") {
      payload.harness = step.harness || "";
      if (Array.isArray(step.harness_params)) payload.harness_params = step.harness_params;
      payload.model = step.model || "";
      payload.thinking = step.thinking || "";
      payload.prompt = step.prompt || "";
      payload.prompt_file = step.prompt_file || "";
      payload.max_attempts = Number(step.max_attempts);
    } else if (type === "command") {
      payload.run = step.run || "";
      payload.max_attempts = Number(step.max_attempts);
    } else if (type === "approval") {
      payload.title = step.title || "";
      payload.message = step.message || "";
      payload.max_attempts = Number(step.max_attempts);
    } else if (type === "parallel") {
      payload.steps = (step.steps || []).map(buildWorkflowStepPayload);
    }
    if ((type === "agent" || type === "command" || type === "approval") && !Number.isFinite(payload.max_attempts)) {
      payload.max_attempts = 0;
    }
    return payload;
  }

  async function refreshWorkflowRevision(editor) {
    try {
      const res = await fetch(`/v1/workflows/${encodeURIComponent(editor.name)}`, { headers: { "Accept": "application/json" } });
      if (!res.ok) return false;
      const data = await res.json().catch(() => ({}));
      if (!data.revision) return false;
      editor.revision = data.revision;
      editor.modified = data.modified || editor.modified;
      editor.diagnostics = Array.isArray(data.diagnostics) ? data.diagnostics.slice() : editor.diagnostics;
      editor.allowing_projects = Array.isArray(data.allowing_projects) ? data.allowing_projects.slice() : editor.allowing_projects;
      return true;
    } catch (_) {
      return false;
    }
  }

  export async function saveWorkflowEditor() {
    const editor = state.workflowEditor;
    if (!editor || editor.saving) return;
    editor.saving = true;
    editor.saveError = "";
    renderWorkflowDetailBody();
    try {
      const payload = {
        description: editor.description || "",
        steps: (editor.steps || []).map(buildWorkflowStepPayload)
      };
      let url = `/v1/workflows/${encodeURIComponent(editor.name)}`;
      let method = "PUT";
      if (editor.isNew) {
        url = "/v1/workflows";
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
          const refreshed = await refreshWorkflowRevision(editor);
          editor.saving = false;
          editor.serverErrors = [];
          editor.saveError = data.error || `Save failed (${res.status})`;
          if (refreshed) {
            editor.saveError += " — reloaded the latest revision; review and save again.";
          }
          renderWorkflowDetailBody();
          showToast(editor.saveError);
          return;
        }
        editor.saving = false;
        if (res.status === 400 && Array.isArray(data.fields)) {
          editor.serverErrors = data.fields.map(item => ({ field: item.field, message: item.message }));
          for (const item of editor.serverErrors) {
            const path = workflowPathFromField(item.field);
            if (path && getStepAtPath(editor.steps, path)) {
              editor.selectedStepPath = path;
              break;
            }
          }
          editor.saveError = "";
          renderWorkflowDetailBody();
          showToast(data.error || "Workflow validation failed");
        } else {
          editor.serverErrors = [];
          editor.saveError = data.error || `Save failed (${res.status})`;
          renderWorkflowDetailBody();
          showToast(editor.saveError);
        }
        return;
      }
      const previousSelected = editor.selectedStepPath;
      state.workflowEditor = makeWorkflowEditorFromData(data, false);
      if (previousSelected && getStepAtPath(state.workflowEditor.steps, previousSelected)) {
        state.workflowEditor.selectedStepPath = previousSelected;
      }
      state.pendingNewWorkflow = null;
      state.workflowCatalogLoaded = false;
      renderWorkflowDetailPage();
      loadWorkflowCatalog(true);
      showToast(`Workflow "${state.workflowEditor.name}" saved — changes apply to new runs only`);
    } catch (_) {
      editor.saving = false;
      editor.saveError = "Network error saving workflow";
      renderWorkflowDetailBody();
      showToast(editor.saveError);
    }
  }

  async function deleteCurrentWorkflow() {
    const editor = state.workflowEditor;
    if (!editor || editor.isNew) return;
    try {
      const res = await fetch(`/v1/workflows/${encodeURIComponent(editor.name)}`, { method: "DELETE" });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        editor.saveError = data.error || `Delete failed (${res.status})`;
        renderWorkflowDetailBody();
        showToast(editor.saveError);
        return;
      }
      const name = editor.name;
      editor.dirty = false;
      state.workflowEditor = null;
      state.workflowCatalogLoaded = false;
      showToast(`Workflow "${name}" deleted`);
      window.location.hash = "#/workflows";
    } catch (_) {
      editor.saveError = "Network error deleting workflow";
      renderWorkflowDetailBody();
      showToast(editor.saveError);
    }
  }

  function confirmDeleteCurrentWorkflow() {
    const editor = state.workflowEditor;
    if (!editor) return;
    if (editor.isNew) {
      openWorkflowConfirmModal("Discard Workflow", "Discard this unsaved workflow?", () => {
        editor.dirty = false;
        state.workflowEditor = null;
        navigateHash("#/workflows");
      }, "Discard");
      return;
    }
    const allowing = editor.allowing_projects || [];
    const message = allowing.length
      ? `Delete workflow "${editor.name}"? It is allowlisted by ${allowing.join(", ")}; the server refuses deletion while it is allowlisted.`
      : `Delete workflow "${editor.name}"? This cannot be undone.`;
    openWorkflowConfirmModal("Delete Workflow", message, deleteCurrentWorkflow, "Delete");
  }

  function removeWorkflowStepAtPath(path) {
    const editor = state.workflowEditor;
    const found = getStepAtPath(editor.steps, path);
    if (!found) return;
    found.parent.splice(found.index, 1);
    const selected = editor.selectedStepPath;
    if (selected === path || (selected && selected.startsWith(path + "."))) {
      if (found.parent.length > 0) {
        const newIndex = Math.min(found.index, found.parent.length - 1);
        const segs = String(path).split(".");
        editor.selectedStepPath = found.isChild ? `${segs[0]}.${newIndex}` : String(newIndex);
      } else {
        editor.selectedStepPath = null;
      }
    } else if (selected) {
      const segs = String(selected).split(".");
      if (!found.isChild) {
        const selTop = Number(segs[0]);
        if (Number.isInteger(selTop) && selTop > found.index) {
          editor.selectedStepPath = segs.length === 2 ? `${selTop - 1}.${segs[1]}` : String(selTop - 1);
        }
      } else {
        const pathSegs = String(path).split(".");
        const selChild = Number(segs[1]);
        if (segs.length === 2 && segs[0] === pathSegs[0] && Number.isInteger(selChild) && selChild > found.index) {
          editor.selectedStepPath = `${segs[0]}.${selChild - 1}`;
        }
      }
    }
    markWorkflowDirty();
    renderWorkflowDetailBody();
  }

  function handleWorkflowAction(action, btn) {
    if (action === "new-workflow") {
      openNewWorkflowModal();
      return;
    }
    if (action === "reload-list") {
      loadWorkflowCatalog(true);
      return;
    }
    if (action === "back-to-list") {
      navigateHash("#/workflows");
      return;
    }
    const editor = state.workflowEditor;
    if (!editor) return;
    const path = btn && btn.dataset ? btn.dataset.path : "";
    if (action === "save") {
      saveWorkflowEditor();
      return;
    }
    if (action === "delete") {
      confirmDeleteCurrentWorkflow();
      return;
    }
    if (action === "duplicate-workflow") {
      duplicateCurrentWorkflow();
      return;
    }
    if (action === "add-step") {
      const step = newWorkflowStep(editor.steps, "agent", "step");
      editor.steps.push(step);
      editor.selectedStepPath = String(editor.steps.length - 1);
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (action === "add-child") {
      const found = getStepAtPath(editor.steps, path);
      if (!found || found.step.type !== "parallel") return;
      if (!Array.isArray(found.step.steps)) found.step.steps = [];
      const child = newWorkflowStep(editor.steps, "agent", "child");
      found.step.steps.push(child);
      editor.selectedStepPath = `${path}.${found.step.steps.length - 1}`;
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (action === "insert-after") {
      const found = getStepAtPath(editor.steps, path);
      if (!found) return;
      const step = newWorkflowStep(editor.steps, "agent", found.isChild ? "child" : "step");
      found.parent.splice(found.index + 1, 0, step);
      editor.selectedStepPath = found.isChild ? `${String(path).split(".")[0]}.${found.index + 1}` : String(found.index + 1);
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (action === "duplicate-step") {
      const found = getStepAtPath(editor.steps, path);
      if (!found) return;
      const used = new Set();
      collectStepIDs(editor.steps, used);
      const copy = duplicateWorkflowStep(found.step, used);
      found.parent.splice(found.index + 1, 0, copy);
      editor.selectedStepPath = found.isChild ? `${String(path).split(".")[0]}.${found.index + 1}` : String(found.index + 1);
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (action === "move-up" || action === "move-down") {
      const found = getStepAtPath(editor.steps, path);
      if (!found) return;
      const delta = action === "move-up" ? -1 : 1;
      const targetIndex = found.index + delta;
      if (targetIndex < 0 || targetIndex >= found.parent.length) return;
      const temp = found.parent[targetIndex];
      found.parent[targetIndex] = found.parent[found.index];
      found.parent[found.index] = temp;
      const segs = String(path).split(".");
      const targetPath = found.isChild ? `${segs[0]}.${targetIndex}` : String(targetIndex);
      if (editor.selectedStepPath === path) editor.selectedStepPath = targetPath;
      else if (editor.selectedStepPath === targetPath) editor.selectedStepPath = path;
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (action === "delete-step") {
      openWorkflowConfirmModal("Delete Step", "Delete this step? This removes it from the workflow draft.", () => {
        removeWorkflowStepAtPath(path);
      }, "Delete");
    }
  }

  function duplicateCurrentWorkflow() {
    const editor = state.workflowEditor;
    if (!editor) return;
    const suggested = `${editor.name}-copy`;
    openWorkflowNameModal({
      title: "Duplicate Workflow",
      initialValue: suggested,
      onSubmit: newName => {
        if (state.workflowEditor) state.workflowEditor.dirty = false;
        state.pendingNewWorkflow = {
          name: newName,
          description: editor.description || "",
          steps: cloneWorkflowSteps(editor.steps)
        };
        state.workflowSearchQuery = "";
        window.location.hash = `#/workflows/${encodeURIComponent(newName)}`;
      }
    });
  }

  function openNewWorkflowModal() {
    openWorkflowNameModal({
      title: "New Workflow",
      initialValue: "",
      onSubmit: name => {
        state.pendingNewWorkflow = {
          name,
          description: "",
          steps: [newWorkflowStep([], "agent", "step")]
        };
        state.workflowSearchQuery = "";
        window.location.hash = `#/workflows/${encodeURIComponent(name)}`;
      }
    });
  }

  function openWorkflowNameModal(opts) {
    const modal = document.getElementById("workflow-name-modal");
    const titleEl = document.getElementById("workflow-name-modal-title");
    const input = document.getElementById("workflow-name-input");
    const errorEl = document.getElementById("workflow-name-error");
    if (!modal || !input) return;
    state.workflowNameModalAction = opts && typeof opts.onSubmit === "function" ? opts.onSubmit : null;
    if (titleEl) titleEl.textContent = (opts && opts.title) || "Workflow";
    input.value = (opts && opts.initialValue) || "";
    if (errorEl) {
      errorEl.hidden = true;
      errorEl.textContent = "";
    }
    modal.hidden = false;
    if (typeof input.focus === "function") input.focus();
    if (typeof input.select === "function") input.select();
  }

  export function closeWorkflowNameModal() {
    const modal = document.getElementById("workflow-name-modal");
    if (modal) modal.hidden = true;
    state.workflowNameModalAction = null;
  }

  function submitWorkflowNameModal() {
    const input = document.getElementById("workflow-name-input");
    const errorEl = document.getElementById("workflow-name-error");
    const name = input ? input.value.trim() : "";
    const showError = message => {
      if (!errorEl) return;
      errorEl.textContent = message;
      errorEl.hidden = false;
    };
    if (!WORKFLOW_NAME_PATTERN.test(name)) {
      showError("Name must start with a letter or number and contain only letters, numbers, dots, underscores, or hyphens.");
      return;
    }
    if ((state.workflowCatalog || []).some(entry => entry && entry.name === name)) {
      showError(`Workflow "${name}" already exists.`);
      return;
    }
    const action = state.workflowNameModalAction;
    closeWorkflowNameModal();
    if (typeof action === "function") action(name);
  }

  export function openWorkflowConfirmModal(title, message, onConfirm, confirmLabel) {
    const modal = document.getElementById("workflow-confirm-modal");
    const titleEl = document.getElementById("workflow-confirm-title");
    const messageEl = document.getElementById("workflow-confirm-message");
    const confirmBtn = document.getElementById("workflow-confirm-confirm-btn");
    const cancelBtn = document.getElementById("workflow-confirm-cancel-btn");
    if (!modal) return;
    state.workflowConfirmAction = typeof onConfirm === "function" ? onConfirm : null;
    if (titleEl) titleEl.textContent = title || "Confirm";
    if (messageEl) messageEl.textContent = message || "";
    if (confirmBtn) confirmBtn.textContent = confirmLabel || "YES";
    modal.hidden = false;
    if (cancelBtn && typeof cancelBtn.focus === "function") cancelBtn.focus();
  }

  export function closeWorkflowConfirmModal() {
    const modal = document.getElementById("workflow-confirm-modal");
    if (modal) modal.hidden = true;
    state.workflowConfirmAction = null;
  }

  export function confirmWorkflowModal() {
    const action = state.workflowConfirmAction;
    closeWorkflowConfirmModal();
    if (typeof action === "function") action();
  }

  function handleWorkflowFieldEdit(target) {
    const editor = state.workflowEditor;
    if (!editor || !target) return;
    const field = target.dataset.workflowField;
    if (field === "description") {
      editor.description = target.value;
      editor.dirty = true;
      editor.serverErrors = [];
      updateWorkflowValidationUI();
      return;
    }
    const found = getStepAtPath(editor.steps, editor.selectedStepPath);
    if (!found) return;
    const step = found.step;
    if (field === "type") {
      step.type = target.value;
      normalizeWorkflowStepForType(step, found.isChild);
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (field === "prompt_mode") {
      if (target.value === "file") step.prompt = "";
      else step.prompt_file = "";
      markWorkflowDirty();
      renderWorkflowDetailBody();
      return;
    }
    if (field === "max_attempts") {
      const raw = target.value;
      step.max_attempts = raw === "" ? 0 : Number(raw);
    } else if (field === "harness_params") {
      step.harness_params = workflowHarnessParamsFromText(target.value);
    } else {
      step[field] = target.value;
    }
    editor.dirty = true;
    editor.serverErrors = [];
    if (field === "prompt") {
      const highlight = document.getElementById("workflow-step-prompt-highlight");
      if (highlight) highlight.innerHTML = renderComposerMarkdownHTML(target.value || "");
      if (highlight) autoGrowComposer(target, highlight, true);
    }
    renderWorkflowPipeline();
    updateWorkflowValidationUI();
  }

  const workflowSearchInputEl = document.getElementById("workflow-search-input");
  if (workflowSearchInputEl) {
    workflowSearchInputEl.addEventListener("input", e => {
      state.workflowSearchQuery = e.target.value;
      if (state.routeKind === "workflows") renderWorkflowListPage();
      else if (state.routeKind === "workflow-detail") renderWorkflowPipeline();
    });
  }
  const newWorkflowBtnEl = document.getElementById("new-workflow-btn");
  if (newWorkflowBtnEl) {
    newWorkflowBtnEl.addEventListener("click", openNewWorkflowModal);
  }
  const workflowsMenuBtnEl = document.getElementById("workflows-btn");
  if (workflowsMenuBtnEl) {
    workflowsMenuBtnEl.addEventListener("click", () => {
      closeSettingsMenu({ returnFocus: false });
      navigateHash("#/workflows");
    });
  }
  const workflowsViewEl = document.getElementById("workflows-view");
  if (workflowsViewEl) {
    workflowsViewEl.addEventListener("click", e => {
      if (!e.target || typeof e.target.closest !== "function") return;
      const actionBtn = e.target.closest("[data-workflow-action]");
      if (actionBtn) {
        e.preventDefault();
        handleWorkflowAction(actionBtn.dataset.workflowAction, actionBtn);
        return;
      }
      const errorJump = e.target.closest("[data-workflow-error-path]");
      if (errorJump) {
        e.preventDefault();
        const editor = state.workflowEditor;
        if (editor) {
          editor.selectedStepPath = errorJump.dataset.workflowErrorPath;
          renderWorkflowDetailBody();
        }
        return;
      }
      const selectEl = e.target.closest("[data-select-step-path]");
      if (selectEl) {
        const editor = state.workflowEditor;
        if (editor && editor.selectedStepPath !== selectEl.dataset.selectStepPath) {
          editor.selectedStepPath = selectEl.dataset.selectStepPath;
          renderWorkflowDetailBody();
        }
        return;
      }
      const card = e.target.closest("[data-workflow-name]");
      if (card) {
        navigateHash(`#/workflows/${encodeURIComponent(card.dataset.workflowName)}`);
      }
    });
    workflowsViewEl.addEventListener("input", e => {
      if (!e.target || typeof e.target.closest !== "function") return;
      const target = e.target.closest("[data-workflow-field]");
      if (!target) return;
      if (target.tagName === "SELECT" || target.type === "checkbox" || target.type === "radio") return;
      handleWorkflowFieldEdit(target);
    });
    workflowsViewEl.addEventListener("change", e => {
      if (!e.target || typeof e.target.closest !== "function") return;
      const target = e.target.closest("[data-workflow-field]");
      if (!target) return;
      if (target.tagName === "SELECT" || target.type === "checkbox" || target.type === "radio") {
        handleWorkflowFieldEdit(target);
      }
    });
    workflowsViewEl.addEventListener("scroll", e => {
      if (!e.target || e.target.id !== "wf-step-prompt") return;
      const highlight = document.getElementById("workflow-step-prompt-highlight");
      if (highlight) {
        highlight.scrollTop = e.target.scrollTop;
        highlight.scrollLeft = e.target.scrollLeft;
      }
    }, true);
    workflowsViewEl.addEventListener("keydown", e => {
      if ((e.key === "Enter" || e.key === " ") && e.target && typeof e.target.matches === "function" && e.target.matches("[data-workflow-name]")) {
        e.preventDefault();
        navigateHash(`#/workflows/${encodeURIComponent(e.target.dataset.workflowName)}`);
      }
    });
  }
  const workflowNameFormEl = document.getElementById("workflow-name-form");
  if (workflowNameFormEl) {
    workflowNameFormEl.addEventListener("submit", e => {
      e.preventDefault();
      submitWorkflowNameModal();
    });
  }
  for (const id of ["workflow-name-modal-close-btn", "workflow-name-cancel-btn"]) {
    const el = document.getElementById(id);
    if (el) el.addEventListener("click", closeWorkflowNameModal);
  }
  const workflowNameModalEl = document.getElementById("workflow-name-modal");
  if (workflowNameModalEl) {
    workflowNameModalEl.addEventListener("click", e => {
      if (e.target === workflowNameModalEl) closeWorkflowNameModal();
    });
  }
  for (const id of ["workflow-confirm-close-btn", "workflow-confirm-cancel-btn"]) {
    const el = document.getElementById(id);
    if (el) el.addEventListener("click", closeWorkflowConfirmModal);
  }
  const workflowConfirmConfirmBtn = document.getElementById("workflow-confirm-confirm-btn");
  if (workflowConfirmConfirmBtn) workflowConfirmConfirmBtn.addEventListener("click", confirmWorkflowModal);
  const workflowConfirmModalEl = document.getElementById("workflow-confirm-modal");
  if (workflowConfirmModalEl) {
    workflowConfirmModalEl.addEventListener("click", e => {
      if (e.target === workflowConfirmModalEl) closeWorkflowConfirmModal();
    });
  }
