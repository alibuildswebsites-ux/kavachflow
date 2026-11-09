(() => {
  const content = document.getElementById("content");
  const title = document.getElementById("title");
  const status = document.getElementById("status");
  const disconnectButton = document.getElementById("disconnect");
  let csrfToken = "";
  let connected = false;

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
    if (!response.ok) throw new Error(`Request failed (${response.status})`);
    return response.status === 204 ? null : response.json();
  }

  function esc(value) {
    return String(value ?? "").replace(/[&<>"']/g, (char) => ({
      "&": "&amp;", "<": "&lt;", ">": "&gt;", "\"": "&quot;", "'": "&#39;",
    })[char]);
  }

  function table(items, fields) {
    if (!items.length) return '<div class="empty">No records yet</div>';
    const heading = fields.map((field) => `<th>${esc(field)}</th>`).join("");
    const body = items.map((item) => `<tr>${fields.map((field) => `<td>${esc(item[field])}</td>`).join("")}</tr>`).join("");
    return `<table><thead><tr>${heading}</tr></thead><tbody>${body}</tbody></table>`;
  }

  function setConnected(value) {
    connected = value;
    status.textContent = value ? "connected" : "disconnected";
    status.className = value ? "pill" : "pill danger";
    disconnectButton.hidden = !value;
  }

  async function render(view) {
    title.textContent = view === "research" ? "Web Research" : view[0].toUpperCase() + view.slice(1);
    try {
      if (view === "overview") {
        const data = await request("/api/overview");
        setConnected(true);
        const killActive = Boolean(data.global_kill_switch);
        content.innerHTML = `<div class="grid">
          <div class="card">Agents<div class="metric">${data.agents.length}</div></div>
          <div class="card">Tasks<div class="metric">${data.tasks.length}</div></div>
          <div class="card">Pending approvals<div class="metric">${data.approvals.filter((item) => item.status === "pending").length}</div></div>
          <div class="card">Safety<div class="metric">Default deny</div></div>
        </div><div class="section card"><h2>Capabilities</h2><div class="row">${data.capabilities.map((item) => `<span class="pill">${esc(item)}</span>`).join(" ")}</div>
          <p>Global kill switch: <strong>${killActive ? "ACTIVE · execution stopped" : "inactive"}</strong></p>
          <p><button class="action ${killActive ? "danger" : ""}" id="kill">${killActive ? "Resume execution" : "Activate global kill switch"}</button></p></div>`;
        document.getElementById("kill").addEventListener("click", () => killSwitch(!killActive));
        return;
      }

      if (view === "approvals") {
        const items = await request("/api/approvals");
        content.innerHTML = items.length ? items.map((item) => {
          const args = JSON.stringify(item.arguments ?? {}, null, 2);
          const resources = Array.isArray(item.resources) ? item.resources : [];
          const controls = item.status === "pending"
            ? `<button class="action approve" data-id="${esc(item.id)}" data-tool="${esc(item.tool)}" data-operation="${esc(item.operation)}" data-resources="${esc(resources.join(", "))}">Approve exact action</button>
               <button class="action reject" data-id="${esc(item.id)}">Reject</button>
               <button class="action changes" data-id="${esc(item.id)}">Request changes</button>`
            : `<span class="pill">${esc(item.status)}</span>`;
          return `<article class="card approval-card">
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
        }).join("") : '<div class="card empty">No approvals</div>';
        document.querySelectorAll(".approve").forEach((button) => button.addEventListener("click", () => {
          const description = `${button.dataset.tool} ${button.dataset.operation} on ${button.dataset.resources || "the listed scope"}`;
          if (window.confirm(`Approve this exact operation?\n\n${description}\n\nReview the action details and arguments in the card before continuing.`)) {
            void decide(button.dataset.id, "approved");
          }
        }));
        document.querySelectorAll(".reject").forEach((button) => button.addEventListener("click", () => decide(button.dataset.id, "rejected")));
        document.querySelectorAll(".changes").forEach((button) => button.addEventListener("click", () => {
          const note = window.prompt("Tell the agent what to change. The operation will remain unapproved.");
          if (note !== null && note.trim()) void decide(button.dataset.id, "changes", note.trim());
        }));
        setConnected(true);
        return;
      }

      const data = await request(view === "research" ? "/api/capabilities" : `/api/${view}`);
      const items = Array.isArray(data) ? data : Object.entries(data).map(([key, value]) => ({ project: key, ...value }));
      const fields = items.length ? Object.keys(items[0]).filter((key) => typeof items[0][key] !== "object").slice(0, 6) : [];
      content.innerHTML = `<div class="card">${table(items, fields)}</div>`;
      setConnected(true);
    } catch (error) {
      setConnected(false);
      content.innerHTML = `<div class="card"><h2>Unavailable</h2><p class="muted">${esc(error.message)}</p></div>`;
    }
  }

  async function post(path, body) {
    return request(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) });
  }

  async function killSwitch(enabled) {
    const prompt = enabled
      ? "Stop all new execution and model requests?"
      : "Resume execution for the platform? Confirm that the incident or maintenance condition is resolved.";
    if (!window.confirm(prompt)) return;
    try {
      await post("/api/control/kill-switch", { enabled });
      await render("overview");
    } catch (error) {
      window.alert(error.message);
    }
  }

  async function decide(id, action, note = "") {
    try {
      await post(`/api/approvals/${encodeURIComponent(id)}/decision`, { action, note });
      await render("approvals");
    } catch (error) {
      window.alert(error.message);
    }
  }

  document.getElementById("auth").addEventListener("submit", async (event) => {
    event.preventDefault();
    window.location.assign("/api/session/login");
  });

  disconnectButton.addEventListener("click", async () => {
    try {
      await request("/api/session/logout", { method: "POST" });
      csrfToken = "";
      connected = false;
      content.replaceChildren();
      setConnected(false);
    } catch (error) {
      window.alert(`Sign out could not be confirmed: ${error.message}`);
    }
  });

  document.querySelectorAll(".nav button").forEach((button) => button.addEventListener("click", () => {
    document.querySelectorAll(".nav button").forEach((item) => item.classList.remove("active"));
    button.classList.add("active");
    if (connected) void render(button.dataset.view);
    else content.innerHTML = '<div class="card"><p class="muted">Connect with the owner token to load this view.</p></div>';
  }));

  setConnected(false);
  fetch("/api/session", { credentials: "same-origin", cache: "no-store" })
    .then((response) => response.ok ? response.json() : { authenticated: false })
    .then((session) => {
      if (!session.authenticated) return;
      csrfToken = session.csrf_token;
      connected = true;
      setConnected(true);
      void render("overview");
    })
    .catch(() => setConnected(false));
})();
