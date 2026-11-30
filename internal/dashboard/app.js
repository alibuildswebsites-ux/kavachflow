(() => {
  const content = document.getElementById("content");
  const title = document.getElementById("title");
  const status = document.getElementById("status");
  const disconnectButton = document.getElementById("disconnect");
  const connectButton = document.getElementById("connect");
  const authForm = document.getElementById("auth");
  const themeButton = document.getElementById("theme-toggle");
  const refreshButton = document.getElementById("refresh-view");
  const pageDescription = document.getElementById("page-description");
  const sectionLabel = document.getElementById("section-label");
  const mobileMore = document.querySelector(".mobile-more");
  const conversationList = document.getElementById("conversation-list");
  const conversationCount = document.getElementById("conversation-count");
  const sidebar = document.getElementById("workspace-sidebar");
  const sidebarToggle = document.getElementById("sidebar-toggle");
  const sidebarBackdrop = document.getElementById("sidebar-backdrop");
  let csrfToken = "";
  let connected = false;
  let activeView = "chat";
  let hasUnsavedChanges = false;
  let activeConversationID = "";
  let chatPollTimer = 0;
  let chatPollInFlight = false;
  let chatFingerprint = "";
  let chatRenderGeneration = 0;
  let explicitNewConversation = false;
  try { activeConversationID = localStorage.getItem("kavachflow-active-conversation") || ""; } catch (_) { /* storage may be disabled */ }

  function notify(message, kind = "info") {
    let region = document.getElementById("toast-region");
    if (!region) {
      region = document.createElement("div");
      region.id = "toast-region";
      region.className = "toast-region";
      region.setAttribute("role", "status");
      region.setAttribute("aria-live", "polite");
      region.setAttribute("aria-atomic", "true");
      document.body.append(region);
    }
    const toast = document.createElement("div");
    toast.className = `toast toast-${kind}`;
    toast.textContent = String(message || "Something went wrong");
    region.replaceChildren(toast);
    window.setTimeout(() => { if (toast.isConnected) toast.remove(); }, 5200);
  }

  function splitValues(value) {
    return String(value || "").split(/[\n,]/).map((item) => item.trim()).filter(Boolean);
  }

  function asArray(value) {
    return Array.isArray(value) ? value : [];
  }

  async function list(path) {
    return asArray(await request(path));
  }

  function multiSelectOptions(options, selected = []) {
    const chosen = new Set(asArray(selected));
    const values = [...new Set([...options, ...chosen])];
    return values.map((value) => `<option value="${esc(value)}" ${chosen.has(value) ? "selected" : ""}>${esc(value)}</option>`).join("");
  }

  function callBudgetOptions(selected = 8) {
    const values = [...new Set([1, 2, 4, 6, 8, 12, 16, 20, Number(selected)].filter((value) => Number.isInteger(value) && value >= 1 && value <= 20))].sort((a, b) => a - b);
    return values.map((value) => `<option value="${value}" ${value === Number(selected) ? "selected" : ""}>${value} calls</option>`).join("");
  }

  const workerToolOptions = [
    "search_web", "open_url", "discover_skills", "install_skill",
    "delegate_task", "send_agent_message", "read_agent_messages",
  ];
  const workerMemoryScopeOptions = ["task-private", "workspace"];
  const permissionToolOperations = {
    search_web: ["read"], open_url: ["read"], discover_skills: ["discover"],
    install_skill: ["install"], delegate_task: ["delegate"],
    send_agent_message: ["send"], read_agent_messages: ["read"],
  };

  function downloadText(filename, text, type = "text/plain;charset=utf-8") {
    const blob = new Blob([text], { type });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = filename;
    link.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
  }

  function askOwner({ title: heading, message, confirmLabel = "Continue", inputLabel = "", placeholder = "", multiline = false }) {
    return new Promise((resolve) => {
      const dialog = document.createElement("dialog");
      dialog.className = "owner-dialog";
      const field = inputLabel
        ? `<label>${esc(inputLabel)}${multiline ? `<textarea name="response" maxlength="1000" placeholder="${esc(placeholder)}"></textarea>` : `<input name="response" maxlength="1000" placeholder="${esc(placeholder)}">`}</label>`
        : "";
      dialog.innerHTML = `<form method="dialog" class="owner-dialog-form"><span class="eyebrow">OWNER CONFIRMATION</span><h2>${esc(heading)}</h2><p>${esc(message)}</p>${field}<div class="owner-dialog-actions"><button class="action action-secondary" value="cancel">Cancel</button><button class="action" value="confirm">${esc(confirmLabel)}</button></div></form>`;
      const form = dialog.querySelector("form");
      const response = form.elements.namedItem("response");
      let settled = false;
      const finish = (value) => {
        if (settled) return;
        settled = true;
        dialog.remove();
        resolve(value);
      };
      dialog.addEventListener("close", () => {
        const accepted = dialog.returnValue === "confirm";
        finish(accepted ? (inputLabel ? response.value : true) : null);
      }, { once: true });
      dialog.addEventListener("cancel", () => finish(null), { once: true });
      dialog.addEventListener("click", (event) => {
        if (event.target === dialog) dialog.close("cancel");
      });
      document.body.append(dialog);
      dialog.showModal();
      (response || form.querySelector('button[value="confirm"]'))?.focus();
    });
  }

  async function confirmOwner(message, confirmLabel = "Confirm") {
    return (await askOwner({ title: "Confirm this action", message, confirmLabel })) === true;
  }

  function promptOwner(message, placeholder = "Add a note") {
    return askOwner({ title: "Add an owner note", message, confirmLabel: "Submit note", inputLabel: "Note", placeholder, multiline: true });
  }

  const viewMeta = {
    chat: { title: "Chat", area: "CHAT WORKSPACE", description: "Give the parent orchestrator a task and follow the whole team conversation." },
    overview: { title: "Overview", area: "COMMAND CENTER", description: "A considered view of your agents, work, and safeguards." },
    agents: { title: "Agents", area: "OPERATIONS", description: "Manage your agents, inspect their state, and maintain worker profiles." },
    tasks: { title: "Tasks", area: "OPERATIONS", description: "Review task outcomes, delegated work, verification, and proposed changes." },
    artifacts: { title: "Artifacts", area: "WORKSPACE", description: "Inspect immutable proposals and files exported from isolated sandboxes." },
    approvals: { title: "Approvals", area: "GOVERNANCE", description: "Review exact actions and make deliberate owner decisions." },
    research: { title: "Web Research", area: "INTELLIGENCE", description: "Capture sources, verify claims against retained passages, and maintain an auditable evidence library." },
    memory: { title: "Memory", area: "INTELLIGENCE", description: "Curate retained context, inspect provenance, and export owner memory." },
    skills: { title: "Skills", area: "INTELLIGENCE", description: "Register versioned skill sources and track their pending security review." },
    permissions: { title: "Permissions", area: "GOVERNANCE", description: "Define explicit tool, resource, and operation rules under default-deny execution." },
    keys: { title: "Credentials", area: "GOVERNANCE", description: "Manage this installation’s provider credentials and their current limitations." },
    audit: { title: "Activity & Audit", area: "GOVERNANCE", description: "Inspect the recorded decisions and activity across the control plane." },
  };

  function enhanceRenderedContent() {
    content.querySelectorAll(".table-wrap").forEach((region) => {
      if (!region.hasAttribute("tabindex")) region.tabIndex = 0;
      if (!region.hasAttribute("role")) region.setAttribute("role", "region");
      if (!region.hasAttribute("aria-label")) {
        const heading = region.closest(".card")?.querySelector("h2, h3");
        region.setAttribute("aria-label", `Scrollable table${heading?.textContent ? `: ${heading.textContent.trim()}` : ""}`);
      }
    });
  }

  function focusPageHeading() {
    title.focus({ preventScroll: true });
  }

  function setActiveView(view) {
    const meta = viewMeta[view] || viewMeta.chat;
    activeView = viewMeta[view] ? view : "chat";
    title.textContent = meta.title;
    pageDescription.textContent = meta.description;
    sectionLabel.textContent = meta.area;
    document.title = `${meta.title} · KavachFlow`;
    const main = document.querySelector(".main");
    main?.classList.toggle("is-chat-main", activeView === "chat");
    document.querySelector(".page-heading")?.classList.toggle("is-chat-heading", activeView === "chat");
    const footer = document.querySelector(".workspace-footer");
    if (footer) footer.hidden = activeView === "chat";
    const targetPath = activeView === "chat" ? "/" : `/${activeView}`;
    if (window.location.pathname !== targetPath) window.history.pushState({ view: activeView }, "", targetPath);
    document.querySelectorAll("[data-view]").forEach((button) => {
      const active = button.dataset.view === view;
      button.classList.toggle("active", active);
      if (active) button.setAttribute("aria-current", "page");
      else button.removeAttribute("aria-current");
    });
    if (mobileMore) {
      const moreHasActive = [...mobileMore.querySelectorAll("[data-view]")].some((button) => button.dataset.view === view);
      mobileMore.querySelector("summary")?.classList.toggle("active", moreHasActive);
      if (moreHasActive) mobileMore.querySelector("summary")?.setAttribute("aria-current", "page");
      else mobileMore.querySelector("summary")?.removeAttribute("aria-current");
      mobileMore.removeAttribute("open");
    }
  }

  function applyTheme(theme, persist = true) {
    const selected = theme === "dark" ? "dark" : "light";
    document.documentElement.dataset.theme = selected;
    document.querySelector('meta[name="theme-color"]')?.setAttribute("content", selected === "dark" ? "#191d1a" : "#faf9f6");
    if (themeButton) {
      const label = selected === "dark" ? "Switch to light theme" : "Switch to dark theme";
      themeButton.setAttribute("aria-label", label);
      themeButton.setAttribute("title", label);
    }
    if (persist) {
      try { localStorage.setItem("kavachflow-theme", selected); } catch (_) { /* storage may be disabled */ }
    }
  }

  let preferredTheme = "light";
  try { preferredTheme = localStorage.getItem("kavachflow-theme") || "light"; } catch (_) { /* storage may be disabled */ }
  applyTheme(preferredTheme, false);
  themeButton?.addEventListener("click", () => applyTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark"));

  // Remove tokens left by older dashboard builds; current credentials stay in
  // this page's memory and are discarded on reload or disconnect.
  try { localStorage.removeItem("kavachflow-owner-token"); } catch (_) { /* storage may be disabled */ }

  function headers(extra = {}) {
    const result = new Headers(extra);
    return result;
  }

  async function request(path, options = {}) {
    const method = String(options.method || "GET").toUpperCase();
    const requestHeaders = headers(options.headers);
    if (!new Set(["GET", "HEAD", "OPTIONS"]).has(method) && csrfToken) requestHeaders.set("X-CSRF-Token", csrfToken);
    const response = await fetch(path, { ...options, method, credentials: "same-origin", headers: requestHeaders, cache: "no-store" });
    if (!response.ok) {
      let message = `Request failed (${response.status})`;
      try {
        const payload = await response.clone().json();
        message = payload.error || payload.message || message;
      } catch (_) { /* retain HTTP status when there is no JSON error body */ }
      throw Object.assign(new Error(message), { status: response.status });
    }
    return response.status === 204 ? null : response.json();
  }

  function esc(value) {
    return String(value ?? "").replace(/[&<>"']/g, (char) => ({
      "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;",
    })[char]);
  }

  function safeWebURL(value) {
    try {
      const parsed = new URL(String(value || ""));
      return parsed.protocol === "https:" || parsed.protocol === "http:" ? parsed.href : "";
    } catch (_) { return ""; }
  }

  function renderAgentOutput(raw) {
    const marker = "\n\n--- Independent verification (advisory; owner decision required) ---\n";
    const boundary = String(raw ?? "").indexOf(marker);
    if (boundary < 0) return `<pre>${esc(raw || "No task output recorded")}</pre>`;
    const workerText = String(raw).slice(0, boundary);
    const verifierText = String(raw).slice(boundary + marker.length);
    try {
      const report = JSON.parse(verifierText);
      const findings = Array.isArray(report.findings) ? report.findings.map((finding) => `<li><strong>${esc(finding.status)} · ${esc(finding.criterion)}</strong><p>${esc(finding.reasoning)}</p><blockquote>${esc(finding.evidence_quote)}</blockquote></li>`).join("") : "";
      const uncertainty = Array.isArray(report.uncertainty) && report.uncertainty.length ? `<p><strong>Uncertainty</strong>: ${report.uncertainty.map(esc).join("; ")}</p>` : "";
      return `<div class="card"><div class="row"><strong>Independent verifier · advisory</strong><span class="pill">${esc(report.status || "needs_owner")}</span></div><p>${esc(report.summary)}</p><ul>${findings}</ul>${uncertainty}<details><summary>Worker output</summary><pre>${esc(workerText)}</pre></details></div>`;
    } catch (_) {
      return `<div class="card"><strong>Verifier report unavailable · owner review required</strong><pre>${esc(verifierText)}</pre><details><summary>Worker output</summary><pre>${esc(workerText)}</pre></details></div>`;
    }
  }


  function artifactEntry(proposal) {
    const reviewControls = proposal.status === "pending"
      ? `<button class="action proposal-review" data-id="${esc(proposal.id)}" data-decision="approve">Approve proposal</button><button class="action action-secondary proposal-review" data-id="${esc(proposal.id)}" data-decision="reject">Reject proposal</button>`
      : proposal.status === "approved"
        ? `<button class="action proposal-apply" data-id="${esc(proposal.id)}">Apply approved change</button>`
        : "";
    return `<article class="artifact-entry"><div class="row artifact-row">
      <div><strong>${esc(proposal.target_path)}</strong><div class="muted">${esc(proposal.status)} · ${esc(proposal.content_sha256)} · ${esc(proposal.created_at)}</div>
        <div class="muted">Proposal ${esc(proposal.id)} · Task ${esc(proposal.task_id)} · Agent ${esc(proposal.agent_id)}</div>
        ${proposal.review_note ? `<p class="muted">Owner review: ${esc(proposal.review_note)}</p>` : ""}
        ${proposal.base_sha256 ? `<div class="muted">Base SHA-256: ${esc(proposal.base_sha256)}</div>` : ""}</div>
      <div class="row-actions">${reviewControls}<button class="action action-secondary artifact-preview-button" data-id="${esc(proposal.id)}">Preview text</button><button class="action action-secondary artifact-download" data-id="${esc(proposal.id)}" data-name="${esc(proposal.target_path.split("/").pop())}">Download</button></div>
      </div><div class="artifact-preview" aria-live="polite" hidden></div></article>`;
  }

  function sandboxArtifactEntry(artifact) {
	const deleting = artifact.status === "deleting";
    return `<article class="artifact-entry"><div class="row artifact-row">
      <div><strong>${esc(artifact.name)}</strong><div class="muted">${esc(artifact.status)} · ${esc(artifact.size)} bytes · ${esc(artifact.sha256)} · ${esc(artifact.created_at)}</div>
        <div class="muted">Artifact ${esc(artifact.id)} · Task ${esc(artifact.task_id)} · Agent ${esc(artifact.agent_id)}</div></div>
      <div class="row">${deleting ? "" : `<button class="action sandbox-artifact-download" data-id="${esc(artifact.id)}" data-name="${esc(artifact.name.split("/").pop())}">Download</button>`}<button class="action danger sandbox-artifact-delete" data-id="${esc(artifact.id)}">${deleting ? "Retry deletion" : "Delete"}</button></div>
      </div></article>`;
  }

  function bindArtifactActions() {
    document.querySelectorAll(".artifact-download").forEach((button) => button.addEventListener("click", () => downloadArtifact(button.dataset.id, button.dataset.name)));
    document.querySelectorAll(".artifact-preview-button").forEach((button) => button.addEventListener("click", () => previewArtifact(button)));
    document.querySelectorAll(".sandbox-artifact-download").forEach((button) => button.addEventListener("click", () => downloadSandboxArtifact(button.dataset.id, button.dataset.name)));
    document.querySelectorAll(".sandbox-artifact-delete").forEach((button) => button.addEventListener("click", () => deleteSandboxArtifact(button.dataset.id)));
    document.querySelectorAll(".proposal-review").forEach((button) => button.addEventListener("click", async () => {
      const decision = button.dataset.decision;
      const note = await promptOwner(`${decision === "approve" ? "Approve" : "Reject"} the proposed change to ${button.closest(".artifact-entry")?.querySelector("strong")?.textContent || "this file"}? Include why you approved or rejected it.`, "Review rationale (optional)");
      if (note === null) return;
      button.disabled = true;
      try {
        await post(`/api/merge-proposals/${encodeURIComponent(button.dataset.id)}/review`, { decision, note: note.trim() });
        notify(`Proposal ${decision === "approve" ? "approved" : "rejected"}.`, "success");
        await render(activeView);
      } catch (error) { notify(error.message, "error"); button.disabled = false; }
    }));
    document.querySelectorAll(".proposal-apply").forEach((button) => button.addEventListener("click", async () => {
      if (!await confirmOwner("Apply this approved proposal to the configured project directory? This writes the reviewed file content to the project.", "Apply change")) return;
      button.disabled = true;
      try {
        await post(`/api/merge-proposals/${encodeURIComponent(button.dataset.id)}/apply`, {});
        notify("Approved change applied.", "success");
        await render(activeView);
      } catch (error) { notify(error.message, "error"); button.disabled = false; }
    }));
  }

  async function downloadSandboxArtifact(id, filename) {
    try {
      const response = await fetch(`/api/sandbox-artifacts/${encodeURIComponent(id)}/content`, { credentials: "same-origin", cache: "no-store" });
      if (!response.ok) throw new Error(`Sandbox artifact download failed (${response.status})`);
      const blob = await response.blob();
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = filename || "artifact";
      link.click();
      URL.revokeObjectURL(url);
    } catch (error) {
      notify(error.message, "error");
    }
  }

  async function deleteSandboxArtifact(id) {
    if (!await confirmOwner("Permanently delete this sandbox output? Referenced artifacts cannot be deleted. This action cannot be undone.", "Delete artifact")) return;
    try {
      await request(`/api/sandbox-artifacts/${encodeURIComponent(id)}`, { method: "DELETE" });
      await render("artifacts");
    } catch (error) {
      notify(error.message, "error");
    }
  }

  function setConnected(value) {
    connected = value;
    status.className = value ? "connection-status is-connected" : "connection-status is-disconnected";
    status.innerHTML = `<span class="connection-dot"></span><span>${value ? "API reachable" : "Disconnected"}</span>`;
    disconnectButton.hidden = !value;
    connectButton.hidden = value;
    if (refreshButton) refreshButton.hidden = !value;
    authForm.classList.toggle("is-connected", value);
  }

  function renderDisconnectedView() {
    content.innerHTML = `<section class="card welcome-card" aria-labelledby="welcome-title">
      <span class="welcome-kicker"><span class="security-dot"></span> PRIVATE OWNER WORKSPACE</span>
      <h2 id="welcome-title">Sign in to KavachFlow.</h2>
      <p>Use your single-owner credentials to inspect agents, follow task execution, review proposed changes, and manage safeguards.</p>
      <form id="owner-login-form" class="owner-login-form" autocomplete="on">
        <label for="owner-username">Username<input id="owner-username" name="username" type="text" autocomplete="username" autocapitalize="none" spellcheck="false" maxlength="128" required></label>
        <label for="owner-password">Password<input id="owner-password" name="password" type="password" autocomplete="current-password" maxlength="1024" required></label>
        <p id="owner-login-error" class="owner-login-error" role="alert" hidden></p>
        <button class="action owner-login-submit" type="submit">Sign in securely</button>
      </form>
      <div class="welcome-details"><span>Owner-authenticated access</span><span>Default-deny execution</span><span>Audited decisions</span></div>
      <p class="welcome-hint">Sessions are private, expire automatically, and can be revoked by signing out.</p>
    </section>`;
    const loginForm = document.getElementById("owner-login-form");
    loginForm?.addEventListener("submit", async (event) => {
      event.preventDefault();
      const submit = loginForm.querySelector("button[type=submit]");
      const errorNode = document.getElementById("owner-login-error");
      const username = loginForm.elements.namedItem("username").value;
      const passwordField = loginForm.elements.namedItem("password");
      const password = passwordField.value;
      submit.disabled = true;
      errorNode.hidden = true;
      try {
        const session = await request("/api/session/login", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ username, password }),
        });
        csrfToken = session.csrf_token;
        passwordField.value = "";
        connected = true;
        setConnected(true);
        notify("Signed in successfully.", "success");
        await render(activeView);
      } catch (error) {
        errorNode.textContent = error.message;
        errorNode.hidden = false;
        submit.disabled = false;
      }
    });
  }


  function rememberConversation(id) {
    chatRenderGeneration++;
    activeConversationID = String(id || "");
    try {
      if (activeConversationID) localStorage.setItem("kavachflow-active-conversation", activeConversationID);
      else localStorage.removeItem("kavachflow-active-conversation");
    } catch (_) { /* storage may be disabled */ }
    chatFingerprint = "";
  }

  function formatChatTime(value, includeDate = false) {
    const date = new Date(value || "");
    if (!Number.isFinite(date.getTime())) return "Time unavailable";
    return new Intl.DateTimeFormat(undefined, includeDate
      ? { dateStyle: "medium", timeStyle: "short" }
      : { hour: "numeric", minute: "2-digit" }).format(date);
  }

  function statusTone(value) {
    const statusValue = String(value || "unknown").toLowerCase();
    if (["completed", "active", "approved", "applied", "allow"].includes(statusValue)) return "success";
    if (["failed", "rejected", "denied", "revoked"].includes(statusValue)) return "danger";
    if (["awaiting_verification", "awaiting_children", "awaiting_message", "pending", "paused"].includes(statusValue)) return "warning";
    return "neutral";
  }

  function statusPill(value, label = "") {
    const text = label || String(value || "unknown").replaceAll("_", " ");
    return `<span class="pill ${statusTone(value)}">${esc(text)}</span>`;
  }

  function agentDisplay(agentID, agents, parentFallback = "Parent Orchestrator") {
    if (!agentID || agentID === "parent-orchestrator") return parentFallback;
    if (agentID === "owner") return "You";
    if (agentID === "system") return "System";
    const agent = agents.find((item) => item.id === agentID);
    return agent?.name || `Agent ${String(agentID).slice(0, 8)}`;
  }

  function drawConversationHistory(tasks) {
    if (!conversationList || !conversationCount) return;
    const roots = [...tasks].filter((task) => !task.parent_task_id)
      .sort((a, b) => Date.parse(b.updated_at || b.created_at || 0) - Date.parse(a.updated_at || a.created_at || 0));
    conversationCount.textContent = String(roots.length);
    if (!roots.length) {
      conversationList.innerHTML = '<div class="conversation-list-empty">Your conversations will appear here.</div>';
      return;
    }
    conversationList.innerHTML = roots.slice(0, 100).map((task) => `
      <button class="conversation-history-item ${task.id === activeConversationID ? "active" : ""}" type="button" data-conversation-id="${esc(task.id)}" aria-current="${task.id === activeConversationID ? "page" : "false"}">
        <span class="conversation-history-title">${esc(task.objective || "Untitled task")}</span>
        <span class="conversation-history-meta"><span class="history-status-dot ${statusTone(task.status)}"></span><span>${esc(String(task.status || "unknown").replaceAll("_", " "))}</span><span>·</span><time>${esc(formatChatTime(task.updated_at || task.created_at))}</time></span>
      </button>`).join("");
  }

  function taskStatusText(task) {
    if (task.status === "awaiting_message") return "Waiting for an agent message";
    if (task.status === "awaiting_children") return "Waiting for delegated agents";
    if (task.status === "awaiting_verification") return "Ready for owner review";
    return String(task.status || "unknown").replaceAll("_", " ");
  }

  function chatTaskEntry(task, snapshot, agents, skills) {
    const parentTask = snapshot.tasks.find((item) => item.id === task.parent_task_id);
    const parentName = parentTask ? agentDisplay(parentTask.agent_id, agents) : "Parent Orchestrator";
    const assignedName = agentDisplay(task.agent_id, agents);
    const isParentTask = !task.parent_task_id;
    const rootAssignedWorker = isParentTask && task.agent_id && task.agent_id !== "parent-orchestrator";
    const criteria = asArray(task.acceptance_criteria);
    const profile = agents.find((item) => item.id === (task.agent_id || "parent-orchestrator"));
    const assignedSkills = isParentTask
      ? skills.filter((item) => item.security_status === "passed" && String(item.compatibility || "").startsWith("installed:"))
      : skills.filter((item) => item.security_status === "passed" && String(item.compatibility || "").startsWith("installed:") && asArray(profile?.skill_ids).includes(item.id));
    const skillRows = assignedSkills.map((skill) => {
      const source = safeWebURL(skill.source_url);
      const license = String(skill.compatibility || "").split(";license:")[1] || "license not recorded";
      return `<li><strong>${esc(skill.name)}</strong> · ${esc(license)} · <code>${esc(String(skill.commit_sha || "").slice(0, 12))}</code>${source ? ` · <a href="${esc(source)}" target="_blank" rel="noopener noreferrer">Pinned source</a>` : ""}</li>`;
    }).join("");
    const toolRows = asArray(profile?.tools).map((item) => `<li><code>${esc(item)}</code></li>`).join("");
    const memoryRows = asArray(profile?.memory_scopes).map((item) => `<li><code>${esc(item)}</code></li>`).join("");
    const configDetails = profile ? `<details class="chat-agent-config"><summary>Agent setup · ${esc(profile.model || "model not reported")}${assignedSkills.length ? ` · ${assignedSkills.length} skill${assignedSkills.length === 1 ? "" : "s"}` : ""}</summary><div class="chat-agent-config-grid"><div><span>Model</span><strong>${esc(profile.model || "Not reported")}</strong></div><div><span>LLM call budget</span><strong>${esc(profile.max_llm_calls || "Default")}</strong></div></div><div class="chat-agent-config-section"><strong>${isParentTask ? "Approved skills available to parent (not a claim they were all used)" : "Skills assigned to this specialist"}</strong>${skillRows ? `<ul>${skillRows}</ul>` : '<p class="muted">No installed skill is attached to this profile.</p>'}</div><div class="chat-agent-config-section"><strong>Allowed tools</strong>${toolRows ? `<ul class="chat-tool-list">${toolRows}</ul>` : '<p class="muted">Tool allowlist not reported.</p>'}</div><div class="chat-agent-config-section"><strong>Memory scopes</strong>${memoryRows ? `<ul class="chat-tool-list">${memoryRows}</ul>` : '<p class="muted">No memory scopes reported.</p>'}</div></details>` : "";
    const verificationControls = task.status === "awaiting_verification"
      ? `<div class="chat-inline-actions"><button class="action action-secondary chat-retry-verifier" data-id="${esc(task.id)}">Retry verifier</button><button class="action chat-verify-task" data-id="${esc(task.id)}">Accept result</button><button class="action action-secondary chat-reject-task" data-id="${esc(task.id)}">Reject result</button></div>`
      : "";
    return `<article class="chat-timeline-entry chat-task-entry ${isParentTask ? "chat-root-entry" : ""}">
      <span class="chat-timeline-marker task-marker" aria-hidden="true"></span>
      <div class="chat-entry-content">
        <div class="chat-entry-topline"><span class="chat-entry-type">${isParentTask ? "TASK STARTED" : "DELEGATED TASK"}</span><time>${esc(formatChatTime(task.created_at, true))}</time></div>
        <div class="chat-task-card">
          <div class="chat-task-head"><div class="chat-task-title-block"><strong>${rootAssignedWorker ? `Assigned to ${esc(assignedName)}` : isParentTask ? "Parent orchestrator" : `${esc(parentName)} assigned work`}</strong><p>${esc(task.objective || "Untitled task")}</p></div>${statusPill(task.status, taskStatusText(task))}</div>
          <div class="chat-task-meta">${isParentTask ? rootAssignedWorker ? "Direct assignment" : "Coordinator" : `Assigned to ${esc(assignedName)}`} · ${isParentTask ? "Root task" : `Depth ${Number(task.delegation_depth || 0)}`} · ${esc(task.id)}</div>
          ${!isParentTask && task.agent_id ? `<div class="chat-task-assignee">Working agent <strong>${esc(assignedName)}</strong>${agents.find((item) => item.id === task.agent_id)?.model ? `<span>${esc(agents.find((item) => item.id === task.agent_id).model)}</span>` : ""}</div>` : ""}
          ${criteria.length ? `<details class="chat-task-details"><summary>Acceptance criteria (${criteria.length})</summary><ul>${criteria.map((item) => `<li>${esc(item)}</li>`).join("")}</ul></details>` : ""}
          ${configDetails}${verificationControls}
        </div>
      </div>
    </article>`;
  }

  function chatParentStatusEntry(task, agents) {
    const assigned = task.agent_id && task.agent_id !== "parent-orchestrator"
      ? agentDisplay(task.agent_id, agents)
      : "Parent Orchestrator";
    const label = task.status === "running" ? "is working on your task"
      : task.status === "awaiting_children" ? "is waiting for delegated agents"
      : task.status === "awaiting_message" ? "is waiting for an agent reply"
      : task.status === "awaiting_verification" ? "has submitted work for review"
      : task.status === "completed" ? "has completed the task"
      : task.status === "failed" ? "could not complete the task"
      : `status: ${taskStatusText(task)}`;
    return `<article class="chat-timeline-entry chat-activity-entry chat-parent-status-entry"><span class="chat-timeline-marker task-marker"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>${esc(assigned)} · ${esc(label)}</strong><span>Current parent task state · ${esc(task.id)}</span></div><div class="chat-activity-meta">${statusPill(task.status, taskStatusText(task))}<time>${esc(formatChatTime(task.updated_at, true))}</time></div></div></div></article>`;
  }

  function chatParentSetupEntry(agents, skills, createdAt) {
    const profile = agents.find((item) => item.id === "parent-orchestrator");
    if (!profile) return "";
    const approvedSkills = skills.filter((item) => item.security_status === "passed" && String(item.compatibility || "").startsWith("installed:"));
    const skillRows = approvedSkills.map((skill) => {
      const source = safeWebURL(skill.source_url);
      return `<li><strong>${esc(skill.name)}</strong> · <code>${esc(String(skill.commit_sha || "").slice(0, 12))}</code>${source ? ` · <a href="${esc(source)}" target="_blank" rel="noopener noreferrer">Pinned source</a>` : ""}</li>`;
    }).join("");
    const tools = asArray(profile.tools).map((item) => `<li><code>${esc(item)}</code></li>`).join("");
    const scopes = asArray(profile.memory_scopes).map((item) => `<li><code>${esc(item)}</code></li>`).join("");
    return `<article class="chat-timeline-entry chat-activity-entry chat-parent-setup-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">PARENT ORCHESTRATOR CONFIGURATION</span><time>${esc(formatChatTime(createdAt, true))}</time></div><details class="chat-agent-config"><summary>Parent runtime · ${esc(profile.model || "Model not reported")} · ${approvedSkills.length} approved skill${approvedSkills.length === 1 ? "" : "s"} available</summary><div class="chat-agent-config-grid"><div><span>Model</span><strong>${esc(profile.model || "Not reported")}</strong></div><div><span>LLM call budget</span><strong>${esc(profile.max_llm_calls || "Default")}</strong></div></div><div class="chat-agent-config-section"><strong>Approved installed skills available to the parent (availability does not imply use)</strong>${skillRows ? `<ul>${skillRows}</ul>` : '<p class="muted">No approved installed skills are currently available.</p>'}</div><div class="chat-agent-config-section"><strong>Allowed tools</strong>${tools ? `<ul class="chat-tool-list">${tools}</ul>` : '<p class="muted">Tool allowlist not reported.</p>'}</div><div class="chat-agent-config-section"><strong>Memory scopes</strong>${scopes ? `<ul class="chat-tool-list">${scopes}</ul>` : '<p class="muted">No memory scopes reported.</p>'}</div></details></div></article>`;
  }

  function chatMessageEntry(message, snapshot, agents) {
    const sender = agentDisplay(message.sender_agent_id, agents);
    const recipient = agentDisplay(message.recipient_agent_id, agents);
    const task = snapshot.tasks.find((item) => item.id === message.task_id);
    const isParent = message.sender_agent_id === "parent-orchestrator" || (!message.sender_agent_id && !task?.agent_id);
    const kind = String(message.kind || "coordination").replaceAll("_", " ");
    const kindLabel = kind.toUpperCase();
    let messageContent = String(message.content || "");
    try { messageContent = JSON.stringify(JSON.parse(messageContent), null, 2); } catch (_) { /* plain-text coordination messages stay verbatim */ }
    return `<article class="chat-timeline-entry chat-message-entry ${isParent ? "from-parent" : "from-agent"}">
      <span class="chat-timeline-marker message-marker" aria-hidden="true"></span>
      <div class="chat-entry-content">
        <div class="chat-entry-topline"><span class="chat-entry-type">AGENT COMMUNICATION</span><time>${esc(formatChatTime(message.created_at, true))}</time></div>
        <div class="chat-message-card">
          <div class="chat-message-head"><div class="chat-avatar ${isParent ? "parent-avatar" : "agent-avatar"}">${isParent ? "P" : esc(sender.slice(0, 1).toUpperCase())}</div><div class="chat-message-identity"><strong>${esc(sender)}</strong><span>to ${esc(recipient)}</span></div><span class="chat-message-kind">${esc(kindLabel)}</span></div>
          <div class="chat-message-content">${esc(messageContent)}</div>
          <div class="chat-message-foot"><span>${esc(task?.objective || "Task update")}</span>${message.in_reply_to ? `<span>Reply · ${esc(message.in_reply_to.slice(0, 8))}</span>` : ""}<span>${esc(message.id)}</span></div>
        </div>
      </div>
    </article>`;
  }

  function chatOutputEntry(output, snapshot, agents) {
    const task = snapshot.tasks.find((item) => item.id === output.task_id);
    const author = agentDisplay(task?.agent_id, agents);
    return `<article class="chat-timeline-entry chat-output-entry">
      <span class="chat-timeline-marker output-marker" aria-hidden="true"></span>
      <div class="chat-entry-content">
        <div class="chat-entry-topline"><span class="chat-entry-type">SAVED TASK RESULT · ${esc(author)}</span><time>${esc(formatChatTime(output.updated_at || output.created_at, true))}</time></div>
        <div class="chat-output-card"><div class="chat-output-head"><strong>${esc(task?.objective || "Agent result")}</strong>${statusPill(task?.status || "completed")}</div><details><summary>Read full saved output</summary>${renderAgentOutput(output.content)}</details></div>
      </div>
    </article>`;
  }

  function chatActivityEntry(event, agents, snapshot, skills) {
    const actor = agentDisplay(event.agent_id || event.actor, agents, event.actor === "owner" ? "You" : "Parent Orchestrator");
    const action = String(event.action || "activity").replaceAll(".", " · ").replaceAll("_", " ");
    const decision = String(event.decision || "recorded").replaceAll("_", " ");
    const relatedTask = snapshot.tasks.find((item) => item.id === event.task_id);
    if (event.action === "execution.lease.created") {
      const label = event.agent_id === "parent-orchestrator" || !event.agent_id ? "Parent orchestrator started working" : `${actor} started working`;
      return `<article class="chat-timeline-entry chat-activity-entry chat-run-start-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>${esc(label)}</strong><span>${esc(relatedTask?.objective || "Task execution started")}</span><small>${esc(relatedTask?.id || event.task_id || "")}</small></div><div class="chat-activity-meta">${statusPill("running", "Running")}<time>${esc(formatChatTime(event.created_at, true))}</time></div></div></div></article>`;
    }
    if (event.action === "skill.discovery.completed") {
      let discovery = null;
      try { discovery = JSON.parse(event.result || "{}"); } catch (_) { /* display bounded plain audit summary below */ }
      const candidates = Array.isArray(discovery?.top_candidates) ? discovery.top_candidates : [];
      const candidateRows = candidates.map((candidate) => {
        const validRepo = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(String(candidate.repository || ""));
        const validCommit = /^[a-fA-F0-9]{40}$/.test(String(candidate.commit_sha || ""));
        const href = validRepo && validCommit ? safeWebURL(`https://github.com/${candidate.repository}/tree/${candidate.commit_sha}/${String(candidate.skill_path || "").split("/").map(encodeURIComponent).join("/")}`) : "";
        return `<li><strong>${esc(candidate.repository || "Repository unavailable")}</strong><span>${esc(candidate.skill_path || "SKILL.md path unavailable")} · ${esc(candidate.license || "license unknown")} · ${esc(candidate.stars || 0)} stars · score ${esc(candidate.score ?? "n/a")}</span>${href ? `<a href="${esc(href)}" target="_blank" rel="noopener noreferrer">Inspect pinned candidate</a>` : ""}</li>`;
      }).join("");
      return `<article class="chat-timeline-entry chat-activity-entry chat-skill-discovery-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">GITHUB SKILL DISCOVERY · ${esc(actor)}</span><time>${esc(formatChatTime(event.created_at, true))}</time></div><div class="chat-activity-card"><div class="chat-activity-card-head"><strong>Searching for relevant Agent Skills</strong>${statusPill("completed", "Search complete")}</div><p>${esc(discovery?.query || "Search details recorded by the orchestrator")}</p><div class="chat-task-meta">${esc(discovery?.candidate_count ?? "Unknown")} candidate${Number(discovery?.candidate_count) === 1 ? "" : "s"} discovered · popularity is a screening signal, not proof of quality</div>${candidateRows ? `<details open><summary>Top candidates inspected (${candidates.length})</summary><ol>${candidateRows}</ol></details>` : `<details><summary>Discovery details</summary><pre>${esc(event.result || "No candidate summary was recorded.")}</pre></details>`}</div></div></article>`;
    }
    if (event.action === "skill.install.failed") {
      return `<article class="chat-timeline-entry chat-activity-entry chat-tool-denied-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">SKILL INSTALLATION FAILED · ${esc(actor)}</span><time>${esc(formatChatTime(event.created_at, true))}</time></div><div class="chat-activity-card"><div class="chat-activity-card-head"><strong>${esc(event.resource || "GitHub skill")}</strong>${statusPill("error", "Failed")}</div><p>${esc(event.result || "The selected skill could not be installed.")}</p></div></div></article>`;
    }
    if (event.action === "skill.installed") {
      const skillID = String(event.resource || "").replace(/^skill:/, "");
      const skill = skills.find((item) => item.id === skillID);
      const source = safeWebURL(skill?.source_url);
      return `<article class="chat-timeline-entry chat-activity-entry chat-skill-install-entry"><span class="chat-timeline-marker output-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">SKILL INSTALLED · ${esc(actor)}</span><time>${esc(formatChatTime(event.created_at, true))}</time></div><div class="chat-activity-card"><div class="chat-activity-card-head"><strong>${esc(skill?.name || skillID || "Approved skill")}</strong>${statusPill("completed", "Installed")}</div><p>${source ? `<a href="${esc(source)}" target="_blank" rel="noopener noreferrer">Pinned GitHub source</a>` : esc(event.result || "Pinned skill installation recorded")}</p><div class="chat-task-meta">Commit ${esc(skill?.commit_sha || "not reported")} · SHA-256 ${esc(skill?.content_hash || "not reported")}</div></div></div></article>`;
    }
    if (event.action === "tool.authorized") {
      const matched = String(event.result || "").match(/^tool=([^ ]+)/);
      const toolName = matched ? matched[1] : "a permitted tool";
      return `<article class="chat-timeline-entry chat-activity-entry chat-tool-activity-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>${esc(actor)} · Authorized to use ${esc(toolName)}</strong><span>${esc(event.resource || "Authorized resource")}</span></div><div class="chat-activity-meta">${statusPill("allow", "Allowed")}<time>${esc(formatChatTime(event.created_at, true))}</time></div></div></div></article>`;
    }
    if (event.action === "tool.denied") {
      return `<article class="chat-timeline-entry chat-activity-entry chat-tool-denied-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>${esc(actor)} · Tool access denied</strong><span>${esc(event.resource || "Restricted capability")}</span><small>${esc(event.result || "The platform policy denied this operation.")}</small></div><div class="chat-activity-meta">${statusPill("denied", "Blocked")}<time>${esc(formatChatTime(event.created_at, true))}</time></div></div></div></article>`;
    }
    if (["research.search.completed", "research.search.failed", "research.page.opened", "research.page.open_failed"].includes(event.action)) {
      const isSearch = event.action.startsWith("research.search");
      const failed = event.decision === "error" || event.action.endsWith(".failed") || event.action.endsWith(".open_failed");
      const actionLabel = isSearch ? (failed ? "Search failed" : "Searched public sources") : (failed ? "Could not open source page" : "Opened a source page");
      return `<article class="chat-timeline-entry chat-activity-entry chat-research-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>${esc(actor)} · ${esc(actionLabel)}</strong><span>${esc(event.resource || "Public web")}</span><small>${esc(event.result || "Research activity recorded")}</small></div><div class="chat-activity-meta">${statusPill(failed ? "error" : (event.decision || "allow"), failed ? "Failed" : "Completed")}<time>${esc(formatChatTime(event.created_at, true))}</time></div></div></div></article>`;
    }
    const resource = String(event.resource || "");
    const skill = resource.startsWith("skill:") ? skills.find((item) => item.id === resource.slice(6)) : null;
    return `<article class="chat-timeline-entry chat-activity-entry"><span class="chat-timeline-marker activity-marker" aria-hidden="true"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>${esc(actor)} · ${esc(action)}</strong><span>${esc(skill ? `Skill ${skill.name}` : event.resource || event.result || "Execution activity recorded")}</span>${event.result && event.resource && !skill ? `<small>${esc(event.result)}</small>` : ""}</div><div class="chat-activity-meta">${statusPill(decision)}<time>${esc(formatChatTime(event.created_at, true))}</time></div></div></div></article>`;
  }

  function chatApprovalEntry(approval, agents) {
    const actions = approval.status === "pending" ? `<div class="chat-inline-actions"><button class="action chat-approval-approve" data-id="${esc(approval.id)}" data-tool="${esc(approval.tool)}" data-operation="${esc(approval.operation)}" data-agent="${esc(approval.agent_id)}" data-resources="${esc(asArray(approval.resources).join(", "))}">Approve exact action</button><button class="action action-secondary chat-approval-reject" data-id="${esc(approval.id)}">Reject</button><button class="action action-secondary chat-approval-changes" data-id="${esc(approval.id)}">Request changes</button></div>` : "";
    return `<article class="chat-timeline-entry chat-approval-entry"><span class="chat-timeline-marker approval-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">OWNER DECISION REQUIRED</span><time>${esc(formatChatTime(approval.created_at, true))}</time></div><div class="chat-approval-card"><div class="chat-approval-head"><strong>${esc(approval.tool)} · ${esc(approval.operation)}</strong>${statusPill(approval.status)}</div><p>${esc(approval.preview || "Review the exact action and scope before deciding.")}</p><div class="chat-task-meta">${esc(agentDisplay(approval.agent_id, agents))} · ${esc(approval.risk || "Risk not rated")} risk · ${esc(approval.id)}</div><details><summary>Inspect exact action details</summary><pre>${esc(JSON.stringify({ arguments: approval.arguments, resources: approval.resources, action_fingerprint: approval.action_fingerprint, expires_at: approval.expires_at }, null, 2))}</pre></details>${actions}</div></div></article>`;
  }

  function chatProposalEntry(proposal) {
    return `<article class="chat-timeline-entry chat-proposal-entry"><span class="chat-timeline-marker output-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">FILE CHANGE PROPOSAL</span><time>${esc(formatChatTime(proposal.created_at, true))}</time></div><div class="chat-output-card"><div class="chat-output-head"><strong>${esc(proposal.target_path)}</strong>${statusPill(proposal.status)}</div><div class="chat-task-meta">${esc(proposal.agent_id)} · ${esc(proposal.content_sha256)} · ${esc(proposal.id)}</div>${artifactEntry(proposal)}</div></div></article>`;
  }

  function chatClaimEntry(claim) {
    return `<article class="chat-timeline-entry chat-activity-entry"><span class="chat-timeline-marker activity-marker"></span><div class="chat-entry-content"><div class="chat-activity-row"><div class="chat-activity-icon"><span></span></div><div class="chat-activity-copy"><strong>Workspace file claimed · ${esc(claim.path)}</strong><span>${esc(claim.agent_id)} · ${esc(claim.status)} · expires ${esc(formatChatTime(claim.expires_at, true))}</span></div><div>${claim.status === "active" ? `<button class="action action-secondary release-claim" data-id="${esc(claim.id)}">Release claim</button>` : statusPill(claim.status)}</div></div></div></article>`;
  }

  function buildChatTimeline(snapshot, agents, skills) {
    const entries = [];
    const push = (at, key, html) => {
      entries.push({ at: Date.parse(at || 0) || 0, key, html });
    };
    push(snapshot.root_task.created_at, `!root:${snapshot.root_task.id}`, `<article class="chat-timeline-entry chat-user-entry"><span class="chat-timeline-marker user-marker"></span><div class="chat-entry-content"><div class="chat-entry-topline"><span class="chat-entry-type">YOUR TASK</span><time>${esc(formatChatTime(snapshot.root_task.created_at, true))}</time></div><div class="chat-user-bubble">${esc(snapshot.root_task.objective)}</div></div></article>`);
    push(snapshot.root_task.created_at, `parent-setup:${snapshot.root_task.id}`, chatParentSetupEntry(agents, skills, snapshot.root_task.created_at));
    push(snapshot.root_task.updated_at, `parent-status:${snapshot.root_task.id}`, chatParentStatusEntry(snapshot.root_task, agents));

    for (const task of snapshot.tasks.filter((item) => item.id !== snapshot.root_task.id)) {
      push(task.created_at, `task:${task.id}`, chatTaskEntry(task, snapshot, agents, skills));
    }
    for (const message of snapshot.messages) push(message.created_at, `message:${message.id}`, chatMessageEntry(message, snapshot, agents));
    for (const output of snapshot.outputs) push(output.updated_at || output.created_at, `output:${output.task_id}`, chatOutputEntry(output, snapshot, agents));

    const represented = new Set(["task.created", "task.delegated", "agent.message.sent", "task.agent_output"]);
    for (const event of snapshot.events) {
      if (represented.has(event.action)) continue;
      push(event.created_at, `event:${event.id}`, chatActivityEntry(event, agents, snapshot, skills));
    }
    for (const approval of snapshot.approvals) push(approval.created_at, `approval:${approval.id}`, chatApprovalEntry(approval, agents));
    for (const proposal of snapshot.proposals) push(proposal.created_at, `proposal:${proposal.id}`, chatProposalEntry(proposal));
    for (const claim of snapshot.file_claims) push(claim.created_at, `claim:${claim.id}`, chatClaimEntry(claim));
    entries.sort((a, b) => a.at - b.at || a.key.localeCompare(b.key));
    return entries.map((entry) => entry.html).join("");
  }

  function setSidebarOpen(open) {
    const mobile = window.matchMedia("(max-width: 760px)").matches;
    document.querySelector(".app-shell")?.classList.toggle(mobile ? "sidebar-open" : "sidebar-collapsed", mobile ? Boolean(open) : !open);
    if (sidebarBackdrop) sidebarBackdrop.hidden = !mobile || !open;
    if (sidebarToggle) {
      sidebarToggle.setAttribute("aria-expanded", String(Boolean(open)));
      sidebarToggle.setAttribute("aria-label", open ? "Close conversation sidebar" : "Open conversation sidebar");
    }
  }

  function closeSidebarOnMobile() {
    if (window.matchMedia("(max-width: 760px)").matches) setSidebarOpen(false);
  }

  function newConversation() {
    explicitNewConversation = true;
    rememberConversation("");
    setActiveView("chat");
    closeSidebarOnMobile();
    if (connected) void render("chat");
    else renderDisconnectedView();
  }

  async function sendChatTask() {
    const field = document.getElementById("chat-input");
    const button = document.getElementById("chat-send");
    const objective = String(field?.value || "").trim();
    if (!objective || !connected || !button) return;
    button.disabled = true;
    field.disabled = true;
    try {
      const task = await post("/api/tasks", { objective });
      field.value = "";
      rememberConversation(task.id);
      notify("Task sent to the parent orchestrator.", "success");
      await renderChat(false);
      document.getElementById("chat-transcript")?.scrollTo({ top: document.getElementById("chat-transcript").scrollHeight, behavior: "smooth" });
    } catch (error) {
      notify(error.message, "error");
      if (field) field.disabled = false;
      if (button) button.disabled = false;
      field?.focus();
    }
  }

  function bindChatActions() {
    const form = document.getElementById("chat-composer-form");
    const field = document.getElementById("chat-input");
    form?.addEventListener("submit", async (event) => {
      event.preventDefault();
      await sendChatTask();
    });
    field?.addEventListener("input", () => {
      field.style.height = "auto";
      field.style.height = `${Math.min(field.scrollHeight, 180)}px`;
      const button = document.getElementById("chat-send");
      if (button) button.disabled = !field.value.trim();
    });
    field?.addEventListener("keydown", (event) => {
      if (event.key === "Enter" && !event.shiftKey && !event.isComposing) {
        event.preventDefault();
        form?.requestSubmit();
      }
    });
    content.querySelectorAll("[data-prompt]").forEach((button) => button.addEventListener("click", () => {
      const input = document.getElementById("chat-input");
      if (!input) return;
      input.value = button.dataset.prompt || "";
      input.focus();
      input.dispatchEvent(new Event("input", { bubbles: true }));
    }));
    content.querySelectorAll(".chat-verify-task").forEach((button) => button.addEventListener("click", () => verifyTask(button.dataset.id, "accept")));
    content.querySelectorAll(".chat-reject-task").forEach((button) => button.addEventListener("click", () => verifyTask(button.dataset.id, "reject")));
    content.querySelectorAll(".chat-retry-verifier").forEach((button) => button.addEventListener("click", () => retryVerifier(button)));
    content.querySelectorAll(".chat-approval-approve").forEach((button) => button.addEventListener("click", async () => {
      const summary = `${button.dataset.tool} ${button.dataset.operation} for ${button.dataset.agent} on ${button.dataset.resources || "the listed scope"}`;
      if (await confirmOwner(`Approve this exact operation? ${summary}. Inspect its arguments before confirming.`, "Approve exact action")) {
        await decide(button.dataset.id, "approved");
      }
    }));
    content.querySelectorAll(".chat-approval-reject").forEach((button) => button.addEventListener("click", async () => {
      if (await confirmOwner("Reject this requested operation? It will remain blocked.", "Reject action")) await decide(button.dataset.id, "rejected");
    }));
    content.querySelectorAll(".chat-approval-changes").forEach((button) => button.addEventListener("click", async () => {
      const note = await promptOwner("Tell the agent what must change. The operation will remain unapproved.", "Changes required");
      if (note !== null && note.trim()) await decide(button.dataset.id, "changes", note.trim());
    }));
    content.querySelectorAll(".release-claim").forEach((button) => button.addEventListener("click", async () => {
      if (!await confirmOwner("Release this active file claim? The path will become available to other task work.", "Release claim")) return;
      button.disabled = true;
      try {
        await post(`/api/file-claims/${encodeURIComponent(button.dataset.id)}/release`, {});
        notify("File claim released.", "success");
        await render(activeView);
      } catch (error) { notify(error.message, "error"); button.disabled = false; }
    }));
    bindArtifactActions();
  }

  async function renderChat(poll = false) {
    if (!connected || activeView !== "chat") return;
    let generation = ++chatRenderGeneration;
    const previousInput = document.getElementById("chat-input");
    const draft = previousInput?.value || "";
    const wasFocused = previousInput && document.activeElement === previousInput;
    const selectionStart = previousInput?.selectionStart ?? draft.length;
    const selectionEnd = previousInput?.selectionEnd ?? draft.length;
    const previousTranscript = document.getElementById("chat-transcript");
    const wasNearBottom = !previousTranscript || previousTranscript.scrollHeight - previousTranscript.scrollTop - previousTranscript.clientHeight < 90;
    const previousScrollTop = previousTranscript?.scrollTop || 0;

    const [tasks, agents, skills] = await Promise.all([list("/api/tasks"), list("/api/agents"), list("/api/skills")]);
    if (generation !== chatRenderGeneration || activeView !== "chat") return;
    const roots = tasks.filter((task) => !task.parent_task_id);
    if (activeConversationID && !roots.some((task) => task.id === activeConversationID)) {
      rememberConversation("");
      generation = chatRenderGeneration;
    }
    if (!activeConversationID && roots.length) {
      const latest = [...roots].sort((a, b) => Date.parse(b.updated_at || b.created_at || 0) - Date.parse(a.updated_at || a.created_at || 0))[0];
      // Initial arrival reopens the most recently active conversation. The
      // explicit New conversation action clears this choice and stays blank.
      if (!poll && !explicitNewConversation) {
        rememberConversation(latest?.id || "");
        generation = chatRenderGeneration;
      }
    }
    explicitNewConversation = false;
    drawConversationHistory(tasks);

    let snapshot = null;
    const requestedConversationID = activeConversationID;
    if (requestedConversationID) {
      snapshot = await request(`/api/tasks/${encodeURIComponent(requestedConversationID)}/conversation`);
    }
    if (generation !== chatRenderGeneration || activeView !== "chat" || requestedConversationID !== activeConversationID) return;
    const fingerprint = JSON.stringify({ tasks, agents, skills, snapshot });
    if (poll && fingerprint === chatFingerprint) return;
    chatFingerprint = fingerprint;

    const currentTask = snapshot?.root_task || null;
    const currentStatus = currentTask ? taskStatusText(currentTask) : "Ready for your next task";
    const participantIDs = new Set((snapshot?.tasks || []).map((task) => task.agent_id).filter(Boolean));
    if (snapshot) participantIDs.add("parent-orchestrator");
    const transcript = snapshot ? buildChatTimeline(snapshot, agents, skills) : `
      <section class="chat-empty-state">
        <div class="chat-welcome-mark"><svg viewBox="0 0 48 48" fill="none" aria-hidden="true"><path d="M24 4 42 14v20L24 44 6 34V14L24 4Z" stroke="currentColor" stroke-width="1.5"/><path d="m15 30 9-14 9 14M18.5 24h11" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"/></svg></div>
        <span class="eyebrow">KAVACHFLOW · PARENT ORCHESTRATOR</span>
        <h2>What should we work on?</h2>
        <p>Describe the outcome. The parent orchestrator will plan the work, delegate to specialists, and keep the full team conversation here.</p>
        <div class="chat-suggestions"><button type="button" data-prompt="Research the latest developments in a topic and prepare a source-backed report.">Research and prepare a report</button><button type="button" data-prompt="Audit this project, identify the highest-priority issues, and propose a safe implementation plan.">Audit a project</button><button type="button" data-prompt="Build a solution for this requirement. Break the work into specialist tasks and report progress.">Build something with agents</button></div>
      </section>`;
    const taskCount = snapshot?.tasks?.length || 0;
    const activeCount = (snapshot?.tasks || []).filter((task) => ["queued", "running", "awaiting_message", "awaiting_children", "awaiting_verification"].includes(task.status)).length;
    const transcriptNotes = [
      snapshot?.messages_truncated ? "Showing the latest 5,000 stored agent messages for this task tree." : "",
      snapshot?.tasks_truncated ? "The task tree is larger than the 1,000-task display limit." : "",
      snapshot?.events_truncated ? "Showing the latest 5,000 activity events for this task tree." : "",
    ].filter(Boolean);
    const truncatedNote = transcriptNotes.length ? `<p class="chat-transcript-note">${transcriptNotes.map(esc).join(" ")}</p>` : "";
    const headerTitle = currentTask?.objective || "New conversation";
    content.innerHTML = `
      <section class="chat-shell" aria-label="Orchestrator conversation">
        <header class="chat-conversation-header">
          <div class="chat-conversation-title"><span class="chat-conversation-icon"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M4 5h16v11H9l-5 4V5Z"/></svg></span><div><strong>${esc(headerTitle)}</strong><span>${snapshot ? `${taskCount} task${taskCount === 1 ? "" : "s"} · ${participantIDs.size} agent${participantIDs.size === 1 ? "" : "s"} · ${esc(currentStatus)}` : "Send a message to start a new task"}</span></div></div>
          ${snapshot ? `<div class="chat-conversation-controls">${statusPill(currentTask.status, currentStatus)}<button class="chat-detail-toggle" id="chat-details-toggle" type="button" aria-expanded="false">Task details</button></div>` : ""}
        </header>
        ${snapshot ? `<section class="chat-task-overview" id="chat-task-overview" hidden><div><span>Root task</span><code>${esc(currentTask.id)}</code></div><div><span>Created</span><strong>${esc(formatChatTime(currentTask.created_at, true))}</strong></div><div><span>Updated</span><strong>${esc(formatChatTime(currentTask.updated_at, true))}</strong></div><div><span>Progress</span><strong>${activeCount} active · ${taskCount} total</strong></div><p>All entries below are persisted task, message, output, approval, and audit records. Model-internal reasoning is not exposed as conversation content.</p></section>` : ""}
        <div class="chat-transcript" id="chat-transcript" aria-live="polite" aria-relevant="additions text">${transcript}${truncatedNote}</div>
        <form class="chat-composer" id="chat-composer-form">
          <div class="chat-composer-frame"><textarea id="chat-input" name="objective" rows="1" maxlength="8000" placeholder="Message the parent orchestrator…" aria-label="Message the parent orchestrator" required></textarea><button id="chat-send" class="chat-send-button" type="submit" aria-label="Send task" disabled><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 19V5M5 12l7-7 7 7"/></svg></button></div>
          <div class="chat-composer-hint"><span>Enter to send · Shift + Enter for a new line</span><span>Parent orchestrator · Owner-controlled</span></div>
        </form>
      </section>`;
    const nextInput = document.getElementById("chat-input");
    if (nextInput) {
      nextInput.value = draft;
      nextInput.style.height = "auto";
      nextInput.style.height = `${Math.min(nextInput.scrollHeight, 180)}px`;
      const sendButton = document.getElementById("chat-send");
      if (sendButton) sendButton.disabled = !draft.trim();
      if (wasFocused) {
        nextInput.focus({ preventScroll: true });
        try { nextInput.setSelectionRange(selectionStart, selectionEnd); } catch (_) { /* selection unavailable */ }
      }
    }
    document.getElementById("chat-details-toggle")?.addEventListener("click", (event) => {
      const panel = document.getElementById("chat-task-overview");
      if (!panel) return;
      panel.hidden = !panel.hidden;
      event.currentTarget.setAttribute("aria-expanded", String(!panel.hidden));
    });
    bindChatActions();
    const nextTranscript = document.getElementById("chat-transcript");
    if (nextTranscript) {
      if (wasNearBottom) nextTranscript.scrollTop = nextTranscript.scrollHeight;
      else nextTranscript.scrollTop = previousScrollTop;
    }
    if (!poll) setConnected(true);
  }

  function startChatPolling() {
    if (chatPollTimer) window.clearInterval(chatPollTimer);
    chatPollTimer = window.setInterval(async () => {
      if (activeView !== "chat" || !connected || document.hidden || chatPollInFlight) return;
      chatPollInFlight = true;
      try { await renderChat(true); }
      catch (error) { if (error.status === 401) { connected = false; setConnected(false); renderDisconnectedView(); } }
      finally { chatPollInFlight = false; }
    }, 3500);
  }

  async function render(view) {
    setActiveView(view);
    hasUnsavedChanges = false;
    if (refreshButton) refreshButton.disabled = false;
    content.setAttribute("aria-busy", "true");
    try {
      if (view === "chat") {
        await renderChat(false);
        startChatPolling();
        setConnected(true);
        return;
      }
      if (chatPollTimer) window.clearInterval(chatPollTimer);
      chatPollTimer = 0;
      chatFingerprint = "";
      if (view === "overview") {
        const [overview, quota] = await Promise.all([
          request("/api/overview"),
          request("/api/quota").catch(() => ({})),
        ]);
        const data = {
          ...(overview && typeof overview === "object" ? overview : {}),
          agents: asArray(overview?.agents),
          tasks: asArray(overview?.tasks),
          approvals: asArray(overview?.approvals),
          capabilities: asArray(overview?.capabilities),
        };
        setConnected(true);
        const killActive = Boolean(data.global_kill_switch);
        const activeAgents = data.agents.filter((agent) => agent.status === "active").length;
        const runningTasks = data.tasks.filter((task) => ["queued", "running", "awaiting_verification", "awaiting_message"].includes(task.status)).length;
        const waitingForAgentReply = data.tasks.filter((task) => task.status === "awaiting_message").length;
        const pendingApprovalItems = data.approvals.filter((item) => item.status === "pending");
        const pendingApprovals = pendingApprovalItems.length;
        const awaitingOwnerReview = data.tasks.filter((task) => task.status === "awaiting_verification");
        const queuedTasks = data.tasks.filter((task) => ["queued", "awaiting_children"].includes(task.status)).length;
        const executingTasks = data.tasks.filter((task) => task.status === "running").length;
        const recentlyUpdatedTasks = [...data.tasks].sort((a, b) => Date.parse(b.updated_at || b.created_at || 0) - Date.parse(a.updated_at || a.created_at || 0)).slice(0, 4);
        const reviewRows = [
          ...awaitingOwnerReview.slice(0, 3).map((task) => `<div class="overview-attention-row"><div><strong>${esc(task.objective || task.id)}</strong><span class="muted">Task · ${esc(task.status)}</span></div><span class="pill warning">Review</span></div>`),
          ...pendingApprovalItems.slice(0, 3).map((item) => `<div class="overview-attention-row"><div><strong>${esc(item.tool)} · ${esc(item.operation)}</strong><span class="muted">Approval · ${esc(item.risk || "risk not rated")}</span></div><span class="pill warning">Decision</span></div>`),
        ].join("");
        const recentRows = recentlyUpdatedTasks.map((task) => `<div class="overview-attention-row"><div><strong>${esc(task.objective || task.id)}</strong><span class="muted">${esc(task.status)} · ${esc(task.agent_id || "parent orchestrator")}</span></div><span class="pill neutral">Task</span></div>`).join("");
        const quotaCards = Object.entries(quota || {}).map(([name, item]) => {
          const details = item && typeof item === "object" ? item : {};
          return `<article class="quota-item"><strong>${esc(name)}</strong><span>${esc(details.requests_today ?? details.used_today ?? "—")} requests today</span><span>${esc(details.requests_last_minute ?? "—")} requests / min</span><small>Limits: ${esc(details.rpm ?? "not set")} RPM · ${esc(details.tpm ?? "not set")} TPM · ${esc(details.rpd ?? "not set")} / day</small></article>`;
        }).join("");
        content.innerHTML = `<div class="grid">
          <div class="card">Agents<div class="metric">${data.agents.length}</div><small class="metric-note">${activeAgents} active</small></div>
          <div class="card">Tasks<div class="metric">${data.tasks.length}</div><small class="metric-note">${runningTasks} in progress or review</small></div>
          <div class="card">Pending approvals<div class="metric">${pendingApprovals}</div><small class="metric-note">Require your decision</small></div>
          <div class="card">Execution guard<div class="metric">${killActive ? "Stopped" : "Default deny"}</div><small class="metric-note">${killActive ? "Global kill switch active" : "No permission means no execution"}</small></div>
        </div>
        <div class="overview-ops-grid">
          <section class="card overview-panel" aria-labelledby="overview-attention-title">
            <div class="section-title-row"><div><span class="eyebrow">OWNER ACTIONS</span><h2 id="overview-attention-title">Needs your attention</h2></div><span class="pill ${awaitingOwnerReview.length || pendingApprovals ? "warning" : "neutral"}">${awaitingOwnerReview.length + pendingApprovals} items</span></div>
            ${reviewRows || '<div class="empty">Nothing is waiting for an owner decision.</div>'}
            <div class="overview-panel-actions"><button class="action action-secondary" type="button" data-view="tasks">Review task results</button><button class="action action-secondary" type="button" data-view="approvals">Open approvals</button></div>
          </section>
          <section class="card overview-panel" aria-labelledby="overview-pipeline-title">
            <div class="section-title-row"><div><span class="eyebrow">WORKFLOW RELATIONSHIPS</span><h2 id="overview-pipeline-title">Execution pipeline</h2></div><span class="pill neutral">Live task state</span></div>
            <ol class="workflow-steps">
              <li><span class="workflow-node">1</span><div><strong>Task intake</strong><span class="muted">Requests enter the parent orchestrator.</span></div><span class="workflow-count">${queuedTasks} waiting</span></li>
              <li><span class="workflow-node">2</span><div><strong>Agent execution</strong><span class="muted">The parent or scoped worker performs the task.</span></div><span class="workflow-count">${executingTasks} running</span></li>
              <li><span class="workflow-node">3</span><div><strong>Agent collaboration</strong><span class="muted">A task pauses until its matching peer reply arrives.</span></div><span class="workflow-count">${waitingForAgentReply} waiting for replies</span></li>
              <li><span class="workflow-node">4</span><div><strong>Independent verification</strong><span class="muted">Results are checked against acceptance criteria.</span></div><span class="workflow-count">${awaitingOwnerReview.length} for review</span></li>
              <li><span class="workflow-node">5</span><div><strong>Owner decisions</strong><span class="muted">You accept, reject, or request changes.</span></div><span class="workflow-count">${pendingApprovals} approvals</span></li>
            </ol>
            <div class="overview-panel-actions"><button class="action action-secondary" type="button" data-view="agents">Manage agents</button><button class="action action-secondary" type="button" data-view="artifacts">Inspect artifacts</button></div>
          </section>
        </div>
        ${recentRows ? `<section class="card overview-recent" aria-labelledby="overview-recent-title"><div class="section-title-row"><div><span class="eyebrow">LATEST WORK</span><h2 id="overview-recent-title">Recently updated tasks</h2></div><button class="action action-secondary" type="button" data-view="tasks">View all tasks</button></div>${recentRows}</section>` : ""}
        <div class="card overview-control"><div><span class="eyebrow">GLOBAL CONTROL</span><h2>Execution switch</h2><p class="muted">${killActive ? "New execution is blocked while the kill switch is active." : "The kill switch stops new execution and model requests."}</p></div><button class="action ${killActive ? "danger" : ""}" id="kill">${killActive ? "Resume execution" : "Stop all execution"}</button></div>
        <div class="card"><div class="section-title-row"><div><span class="eyebrow">USAGE GUARDRAILS</span><h2>Quota ledger</h2></div><span class="pill neutral">Estimated / reserved usage</span></div>
          <p class="muted">These counters enforce configured request and token limits. They are not provider invoices or reconciled actual token usage.</p>
          ${quotaCards ? `<div class="quota-grid">${quotaCards}</div>` : '<div class="empty">No quota projects are configured.</div>'}</div>
        <div class="card"><div class="section-title-row"><div><span class="eyebrow">RUNTIME OBSERVABILITY</span><h2>Service signals</h2></div><span class="pill neutral">Partial visibility</span></div><div class="runtime-signals"><div><span class="signal-dot signal-good"></span><strong>API</strong><span>Responding</span></div><div><span class="signal-dot signal-unknown"></span><strong>Database / Redis</strong><span>Not reported by overview API</span></div><div><span class="signal-dot signal-unknown"></span><strong>Worker consumers</strong><span>Not reported by overview API</span></div><div><span class="signal-dot signal-unknown"></span><strong>Outbox / queue lag</strong><span>Not reported by overview API</span></div></div><p class="muted">A reachable API does not prove that background workers are running. Full service and queue health requires a backend health endpoint.</p></div>
        <div class="card"><div class="section-title-row"><div><span class="eyebrow">CONTROL PLANE</span><h2>Available capabilities</h2></div><span class="pill neutral">${data.capabilities.length} registered</span></div><div class="capability-list">${data.capabilities.map((item) => `<span class="pill">${esc(item)}</span>`).join(" ")}</div></div>`;
        document.getElementById("kill").addEventListener("click", () => killSwitch(!killActive));
        return;
      }

      if (view === "approvals") {
        const items = await list("/api/approvals");
        content.innerHTML = `<div class="card approval-filterbar"><label>Find approvals<input id="approval-search" type="search" placeholder="Tool, operation, agent, task…"></label><label>Show<select id="approval-status-filter"><option value="all">All decisions</option><option value="pending">Pending</option><option value="approved">Approved</option><option value="rejected">Rejected</option><option value="changes">Changes requested</option></select></label></div>` + (items.length ? items.map((item) => {
          const args = JSON.stringify(item.arguments ?? {}, null, 2);
          const resources = Array.isArray(item.resources) ? item.resources : [];
          const controls = item.status === "pending"
            ? `<button class="action approve" data-id="${esc(item.id)}" data-tool="${esc(item.tool)}" data-operation="${esc(item.operation)}" data-resources="${esc(resources.join(", "))}">Approve exact action</button>
               <button class="action reject" data-id="${esc(item.id)}">Reject</button>
               <button class="action changes" data-id="${esc(item.id)}">Request changes</button>`
            : `<span class="pill">${esc(item.status)}</span>`;
          return `<article class="card approval-card" data-status="${esc(item.status)}" data-search="${esc([item.tool,item.operation,item.agent_id,item.task_id,item.preview,item.risk].join(" ").toLowerCase())}">
            <div class="row"><div><strong>${esc(item.tool)} · ${esc(item.operation)} · ${esc(item.risk)} risk</strong>
              <div class="muted">Agent ${esc(item.agent_id)} · Task ${esc(item.task_id)}</div>
              <p>${esc(item.preview)}</p></div><div>${controls}</div></div>
            <details><summary>Inspect exact action and scope</summary>
              <p><strong>Approval</strong>: ${esc(item.id)} · <strong>Policy version</strong>: ${esc(item.policy_version)}</p>
              <p><strong>Action fingerprint</strong>: <code>${esc(item.action_fingerprint)}</code></p>
              <p><strong>Resources</strong>: ${resources.length ? resources.map(esc).join(", ") : "none listed"}</p>
              <p><strong>Expires</strong>: ${esc(item.expires_at)}</p>
              <pre>${esc(args)}</pre>
            </details>
          </article>`;
        }).join("") : '<div class="card empty">No approvals</div>');
        document.querySelectorAll(".approve").forEach((button) => button.addEventListener("click", async () => {
          const description = `${button.dataset.tool} ${button.dataset.operation} on ${button.dataset.resources || "the listed scope"}`;
          if (await confirmOwner(`Approve this exact operation? ${description}. Review the action details and arguments in the card before continuing.`, "Approve exact action")) {
            void decide(button.dataset.id, "approved");
          }
        }));
        document.querySelectorAll(".reject").forEach((button) => button.addEventListener("click", () => decide(button.dataset.id, "rejected")));
        document.querySelectorAll(".changes").forEach((button) => button.addEventListener("click", async () => {
          const note = await promptOwner("Tell the agent what to change. The operation will remain unapproved.", "Changes required");
          if (note !== null && note.trim()) void decide(button.dataset.id, "changes", note.trim());
        }));
        setConnected(true);
        return;
      }

      if (view === "artifacts") {
        const firstPage = await request("/api/artifacts?limit=50");
        const rawFirstPage = await request("/api/sandbox-artifacts?limit=50");
        let proposals = asArray(firstPage.items);
        let proposalCursor = firstPage.next_cursor || "";
        let rawArtifacts = asArray(rawFirstPage.items);
        let rawCursor = rawFirstPage.next_cursor || "";
        const draw = () => {
          content.innerHTML = `<div class="card"><h2>Merge proposals</h2><p class="muted">Immutable proposed changes · owner access audited · previews are limited to small UTF-8 text files</p>${proposals.length ? proposals.map(artifactEntry).join("") : '<div class="empty">No proposed artifacts</div>'}${proposalCursor ? '<button class="action" id="proposal-load-more">Load more proposals</button>' : ""}</div>
            <div class="card"><h2>Sandbox outputs</h2><p class="muted">Raw files exported by isolated task sandboxes · content hashes are verified before owner download</p>${rawArtifacts.length ? rawArtifacts.map(sandboxArtifactEntry).join("") : '<div class="empty">No sandbox artifacts</div>'}${rawCursor ? '<button class="action" id="sandbox-artifact-load-more">Load more sandbox artifacts</button>' : ""}</div>`;
          bindArtifactActions();
          const moreProposals = document.getElementById("proposal-load-more");
          if (moreProposals) moreProposals.addEventListener("click", async () => {
            moreProposals.disabled = true;
            try {
              const next = await request(`/api/artifacts?limit=50&cursor=${encodeURIComponent(proposalCursor)}`);
              proposals = proposals.concat(asArray(next.items));
              proposalCursor = next.next_cursor || "";
              draw();
            } catch (error) { notify(error.message, "error"); moreProposals.disabled = false; }
          });
          const moreRaw = document.getElementById("sandbox-artifact-load-more");
          if (moreRaw) moreRaw.addEventListener("click", async () => {
            moreRaw.disabled = true;
            try {
              const next = await request(`/api/sandbox-artifacts?limit=50&cursor=${encodeURIComponent(rawCursor)}`);
              rawArtifacts = rawArtifacts.concat(asArray(next.items));
              rawCursor = next.next_cursor || "";
              draw();
            } catch (error) { notify(error.message, "error"); moreRaw.disabled = false; }
          });
        };
        draw();
        setConnected(true);
        return;
      }

      if (view === "tasks") {
        const [tasks, agents] = await Promise.all([list("/api/tasks"), list("/api/agents")]);
        const byID = new Map(tasks.map((task) => [task.id, task]));
        const roots = tasks.filter((task) => !task.parent_task_id)
          .sort((a, b) => Date.parse(b.updated_at || b.created_at || 0) - Date.parse(a.updated_at || a.created_at || 0));
        const descendantsFor = (rootID) => {
          const descendants = [];
          const seen = new Set([rootID]);
          for (let changed = true; changed;) {
            changed = false;
            for (const task of tasks) {
              if (seen.has(task.id) || !seen.has(task.parent_task_id)) continue;
              seen.add(task.id);
              descendants.push(task);
              changed = true;
            }
          }
          return descendants;
        };
        const cards = roots.map((root) => {
          const descendants = descendantsFor(root.id);
          const active = [root, ...descendants].filter((task) => ["queued", "running", "awaiting_message", "awaiting_children", "awaiting_verification"].includes(task.status)).length;
          const failures = [root, ...descendants].filter((task) => ["failed", "rejected"].includes(task.status)).length;
          const childRows = descendants.map((task) => {
            const parent = byID.get(task.parent_task_id);
            const assignedTo = agentDisplay(task.agent_id, agents);
            return `<div class="archive-child-row"><span class="archive-child-branch">↳</span><div class="archive-child-copy"><strong>${esc(task.objective || task.id)}</strong><span>${esc(assignedTo)} · ${esc(taskStatusText(task))}${parent?.objective ? ` · From ${esc(parent.objective)}` : ""}</span></div><span class="archive-child-depth">L${Number(task.delegation_depth || 0)}</span></div>`;
          }).join("");
          return `<article class="card archive-conversation-card" data-search="${esc([root.objective, root.status, ...descendants.map((task) => `${task.objective} ${task.status} ${task.agent_id}`)].join(" ").toLowerCase())}">
            <div class="archive-conversation-head"><div><span class="eyebrow">CONVERSATION · ${esc(formatChatTime(root.created_at, true))}</span><h2>${esc(root.objective || "Untitled task")}</h2><div class="muted">${esc(root.id)} · ${descendants.length} delegated task${descendants.length === 1 ? "" : "s"}</div></div>${statusPill(root.status, taskStatusText(root))}</div>
            <div class="archive-conversation-metrics"><span>${active} active / waiting</span><span>${failures} failed</span><span>${[root, ...descendants].length} total tasks</span></div>
            ${childRows ? `<details class="archive-child-details"><summary>Delegation tree (${descendants.length})</summary>${childRows}</details>` : '<p class="muted archive-no-children">No specialist tasks have been delegated yet.</p>'}
            <div class="archive-open-row"><button class="action open-task-conversation" data-id="${esc(root.id)}">Open full conversation</button><span class="muted">All activity and agent messages live in chat</span></div>
          </article>`;
        });
        content.innerHTML = `<div class="card archive-intro"><div><span class="eyebrow">CONVERSATION ARCHIVE</span><h2>Every task, one conversation</h2><p class="muted">Task creation, parent execution, delegation, agent-to-agent messages, owner decisions, and outputs are all handled in the chat workspace.</p></div><button class="action" id="archive-new-chat">New conversation</button></div>
          <div class="card archive-filter"><label>Find a conversation<input id="archive-search" type="search" placeholder="Search task objectives, agents, or status…"></label><span class="pill neutral">${roots.length} conversations</span></div>
          <div id="archive-conversation-list">${cards.length ? cards.join("") : '<div class="card empty">No conversations yet. Start one from the chat workspace.</div>'}</div>`;
        document.getElementById("archive-new-chat")?.addEventListener("click", newConversation);
        document.getElementById("archive-search")?.addEventListener("input", (event) => {
          const term = event.target.value.trim().toLowerCase();
          document.querySelectorAll(".archive-conversation-card").forEach((card) => { card.hidden = term && !card.dataset.search.includes(term); });
        });
        content.querySelectorAll(".open-task-conversation").forEach((button) => button.addEventListener("click", () => {
          rememberConversation(button.dataset.id);
          setActiveView("chat");
          void render("chat");
        }));
        setConnected(true);
        return;
      }

      if (view === "agents") {
        const [agents, skills, config] = await Promise.all([list("/api/agents"), list("/api/skills"), request("/api/config")]);
        const installedSkills = skills.filter((item) => item.security_status === "passed" && String(item.compatibility || "").startsWith("installed:"));
        const allowedWorkerModels = asArray(config?.allowed_worker_models);
        const defaultWorkerModel = config?.default_worker_model || allowedWorkerModels[0] || "gemini-3.5-flash-lite";
        const workerModelOptions = (selected) => allowedWorkerModels.map((model) => `<option value="${esc(model)}" ${model === selected ? "selected" : ""}>${esc(model)}</option>`).join("");
        content.innerHTML = `<div class="card"><div class="section-title-row"><div><span class="eyebrow">YOUR AGENT FLEET</span><h2>Register a reusable worker</h2></div><span class="pill neutral">Created paused</span></div><p class="muted">Parent-managed specialists are created automatically for each task. Create a reusable worker here only when you want to manage and assign one yourself. Parent and specialist model default: gemini-3.5-flash-lite.</p><form id="create-agent-form" class="form-grid">
          <label>Agent name<input name="name" required maxlength="120" placeholder="Research analyst"></label>
          <label>Model<select name="model" required>${workerModelOptions(defaultWorkerModel)}</select><span class="muted">Only deployment-allowed models are listed.</span></label>
          <label>Maximum model calls<select name="max_llm_calls" required>${callBudgetOptions(8)}</select></label>
          <label>Allowed tools<select name="tools" multiple size="5">${multiSelectOptions(workerToolOptions)}</select><span class="muted">Choose only the tools this reusable worker may call.</span></label>
          <label>Memory scopes<select name="memory_scopes" multiple size="3">${multiSelectOptions(workerMemoryScopeOptions, ["task-private"])}</select><span class="muted">Task-private scope is required for worker output. Workspace scope is optional.</span></label>
          <label class="form-span">Installed skills <select name="skill_ids" multiple size="4">${installedSkills.map((skill) => `<option value="${esc(skill.id)}">${esc(skill.name)} · ${esc(skill.version || "pinned")}</option>`).join("")}</select><span class="muted">Select up to 12 already installed skills. New task-specific skills are selected automatically by the parent.</span></label>
          <label class="form-span">Additional instructions<textarea name="instructions" maxlength="4000" placeholder="Describe the worker’s responsibilities and constraints."></textarea></label>
          <div class="form-span"><button class="action" type="submit">Create paused worker</button></div>
        </form></div>` + (agents.length ? agents.map((agent) => `<article class="card agent-card">
          <div class="row"><div><h2>${esc(agent.name)}</h2><div class="muted">${esc(agent.id)} · ${esc(agent.role)} · ${esc(agent.status)}</div></div>
            ${agent.role === "worker" ? `<div class="row-actions">${agent.status !== "revoked" ? `<button class="action agent-status" data-id="${esc(agent.id)}" data-status="${agent.status === "active" ? "paused" : "active"}">${agent.status === "active" ? "Pause" : "Activate"}</button><button class="action danger agent-revoke" data-id="${esc(agent.id)}">Revoke</button>` : `<button class="action agent-restore" data-id="${esc(agent.id)}">Restore</button>`}</div>` : ""}</div>
          <p>Profile version ${esc(agent.profile_version)} · ${esc(agent.max_llm_calls)} model calls${agent.managed_by_parent ? " · Task-specific specialist" : " · Reusable worker"}</p>
          <div class="agent-scopes"><span><strong>Tools</strong> ${esc((agent.tools || []).join(", ") || "None assigned")}</span><span><strong>Memory</strong> ${esc((agent.memory_scopes || []).join(", ") || "No extra scopes")}</span><span><strong>Skills</strong> ${esc((agent.skill_ids || []).map((id) => installedSkills.find((item) => item.id === id)?.name || id).join(", ") || "None selected")}</span></div>
          ${agent.role === "worker" ? `<details><summary>Edit worker profile</summary><form class="agent-profile-form" data-id="${esc(agent.id)}" data-version="${esc(agent.profile_version)}">
            <label>Model <select name="model" required>${workerModelOptions(agent.model)}</select></label>
            <label>Additional instructions <textarea name="instructions" maxlength="4000">${esc(agent.instructions || "")}</textarea></label>
            <label>Maximum model calls <select name="max_llm_calls" required>${callBudgetOptions(agent.max_llm_calls)}</select></label>
            <button class="action" type="submit" ${agent.status !== "paused" ? "disabled" : ""}>Save profile</button>
            ${agent.status !== "paused" ? '<p class="muted">Pause the worker before editing.</p>' : ""}
          </form></details>` : ""}
        </article>`).join("") : '<div class="card empty">No workers registered yet. Create your first worker above.</div>');
        document.getElementById("create-agent-form")?.addEventListener("submit", async (event) => {
          event.preventDefault();
          const fields = new FormData(event.currentTarget);
          try {
            const selectedSkills = Array.from(event.currentTarget.elements.namedItem("skill_ids").selectedOptions).map((option) => option.value);
            if (selectedSkills.length > 12) throw new Error("Select no more than 12 skills.");
            await post("/api/agents", { name: fields.get("name"), role: "worker", model: fields.get("model"), instructions: fields.get("instructions"), max_llm_calls: Number(fields.get("max_llm_calls")), tools: Array.from(event.currentTarget.elements.namedItem("tools").selectedOptions).map((option) => option.value), memory_scopes: Array.from(event.currentTarget.elements.namedItem("memory_scopes").selectedOptions).map((option) => option.value), skill_ids: selectedSkills });
            notify("Worker created in paused state.", "success");
            await render("agents");
          } catch (error) { notify(error.message, "error"); }
        });
        document.querySelectorAll(".agent-status").forEach((button) => button.addEventListener("click", async () => {
          try { await post(`/api/agents/${encodeURIComponent(button.dataset.id)}/status`, { status: button.dataset.status }); await render("agents"); }
          catch (error) { notify(error.message, "error"); }
        }));
        document.querySelectorAll(".agent-revoke").forEach((button) => button.addEventListener("click", async () => {
          if (!await confirmOwner("Revoke this worker’s execution authority? You can restore it later.", "Revoke worker")) return;
          try { await post(`/api/control/agents/${encodeURIComponent(button.dataset.id)}/revoke`, {}); notify("Worker revoked.", "success"); await render("agents"); }
          catch (error) { notify(error.message, "error"); }
        }));
        document.querySelectorAll(".agent-restore").forEach((button) => button.addEventListener("click", async () => {
          if (!await confirmOwner("Restore this worker’s authority? It will still need activation.", "Restore worker")) return;
          try { await post(`/api/control/agents/${encodeURIComponent(button.dataset.id)}/restore`, {}); notify("Worker restored. Review and activate it when ready.", "success"); await render("agents"); }
          catch (error) { notify(error.message, "error"); }
        }));
        document.querySelectorAll(".agent-profile-form").forEach((form) => form.addEventListener("submit", async (event) => {
          event.preventDefault();
          const fields = new FormData(form);
          try {
            await request(`/api/agents/${encodeURIComponent(form.dataset.id)}/profile`, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ expected_profile_version: Number(form.dataset.version), model: fields.get("model"), instructions: fields.get("instructions"), max_llm_calls: Number(fields.get("max_llm_calls")) }) });
            await render("agents");
          } catch (error) { notify(error.message, "error"); }
        }));
        setConnected(true);
        return;
      }

      if (view === "keys") {
        const keys = await list("/api/keys");
        content.innerHTML = `<div class="card"><div class="eyebrow">EXPERIMENTAL CREDENTIAL STORE</div><h2>Add provider credential</h2><div class="notice notice-warning"><strong>Important limitation:</strong> this vault is process-local and in-memory. Entries are lost when the API restarts, and the worker currently reads provider credentials from its environment rather than this screen. Saving a key here does not configure task execution.</div><p class="muted">Values are encrypted in memory and never returned to this page after submission.</p><form id="key-form"><label>Provider<select name="provider" required><option value="google-ai-studio">Google AI Studio · Gemini</option><option value="jina">Jina</option><option value="exa">Exa</option><option value="custom">Custom / other</option></select></label><label>Label <input name="label" maxlength="128" placeholder="Primary Gemini key"></label><label>API key <input name="value" type="password" required maxlength="4096" autocomplete="new-password"></label><button class="action" type="submit">Save credential (temporary)</button></form></div><div class="card"><h2>Credentials in this API process</h2>${keys.length ? keys.map((key) => `<article class="row"><div><strong>${esc(key.label || key.provider)}</strong><div class="muted">${esc(key.provider)} · ${esc(key.masked)} · added ${esc(key.created_at)}</div></div><button class="action danger delete-key" data-id="${esc(key.id)}">Delete</button></article>`).join("") : '<div class="empty">No API keys configured</div>'}</div>`;
        document.getElementById("key-form").addEventListener("submit", async (event) => {
          event.preventDefault();
          const fields = new FormData(event.currentTarget);
          try {
            await request("/api/keys", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ provider: fields.get("provider"), label: fields.get("label"), value: fields.get("value") }) });
            await render("keys");
          } catch (error) { notify(error.message, "error"); }
        });
        document.querySelectorAll(".delete-key").forEach((button) => button.addEventListener("click", async () => {
          if (!await confirmOwner("Delete this temporary API-process credential? It is not automatically connected to worker runtime credentials.", "Delete credential")) return;
          try { await request(`/api/keys/${encodeURIComponent(button.dataset.id)}`, { method: "DELETE" }); await render("keys"); }
          catch (error) { notify(error.message, "error"); }
        }));
        setConnected(true);
        return;
      }

      if (view === "memory") {
        const items = await list("/api/memory");
        content.innerHTML = `<div class="card"><div class="section-title-row"><div><span class="eyebrow">LONG-TERM CONTEXT</span><h2>Memory records</h2></div><button class="action action-secondary" id="memory-export">Export Markdown</button></div>
          <label>Find in memory<input id="memory-search" type="search" placeholder="Search content, provenance, scope…"></label>
          <div class="memory-list">${items.length ? items.map((item) => `<article class="memory-entry" data-search="${esc([item.content,item.scope,item.category,item.provenance,item.source_task].join(" ").toLowerCase())}">
            <div class="memory-entry-head"><div><strong>${esc(item.category || "Memory")}</strong><span class="pill neutral">${esc(item.scope)}</span></div><button class="action danger memory-delete" data-id="${esc(item.id)}">Delete</button></div>
            <p>${esc(item.content)}</p><div class="muted">${esc(item.status)} · confidence ${Number(item.confidence || 0).toFixed(2)} · v${esc(item.version)} · ${esc(item.creator)} · ${esc(item.updated_at)}</div>
            ${item.source_task ? `<div class="muted">Source task: ${esc(item.source_task)}</div>` : ""}${item.provenance ? `<details><summary>Provenance</summary><pre>${esc(item.provenance)}</pre></details>` : ""}
          </article>`).join("") : '<div class="empty">No memory records found.</div>'}</div></div>
          <div class="card"><span class="eyebrow">OWNER CURATED</span><h2>Add a memory</h2><p class="muted">Do not store passwords, API keys, access tokens, private keys, or recovery codes.</p><form id="memory-form" class="form-grid">
            <label>Scope<select name="scope"><option value="owner-global">Owner global</option><option value="workspace">Workspace</option><option value="project">Project</option><option value="parent-global">Parent global</option><option value="agent-private">Agent private</option></select></label>
            <label>Category<select name="category"><option value="fact">Fact</option><option value="preference">Preference</option><option value="instruction">Instruction</option><option value="episodic">Episodic</option><option value="decision">Decision</option></select></label>
            <label class="form-span">Content<textarea name="content" required maxlength="12000" placeholder="Record useful context for future task execution."></textarea></label>
            <label>Confidence (0–1)<input name="confidence" type="number" min="0" max="1" step="0.05" value="0.8"></label>
            <div class="form-span"><button class="action" type="submit">Save memory</button></div>
          </form></div>`;
        document.getElementById("memory-search").addEventListener("input", (event) => {
          const term = event.target.value.trim().toLowerCase();
          document.querySelectorAll(".memory-entry").forEach((entry) => { entry.hidden = term && !entry.dataset.search.includes(term); });
        });
        document.getElementById("memory-export").addEventListener("click", async () => {
          try {
            const response = await fetch("/api/memory/export", { credentials: "same-origin", cache: "no-store" });
            if (!response.ok) throw new Error(`Export failed (${response.status})`);
            downloadText("kavachflow-memory.md", await response.text(), "text/markdown;charset=utf-8");
          } catch (error) { notify(error.message, "error"); }
        });
        document.getElementById("memory-form").addEventListener("submit", async (event) => {
          event.preventDefault(); const fields = new FormData(event.currentTarget);
          try { await post("/api/memory", { scope: fields.get("scope"), category: fields.get("category"), content: fields.get("content"), confidence: Number(fields.get("confidence")) }); notify("Memory saved.", "success"); await render("memory"); }
          catch (error) { notify(error.message, "error"); }
        });
        document.querySelectorAll(".memory-delete").forEach((button) => button.addEventListener("click", async () => {
          if (!await confirmOwner("Delete this memory record? The deletion is audited.", "Delete memory")) return;
          try { await request(`/api/memory/${encodeURIComponent(button.dataset.id)}`, { method: "DELETE" }); notify("Memory deleted.", "success"); await render("memory"); }
          catch (error) { notify(error.message, "error"); }
        }));
        setConnected(true); return;
      }

      if (view === "skills") {
        const items = await list("/api/skills");
        const installed = items.filter((item) => item.security_status === "passed" && String(item.compatibility || "").startsWith("installed:"));
        const pending = items.filter((item) => !installed.includes(item));
        content.innerHTML = `<div class="card"><span class="eyebrow">AUTONOMOUS SKILL CATALOGUE</span><h2>Installed Agent Skills</h2><p class="muted">The parent orchestrator researches candidate skills, scores their GitHub provenance and metadata, pins immutable commits, downloads and pattern-scans selected packages, and attaches them to task-specific specialists. Skill scripts are never executed on the host, and skills cannot grant tool permissions. A passing static scan is a limited heuristic, not a security certification.</p><div class="metric-row"><div><strong>${installed.length}</strong><span>Installed packages</span></div><div><strong>${pending.length}</strong><span>Other registry records</span></div></div></div>
          ${installed.length ? installed.map((item) => `<article class="card skill-entry"><div class="section-title-row"><div><strong>${esc(item.name || "Unnamed skill")}</strong><div class="muted">${esc(item.version || "Pinned commit")}</div></div><span class="pill">Pattern scan passed</span></div><p class="muted">${esc(item.source_url)}</p><div class="muted">Commit ${esc(item.commit_sha)}</div><div class="muted">Content SHA-256 ${esc(item.content_hash)}</div><div class="muted">Installed package ${esc(String(item.compatibility).slice("installed:".length).split(";")[0])} · License ${esc((String(item.compatibility).split("license:")[1] || "unspecified"))}</div></article>`).join("") : '<div class="card empty">No skills have been installed yet. Submit a task through the parent orchestrator to trigger discovery and selection.</div>'}
          ${pending.length ? `<div class="card"><h3>Pending / manual records</h3><p class="muted">These records are not installed and cannot be attached to specialist runtimes.</p>${pending.map((item) => `<div class="skill-entry"><strong>${esc(item.name || "Unnamed skill")}</strong><div class="muted">${esc(item.security_status || "unknown")} · ${esc(item.source_url || "No source")}</div></div>`).join("")}</div>` : ""}
          <details class="card"><summary>Register a skill source manually</summary><p class="muted">Optional fallback only. Manual registration records provenance for owner review; it does not download, scan, install, or activate the skill.</p><form id="skill-form" class="form-grid">
            <label>Skill name<input name="name" required maxlength="64" pattern="[a-z0-9]+(-[a-z0-9]+)*" placeholder="frontend-design"></label>
            <label>Version<input name="version" required maxlength="128" placeholder="Commit tag or version"></label>
            <label class="form-span">GitHub source URL<input name="source_url" type="url" required maxlength="2048" placeholder="https://github.com/owner/repository/tree/commit/path"></label>
            <label>Commit SHA<input name="commit_sha" required minlength="40" maxlength="40" pattern="[a-fA-F0-9]{40}" placeholder="40-character commit SHA"></label>
            <label>Content SHA-256<input name="content_hash" required minlength="64" maxlength="64" pattern="[a-fA-F0-9]{64}" placeholder="64-character SHA-256"></label>
            <div class="form-span"><button class="action action-secondary" type="submit">Register pending source</button></div>
          </form></details>`;
        document.getElementById("skill-form")?.addEventListener("submit", async (event) => {
          event.preventDefault();
          const fields = new FormData(event.currentTarget);
          const sourceURL = safeWebURL(fields.get("source_url"));
          const commitSHA = String(fields.get("commit_sha") || "").trim();
          const contentHash = String(fields.get("content_hash") || "").trim();
          if (!sourceURL || !sourceURL.startsWith("https://github.com/") || !/^[a-fA-F0-9]{40}$/.test(commitSHA) || !/^[a-fA-F0-9]{64}$/.test(contentHash)) {
            notify("Use a GitHub HTTPS source, a full 40-character commit SHA, and a 64-character SHA-256.", "error"); return;
          }
          try {
            await post("/api/skills", { name: fields.get("name"), source_url: sourceURL, commit_sha: commitSHA, content_hash: contentHash, version: fields.get("version"), security_status: "pending", compatibility: "manual-registration-only" });
            notify("Skill source registered as pending. It is not installed or available to workers.", "success"); await render("skills");
          } catch (error) { notify(error.message, "error"); }
        });
        setConnected(true); return;
      }

      if (view === "permissions") {
        const [items, agents, tasks] = await Promise.all([list("/api/permissions"), list("/api/agents"), list("/api/tasks")]);
        content.innerHTML = `<div class="card"><span class="eyebrow">DEFAULT-DENY POLICY</span><h2>Add a permission rule</h2><div class="notice notice-warning">A permission grants a narrowly scoped capability. Deny rules take precedence over allows; approval-required grants still pause for owner approval. Keep resources exact and avoid broad wildcards.</div>
          <form id="permission-form" class="form-grid">
            <label>Agent<select name="agent_id" required>${agents.map((agent) => `<option value="${esc(agent.id)}">${esc(agent.name)} · ${esc(agent.role)}</option>`).join("")}</select></label>
            <label>Effect<select name="effect"><option value="deny">Deny</option><option value="allow">Allow</option></select></label>
            <label>Tool<select name="tool" id="permission-tool" required>${Object.keys(permissionToolOperations).map((tool) => `<option value="${esc(tool)}">${esc(tool)}</option>`).join("")}</select></label>
            <label>Resource<input name="resource" list="permission-resource-options" required maxlength="512" placeholder="Choose a suggestion or enter an exact scope"><datalist id="permission-resource-options">${["public-web", "github-skills", ...tasks.map((task) => `task:${task.id}`), ...agents.map((agent) => `agent:${agent.id}`)].map((value) => `<option value="${esc(value)}"></option>`).join("")}</datalist><span class="muted">Examples: public-web, github-skills, task ID, agent ID, or exact project resource.</span></label>
            <label>Operation<select name="operation" id="permission-operation" required><option value="read">read</option></select></label>
            <label class="checkbox-label"><input name="approval_required" type="checkbox"> Require owner approval</label>
            <div class="form-span"><button class="action" type="submit">Save policy rule</button></div>
          </form></div>
          <div class="card"><div class="section-title-row"><div><span class="eyebrow">EXPLICIT POLICY</span><h2>Configured rules</h2></div><span class="pill neutral">${items.length} rules</span></div>
          ${items.length ? `<div class="table-wrap"><table><thead><tr><th>Agent</th><th>Tool</th><th>Resource</th><th>Operation</th><th>Effect</th><th>Owner approval</th></tr></thead><tbody>${items.map((item) => `<tr><td>${esc(item.agent_id)}</td><td>${esc(item.tool)}</td><td>${esc(item.resource)}</td><td>${esc(item.operation)}</td><td><span class="pill ${item.effect === "deny" ? "danger" : ""}">${esc(item.effect)}</span></td><td>${item.approval_required ? "Required" : "Not required"}</td></tr>`).join("")}</tbody></table></div>` : '<div class="empty">No explicit rules. Unmatched actions remain denied.</div>'}</div>`;
        const permissionToolSelect = document.getElementById("permission-tool");
        const permissionOperationSelect = document.getElementById("permission-operation");
        const syncPermissionOperations = () => {
          const operations = permissionToolOperations[permissionToolSelect.value] || [];
          permissionOperationSelect.innerHTML = operations.map((operation) => `<option value="${esc(operation)}">${esc(operation)}</option>`).join("");
        };
        permissionToolSelect.addEventListener("change", syncPermissionOperations);
        syncPermissionOperations();
        document.getElementById("permission-form").addEventListener("submit", async (event) => {
          event.preventDefault(); const fields = new FormData(event.currentTarget);
          try { await post("/api/permissions", { agent_id: fields.get("agent_id"), effect: fields.get("effect"), tool: fields.get("tool"), resource: fields.get("resource"), operation: fields.get("operation"), approval_required: fields.get("approval_required") === "on" }); notify("Permission rule saved.", "success"); await render("permissions"); }
          catch (error) { notify(error.message, "error"); }
        });
        setConnected(true); return;
      }

      if (view === "research") {
        const [items, providers] = await Promise.all([
          list("/api/web/evidence?limit=100"),
          list("/api/capabilities").catch(() => []),
        ]);
        const providerCards = providers.length ? providers.map((provider) => {
          const state = provider.kind === "router"
            ? provider.available ? "diagnostic passed" : "diagnostic unavailable"
            : provider.available ? "available" : provider.configured ? "unavailable" : "not configured";
          return `<article class="provider-entry"><div class="section-title-row"><strong>${esc(provider.name)}</strong><span class="pill ${provider.available ? "" : "warning"}">${esc(state)}</span></div><div class="muted">${esc(provider.kind)} · ${esc(provider.message || "No provider diagnostics supplied")}</div></article>`;
        }).join("") : '<div class="empty">Provider health is not available from this API instance.</div>';
        content.innerHTML = `<div class="card"><div class="section-title-row"><div><span class="eyebrow">LIVE RESEARCH</span><h2>Search the web</h2></div><span class="pill neutral">Provider-routed</span></div>
          <p class="muted">Search uses the configured providers and quota guardrails. Retained snippets and extracted passages are automatically added to the evidence library when the provider returns text.</p>
          <form id="research-search-form" class="form-grid">
            <label class="form-span">Research query<input name="query" required maxlength="2000" placeholder="What do you need to investigate?"></label>
            <label>Maximum results<select name="max_results"><option value="5">5 results</option><option value="10">10 results</option><option value="20">20 results</option></select></label>
            <label>Limit to domains<input name="domains" placeholder="example.com, docs.example.org"></label>
            <div class="form-span"><button class="action" type="submit">Search providers</button></div>
          </form>
          <div id="research-results" class="research-results" aria-live="polite"></div></div>
          <div class="card"><div class="section-title-row"><div><span class="eyebrow">PAGE EXTRACTION</span><h2>Fetch a page</h2></div></div><p class="muted">Fetch extracts readable content from a public HTTP(S) page and saves it as evidence for later verification.</p>
            <form id="research-fetch-form" class="form-grid"><label class="form-span">Page URL<input name="url" type="url" required maxlength="2048" placeholder="https://example.com/article"></label><div class="form-span"><button class="action action-secondary" type="submit">Fetch page content</button></div></form><div id="research-fetch-result" class="research-fetch-result" aria-live="polite"></div>
          </div>
          <div class="card"><div class="section-title-row"><div><span class="eyebrow">PROVIDER STATUS</span><h2>Research providers</h2></div><span class="pill neutral">${providers.length} reported</span></div>${providerCards}</div>
          <div class="card"><span class="eyebrow">MANUAL SOURCE CAPTURE</span><h2>Add evidence manually</h2>
            <form id="evidence-form" class="form-grid">
              <label class="form-span">Source URL<input name="url" type="url" required maxlength="2048" placeholder="https://…"></label>
              <label>Title<input name="title" maxlength="512" placeholder="Source title"></label>
              <label>Provider<select name="provider"><option value="manual">manual</option><option value="exa-mcp">exa-mcp</option><option value="jina-search">jina-search</option><option value="jina-reader">jina-reader</option><option value="agent-reach">agent-reach</option><option value="gemini-search-grounding/gemini-2.5-flash-lite">Gemini Search grounding · 2.5 Flash-Lite</option></select></label>
              <label class="form-span">Search query<input name="query" maxlength="2000" placeholder="What question led to this source?"></label>
              <label class="form-span">Retained passage<textarea name="passage" required maxlength="24000" placeholder="Paste the exact passage retained as evidence."></textarea></label>
              <div class="form-span"><button class="action" type="submit">Save evidence source</button></div>
            </form></div>
          <div class="card"><div class="section-title-row"><div><span class="eyebrow">AUDITABLE SOURCE REGISTER</span><h2>Evidence library</h2></div><span class="pill neutral">${items.length} sources</span></div>
          ${items.length ? items.map((item) => `<article class="evidence-entry"><div class="section-title-row"><strong>${esc(item.title || item.url)}</strong><button class="action danger evidence-delete" data-id="${esc(item.id)}">Delete</button></div><a href="${esc(item.url)}" target="_blank" rel="noopener noreferrer">${esc(item.url)}</a><div class="muted">${esc(item.provider || "unknown provider")} · ${esc(item.retrieved_at)} · ${esc(item.content_hash)}</div>${item.query ? `<div class="muted">Query: ${esc(item.query)}</div>` : ""}<p>${esc(item.passage)}</p><form class="evidence-verify-form" data-id="${esc(item.id)}"><label>Claim to verify<input name="claim" required maxlength="2000" placeholder="Enter a factual claim supported by this passage"></label><button class="action action-secondary" type="submit">Check claim support</button><output class="verification-output" aria-live="polite"></output></form></article>`).join("") : '<div class="empty">No evidence sources stored yet. Search or fetch a page to begin building your research history.</div>'}</div>`;
        const renderFetchResult = (target, result) => {
          target.innerHTML = `<div class="notice"><strong>Fetched with ${esc(result.provider)}</strong><div class="muted">${esc(result.url)} · SHA-256 ${esc(result.content_hash)} · ${esc(result.content_type || "content type not supplied")}</div></div><pre class="research-content-preview">${esc(result.content)}</pre>`;
        };
        const fetchPage = async (url, target, button) => {
          const safeURL = safeWebURL(url);
          if (!safeURL || !target) {
            if (target) target.innerHTML = '<div class="notice notice-warning">Enter a valid public HTTP(S) URL.</div>';
            return;
          }
          if (button) button.disabled = true;
          target.innerHTML = '<p class="muted">Fetching and retaining page content…</p>';
          try {
            const result = await post("/api/web/fetch", { url: safeURL });
            renderFetchResult(target, result);
            notify("Page content fetched and retained as evidence.", "success");
          } catch (error) {
            target.innerHTML = `<div class="notice notice-warning">${esc(error.message)}</div>`;
          } finally { if (button) button.disabled = false; }
        };
        document.getElementById("research-search-form").addEventListener("submit", async (event) => {
          event.preventDefault();
          const form = event.currentTarget;
          const fields = new FormData(form);
          const button = form.querySelector("button[type=submit]");
          const target = document.getElementById("research-results");
          button.disabled = true;
          target.innerHTML = '<p class="muted">Searching configured providers…</p>';
          try {
            const result = await post("/api/web/search", { query: fields.get("query"), max_results: Number(fields.get("max_results")), domains: splitValues(fields.get("domains")) });
            const results = asArray(result?.results);
            target.innerHTML = `<div class="section-title-row"><strong>${results.length} results</strong><span class="muted">${esc(result.provider)} · ${esc(result.retrieved_at)}</span></div>${results.length ? results.map((item) => {
              const sourceURL = safeWebURL(item.url);
              return `<article class="research-result"><div class="section-title-row"><div><strong>${esc(item.title || sourceURL || "Untitled result")}</strong><div class="muted">${esc(item.domain || item.provider || "Source")}${item.published_at ? ` · Published ${esc(item.published_at)}` : ""}</div></div>${item.citation_id ? `<span class="pill neutral">${esc(item.citation_id)}</span>` : ""}</div>${sourceURL ? `<a href="${esc(sourceURL)}" target="_blank" rel="noopener noreferrer">${esc(sourceURL)}</a>` : ""}<p>${esc(item.extracted_text || item.snippet || "No excerpt returned")}</p>${sourceURL ? `<div class="row-actions"><button class="action action-secondary research-fetch-result-button" data-url="${esc(sourceURL)}">Fetch full page</button></div>` : ""}<div class="research-result-fetch" aria-live="polite"></div></article>`;
            }).join("") : '<div class="empty">No results returned by the configured providers.</div>'}`;
            document.querySelectorAll(".research-fetch-result-button").forEach((fetchButton) => fetchButton.addEventListener("click", () => fetchPage(fetchButton.dataset.url, fetchButton.closest(".research-result")?.querySelector(".research-result-fetch"), fetchButton)));
            notify("Research search completed.", "success");
          } catch (error) { target.innerHTML = `<div class="notice notice-warning">${esc(error.message)}</div>`; }
          finally { button.disabled = false; }
        });
        document.getElementById("research-fetch-form").addEventListener("submit", async (event) => {
          event.preventDefault();
          const url = new FormData(event.currentTarget).get("url");
          await fetchPage(url, document.getElementById("research-fetch-result"), event.currentTarget.querySelector("button[type=submit]"));
        });
        document.getElementById("evidence-form").addEventListener("submit", async (event) => {
          event.preventDefault(); const fields = new FormData(event.currentTarget);
          try { await post("/api/web/evidence", { url: fields.get("url"), title: fields.get("title"), provider: fields.get("provider"), query: fields.get("query"), passage: fields.get("passage") }); notify("Evidence source saved.", "success"); await render("research"); }
          catch (error) { notify(error.message, "error"); }
        });
        document.querySelectorAll(".evidence-verify-form").forEach((form) => form.addEventListener("submit", async (event) => {
          event.preventDefault(); const button = form.querySelector("button[type=submit]"); const output = form.querySelector("output"); button.disabled = true; output.textContent = "Checking…";
          try { const result = await post(`/api/web/evidence/${encodeURIComponent(form.dataset.id)}/verify`, { claim: new FormData(form).get("claim") }); output.textContent = result.supported ? "Supported by the retained passage." : "Not supported by the retained passage."; output.className = `verification-output ${result.supported ? "is-supported" : "is-unsupported"}`; }
          catch (error) { output.textContent = error.message; output.className = "verification-output is-unsupported"; }
          finally { button.disabled = false; }
        }));
        document.querySelectorAll(".evidence-delete").forEach((button) => button.addEventListener("click", async () => {
          if (!await confirmOwner("Delete this evidence source? The action is audited.", "Delete evidence")) return;
          try { await request(`/api/web/evidence/${encodeURIComponent(button.dataset.id)}`, { method: "DELETE" }); notify("Evidence source deleted.", "success"); await render("research"); }
          catch (error) { notify(error.message, "error"); }
        }));
        setConnected(true); return;
      }

      if (view === "audit") {
        const items = await list("/api/audit");
        content.innerHTML = `<div class="card"><div class="section-title-row"><div><span class="eyebrow">IMMUTABLE DECISION HISTORY</span><h2>Audit events</h2></div><span class="pill neutral">${items.length} events</span></div><label>Filter activity<input id="audit-filter" type="search" placeholder="Action, actor, resource, result…"></label>
          ${items.length ? `<div class="table-wrap"><table><thead><tr><th>Time</th><th>Action</th><th>Actor</th><th>Agent / task</th><th>Decision</th><th>Result</th><th>Resource</th></tr></thead><tbody id="audit-rows">${items.map((item) => `<tr data-search="${esc([item.action,item.actor,item.resource,item.result,item.decision,item.agent_id,item.task_id].join(" ").toLowerCase())}"><td>${esc(item.created_at)}</td><td>${esc(item.action)}</td><td>${esc(item.actor)}</td><td>${esc([item.agent_id,item.task_id].filter(Boolean).join(" / ") || "—")}</td><td>${esc(item.decision)}</td><td>${esc(item.result)}</td><td>${esc(item.resource || "—")}</td></tr>`).join("")}</tbody></table></div>` : '<div class="empty">No audit events recorded yet.</div>'}</div>`;
        document.getElementById("audit-filter").addEventListener("input", (event) => {
          const term = event.target.value.trim().toLowerCase();
          document.querySelectorAll("#audit-rows tr").forEach((row) => { row.hidden = term && !row.dataset.search.includes(term); });
        });
        setConnected(true); return;
      }

      content.innerHTML = `<div class="card"><h2>View not available</h2><p class="muted">This screen does not have a matching backend API or a complete frontend implementation yet.</p></div>`;
      setConnected(true);
    } catch (error) {
      if (error.status === 401 || error.status === 403) setConnected(false);
      content.innerHTML = `<div class="card"><span class="eyebrow">${error.status === 401 || error.status === 403 ? "OWNER SESSION REQUIRED" : "REQUEST FAILED"}</span><h2>${error.status === 401 || error.status === 403 ? "Reconnect your owner session" : "This view could not be loaded"}</h2><p class="muted">${esc(error.message)}</p><button class="action" id="retry-view">Try again</button></div>`;
      document.getElementById("retry-view")?.addEventListener("click", () => render(view));
    } finally {
      content.setAttribute("aria-busy", "false");
      enhanceRenderedContent();
      if (refreshButton && !refreshButton.hidden) {
        refreshButton.disabled = hasUnsavedChanges;
        refreshButton.title = hasUnsavedChanges ? "Submit or discard your edits before refreshing" : "Refresh current view";
        refreshButton.setAttribute("aria-label", hasUnsavedChanges ? "Refresh unavailable while the form has unsaved edits" : "Refresh current view");
      }
    }
  }

  async function post(path, body) {
    return request(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  }

  async function killSwitch(enabled) {
    const prompt = enabled
      ? "Stop all new execution and model requests?"
      : "Resume execution for the platform? Confirm that the incident or maintenance condition is resolved.";
    if (!await confirmOwner(prompt, enabled ? "Stop execution" : "Resume execution")) return;
    try {
      await post("/api/control/kill-switch", { enabled });
      await render("overview");
    } catch (error) {
      notify(error.message, "error");
    }
  }

  async function decide(id, action, note = "") {
    try {
      await post(`/api/approvals/${encodeURIComponent(id)}/decision`, { action, note });
      await render(activeView);
    } catch (error) {
      notify(error.message, "error");
    }
  }

  async function downloadArtifact(id, filename) {
    try {
      const response = await fetch(`/api/merge-proposals/${encodeURIComponent(id)}/artifact`, { credentials: "same-origin", cache: "no-store" });
      if (!response.ok) throw new Error(`Artifact download failed (${response.status})`);
      const blob = await response.blob();
      const url = URL.createObjectURL(blob);
      const link = document.createElement("a");
      link.href = url;
      link.download = filename || "artifact";
      link.click();
      URL.revokeObjectURL(url);
    } catch (error) {
      notify(error.message, "error");
    }
  }

  async function previewArtifact(button) {
    const target = button.closest(".artifact-entry")?.querySelector(".artifact-preview");
    if (!target) return;
    button.disabled = true;
    try {
      const preview = await request(`/api/merge-proposals/${encodeURIComponent(button.dataset.id)}/preview`);
      const heading = document.createElement("p");
      heading.className = "muted";
      heading.textContent = `${preview.path} · SHA-256 ${preview.sha256}`;
      const pre = document.createElement("pre");
      pre.className = "artifact-preview-content";
      pre.textContent = preview.content;
      target.replaceChildren(heading, pre);
      target.hidden = false;
    } catch (error) {
      notify(error.message, "error");
    } finally {
      button.disabled = false;
    }
  }

  async function verifyTask(id, decision) {
    if (decision === "accept" && !await confirmOwner("Accept this result? The verifier report is advisory; review the worker output before confirming.", "Accept result")) return;
    const note = decision === "reject" ? await promptOwner("Why are you rejecting this result? The agent may use this note when retrying.", "Reason for rejection") : "";
    if (decision === "reject" && note === null) return;
    try {
      await post(`/api/tasks/${encodeURIComponent(id)}/verification`, { decision, note: note || "" });
      await render(activeView);
    } catch (error) {
      notify(error.message, "error");
    }
  }

  async function retryVerifier(button) {
    if (!await confirmOwner("Queue a verifier-only retry using the saved worker output? Worker tools will not run again.", "Retry verifier")) return;
    button.disabled = true;
    try {
      await post(`/api/tasks/${encodeURIComponent(button.dataset.id)}/verification/retry`, {});
      await render(activeView);
    } catch (error) {
      notify(error.message, "error");
      button.disabled = false;
    }
  }

  connectButton.addEventListener("click", () => {
    document.getElementById("owner-username")?.focus();
  });

  disconnectButton.addEventListener("click", async () => {
    try {
      await request("/api/session/logout", { method: "POST" });
      csrfToken = "";
      connected = false;
      if (chatPollTimer) window.clearInterval(chatPollTimer);
      chatPollTimer = 0;
      setConnected(false);
      renderDisconnectedView();
    } catch (error) {
      notify(`Sign out could not be confirmed: ${error.message}`);
    }
  });

  content.addEventListener("input", (event) => {
    if (!event.target.closest("form") || event.target.closest("#chat-composer-form") || !refreshButton || refreshButton.hidden) return;
    hasUnsavedChanges = true;
    refreshButton.disabled = true;
    refreshButton.title = "Submit or discard your edits before refreshing";
    refreshButton.setAttribute("aria-label", "Refresh unavailable while the form has unsaved edits");
  });
  content.addEventListener("change", (event) => {
    if (!event.target.closest("form") || event.target.closest("#chat-composer-form") || !refreshButton || refreshButton.hidden) return;
    hasUnsavedChanges = true;
    refreshButton.disabled = true;
    refreshButton.title = "Submit or discard your edits before refreshing";
    refreshButton.setAttribute("aria-label", "Refresh unavailable while the form has unsaved edits");
  });
  window.addEventListener("beforeunload", (event) => {
    if (!hasUnsavedChanges) return;
    event.preventDefault();
    event.returnValue = "";
  });
  refreshButton?.addEventListener("click", async () => {
    if (refreshButton.disabled) {
      notify("Submit or discard your edits before refreshing this view.", "info");
      return;
    }
    refreshButton.disabled = true;
    refreshButton.setAttribute("aria-busy", "true");
    try { await render(activeView); }
    finally { refreshButton.removeAttribute("aria-busy"); refreshButton.disabled = hasUnsavedChanges; }
  });

  document.getElementById("sidebar-new-chat")?.addEventListener("click", newConversation);
  document.getElementById("new-chat-topbar")?.addEventListener("click", newConversation);
  sidebarToggle?.addEventListener("click", () => {
    const mobile = window.matchMedia("(max-width: 760px)").matches;
    const isOpen = mobile ? sidebar?.classList.contains("sidebar-open") : !document.querySelector(".app-shell")?.classList.contains("sidebar-collapsed");
    setSidebarOpen(!isOpen);
  });
  sidebarBackdrop?.addEventListener("click", () => setSidebarOpen(false));
  conversationList?.addEventListener("click", (event) => {
    const item = event.target.closest("[data-conversation-id]");
    if (!item) return;
    explicitNewConversation = false;
    rememberConversation(item.dataset.conversationId);
    setActiveView("chat");
    closeSidebarOnMobile();
    if (connected) void render("chat");
  });
  document.addEventListener("keydown", (event) => {
    if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
      event.preventDefault();
      newConversation();
    }
  });

  document.addEventListener("click", async (event) => {
    const button = event.target.closest("[data-view]");
    if (!button) return;
    const link = button.closest("a[href]");
    if (link && (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button === 1)) return;
    event.preventDefault();
    const view = button.dataset.view;
    if (!viewMeta[view]) return;
    if (view !== activeView && hasUnsavedChanges && !await confirmOwner("This form has unsaved edits. Discard them and leave this view?", "Discard edits")) return;
    hasUnsavedChanges = false;
    setActiveView(view);
    closeSidebarOnMobile();
    focusPageHeading();
    if (connected) void render(view);
    else renderDisconnectedView();
  });

  window.addEventListener("popstate", () => {
    const candidate = window.location.pathname.replace(/^\//, "") || "chat";
    const view = viewMeta[candidate] ? candidate : "chat";
    if (hasUnsavedChanges && !window.confirm("This form has unsaved edits. Discard them and leave this view?")) {
      const currentPath = activeView === "chat" ? "/" : `/${activeView}`;
      window.history.pushState({ view: activeView }, "", currentPath);
      return;
    }
    hasUnsavedChanges = false;
    setActiveView(view);
    focusPageHeading();
    if (connected) void render(view); else renderDisconnectedView();
  });
  const initialCandidate = window.location.pathname.replace(/^\//, "") || "chat";
  const initialView = viewMeta[initialCandidate] ? initialCandidate : "chat";
  setConnected(false);
  setActiveView(initialView);
  renderDisconnectedView();
  fetch("/api/session", { credentials: "same-origin", cache: "no-store" })
    .then((response) => response.ok ? response.json() : { authenticated: false })
    .then((session) => {
      if (!session.authenticated) return;
      csrfToken = session.csrf_token;
      connected = true;
      setConnected(true);
      void render(initialView);
    })
    .catch(() => { setConnected(false); renderDisconnectedView(); });
})();
