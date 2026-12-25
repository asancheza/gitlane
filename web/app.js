import {labels, latestRun, summary, matches, escapeHTML as esc, safeURL, duration, demoState, targets, can} from "./model.js";

const $ = selector => document.querySelector(selector);
const demo = new URLSearchParams(location.search).get("demo") === "1";
let state = demo ? demoState() : {projects: [], runs: [], allowDeploy: false};
let view = "overview";
let token = "";
let pending = null;
let selectedRun = null;
let loading = false;
let connected = false;
const titles = {overview: ["Overview", "Every commit has a destination. See the whole journey."], applications: ["Applications", "Git-backed desired state. Explicit delivery boundaries."], runs: ["Pipeline runs", "Durable execution history, from checkout to verified rollout."], resources: ["Resources", "The inventory of your latest successful deployments. Not a live cluster listing."], audit: ["Audit trail", "Durable records of identities, approvals and operator decisions."]};

function statusHTML(status) {
  return `<span class="status ${esc(status)}"><span class="status-dot"></span>${esc(labels[status] ?? status)}</span>`;
}
function ago(date) {
  const seconds = Math.max(0, Math.floor((Date.now() - new Date(date).getTime()) / 1000));
  return seconds < 60 ? "just now" : seconds < 3600 ? `${Math.floor(seconds / 60)}m ago` : `${Math.floor(seconds / 3600)}h ago`;
}
function projectName(id) { return state.projects.find(project => project.id === id)?.name ?? id; }
function actions(project, environment) {
  const busy = state.runs.some(run => run.status === "running");
  const disabled = busy || (!demo && !connected) || !can(state.identity?.role, "operate");
  const writesDisabled = disabled || !state.allowDeploy;
  const envs = targets(project);
  const index = envs.findIndex(env => env.name === environment.name);
  const source = index > 0 ? state.runs.find(run => run.projectId === project.id && run.environment === envs[index - 1].name && run.status === "succeeded" && run.artifact && !["plan", "drift"].includes(run.action)) : null;
  const attrs = `data-project="${esc(project.id)}" data-environment="${esc(environment.name)}"`;
  return `<div class="row-actions"><button data-action="plan" ${attrs} ${disabled ? "disabled" : ""}>Plan</button>${index === 0 ? `<button class="pipeline" data-action="pipeline" ${attrs} ${writesDisabled ? "disabled" : ""}>&#9655; Pipeline</button>` : `<button class="pipeline" data-action="promote" ${attrs} data-source="${esc(source?.id ?? "")}" ${writesDisabled || !source ? "disabled" : ""}>Promote</button>`}<button data-action="drift" ${attrs} ${disabled ? "disabled" : ""}>Drift</button><button data-action="reconcile" ${attrs} ${writesDisabled ? "disabled" : ""}>Reconcile</button></div>`;
}
function empty(message = "No matching results", detail = "Try another search or status filter.") {
  return `<div class="empty"><strong>${esc(message)}</strong><p>${esc(detail)}</p>${!demo && !connected ? '<button data-connect>Connect engine</button><br><a href="?demo=1">Explore the offline demo &#8594;</a>' : ""}</div>`;
}
function applicationTable(projects) {
  if (!projects.length) return empty();
  return `<div class="table-wrap"><table><thead><tr><th>Application</th><th>Latest delivery</th><th>Repository / branch</th><th>Namespace</th><th>Revision</th><th>Actions</th></tr></thead><tbody>${projects.map(project => {
    return targets(project).filter(env => matches({...project, namespace: env.namespace, environment: env.name}, $("#search").value, $("#status-filter").value, latestRun(state.runs, project.id, env.name)?.status ?? "idle")).map(environment => {
    const run = latestRun(state.runs, project.id, environment.name);
    const drift = state.drift?.find(item => item.projectId === project.id && item.environment === environment.name);
    return `<tr><td><div class="app-name"><span class="app-avatar">${esc(project.name.slice(0, 1))}</span><div><strong>${esc(project.name)}</strong><small>${esc(environment.name)} ${environment.requireApproval ? "&middot; Approval required" : ""}</small></div></div></td><td>${statusHTML(run?.status ?? "idle")}<br><span class="muted">${esc(drift ? labels[drift.status] ?? drift.status : "Drift not inspected")}</span></td><td><a class="repo-link" href="${esc(safeURL(project.repository))}" target="_blank" rel="noreferrer">${esc(project.repository.replace("https://github.com/", ""))}</a><br><span class="branch">&#8997; ${esc(project.ref)}</span></td><td><span class="tag">${esc(environment.namespace)}</span></td><td>${run ? `<button class="text-button mono" data-inspect="${esc(run.id)}">${esc(run.revision?.slice(0, 7) || "pending")}</button>` : '<span class="mono">-</span>'}</td><td>${actions(project, environment)}</td></tr>`;
  }).join(""); }).join("")}</tbody></table></div>`;
}
function runTable(runs) {
  if (!runs.length) return empty("No runs to display", "Start a plan or pipeline from Applications.");
  return `<div class="table-wrap"><table><thead><tr><th>Run</th><th>Application / environment</th><th>Status</th><th>Action / phase</th><th>Revision</th><th>Duration</th><th>Started</th></tr></thead><tbody>${runs.map(run => `<tr><td><button class="text-button mono" data-inspect="${esc(run.id)}">${esc(run.id)}</button></td><td>${esc(projectName(run.projectId))}<br><span class="muted">${esc(run.environment ?? "default")}</span></td><td>${statusHTML(run.status)}</td><td>${esc(run.action)} <span class="muted">/ ${esc(run.phase)}</span></td><td><code>${esc(run.revision?.slice(0, 7) || "pending")}</code></td><td class="muted">${esc(duration(run))}</td><td class="muted">${esc(ago(run.startedAt))}</td></tr>`).join("")}</tbody></table></div>`;
}
function render() {
  const search = $("#search").value;
  const status = $("#status-filter").value;
  const metrics = summary(state.projects, state.runs);
  const stats = [
    ["Applications", metrics.applications, "Configured Git repositories", "&#9671;"],
    ["Delivered", metrics.deployed, "Latest run succeeded", "&#10003;"],
    ["Active runs", metrics.running, "Serialized execution", "&#8644;"],
    ["Run success rate", metrics.successRate === null ? "-" : `${metrics.successRate}%`, `${metrics.finished} completed runs, including plans`, "&#8599;"],
  ];
  $("#stats").innerHTML = stats.map(([label, value, detail, icon]) => `<div class="stat"><div class="stat-label">${label}<span>${icon}</span></div><div class="stat-value">${value}</div><div class="stat-detail">${detail}</div></div>`).join("");
  $("#title").textContent = titles[view][0];
  $("#page-label").textContent = titles[view][0];
  $("#subtitle").textContent = titles[view][1];
  $("#overview-intro").hidden = view !== "overview";
  $("#recent-section").hidden = view !== "overview";
  $("#stats").hidden = view !== "overview";
  document.querySelectorAll(".nav-item").forEach(item => item.classList.toggle("active", item.dataset.view === view));
  const projects = state.projects.filter(project => targets(project).some(env => matches({...project, namespace: env.namespace, environment: env.name}, search, status, latestRun(state.runs, project.id, env.name)?.status ?? "idle")));
  const runs = state.runs.filter(run => matches({...run, application: projectName(run.projectId)}, search, status, run.status));
  let content;
  let count;
  if (!demo && !connected && !state.projects.length) {
    content = empty("Your delivery workspace starts here", "Connect your Gitlane engine to load configured applications and durable execution history. No cluster is contacted before you connect.");
    count = 0;
  } else if (view === "audit") {
    const events = (state.audit ?? []).filter(event => matches(event, search, "all", ""));
    count = events.length;
    content = events.length ? `<div class="table-wrap"><table><thead><tr><th>Time</th><th>Identity</th><th>Action</th><th>Target</th><th>Result</th></tr></thead><tbody>${events.slice().reverse().map(event => `<tr><td class="mono">${esc(new Date(event.at).toLocaleString())}</td><td>${esc(event.actor)}</td><td>${esc(event.action)}</td><td class="mono">${esc(event.target)}</td><td>${esc(event.result)}</td></tr>`).join("")}</tbody></table></div>` : empty("No audit events", "Operator decisions will appear here.");
  } else if (view === "runs") {
    content = runTable(runs); count = runs.length;
  } else if (view === "resources") {
    const resources = state.projects.flatMap(project => targets(project).flatMap(env => {
      const run = state.runs.find(run => run.projectId === project.id && (run.environment ?? "default") === env.name && run.status === "succeeded" && !["plan", "drift"].includes(run.action));
      return (run?.resources ?? []).map(resource => ({...resource, project: project.name, revision: run.revision, status: "succeeded"}));
    })).filter(resource => matches(resource, search, status, resource.status));
    count = resources.length;
    content = resources.length ? `<div class="table-wrap"><table><thead><tr><th>Resource</th><th>Kind</th><th>Namespace</th><th>Application</th><th>Applied revision</th></tr></thead><tbody>${resources.map(resource => `<tr><td>${esc(resource.name)}</td><td><span class="tag">${esc(resource.kind)}</span></td><td class="mono">${esc(resource.namespace)}</td><td>${esc(resource.project)}</td><td class="mono">${esc(resource.revision.slice(0, 7))}</td></tr>`).join("")}</tbody></table></div>` : empty("No successful deployment inventory", "Plans and failed runs do not establish a successful deployment.");
  } else {
    content = applicationTable(projects); count = projects.reduce((total, project) => total + targets(project).filter(env => matches({...project, namespace: env.namespace, environment: env.name}, search, status, latestRun(state.runs, project.id, env.name)?.status ?? "idle")).length, 0);
  }
  $("#section-title").textContent = view === "overview" ? "Applications" : titles[view][0];
  $("#section-count").textContent = count;
  $("#content").innerHTML = content;
  $("#recent").innerHTML = state.runs.length ? `<div class="activity">${state.runs.slice(0, 4).map(run => `<div class="activity-row"><span class="activity-icon ${esc(run.status)}">${run.status === "succeeded" ? "&#10003;" : run.status === "failed" ? "&#215;" : "&#8644;"}</span><div class="activity-copy"><button class="text-button" data-inspect="${esc(run.id)}">${esc(projectName(run.projectId))} &middot; ${esc(run.action)} ${esc(labels[run.status]?.toLowerCase() ?? run.status)}</button><small>${esc(run.revision?.slice(0, 7) || "Resolving revision")} &middot; ${esc(duration(run))} &middot; ${esc(run.id)}</small></div><span class="activity-time">${esc(ago(run.startedAt))}</span>${statusHTML(run.status)}</div>`).join("")}</div>` : empty("No execution history", "Your first run will appear here.");
  if (selectedRun && $("#inspector").open) inspect(selectedRun, false);
}
function navigate(next) { view = next; render(); }
function error(message) { $("#error").textContent = message; $("#error").hidden = !message; }
async function api(path, options = {}) {
  const headers = {"Content-Type": "application/json"};
  if (token) headers.Authorization = `Bearer ${token}`;
  if (state.csrf) headers["X-Gitlane-CSRF"] = state.csrf;
  const response = await fetch(path, {...options, headers, credentials: "same-origin", signal: AbortSignal.timeout(15000)});
  const body = await response.json();
  if (!response.ok) throw new Error(body.error ?? `Request failed (${response.status})`);
  return body;
}
async function refresh() {
  if (demo) { $("#updated").textContent = "Synthetic demo data"; render(); return; }
  if ((!token && !connected) || loading) return;
  loading = true;
  $("#refresh").disabled = true;
  try {
    state = await api("api/state");
    connected = true;
    error("");
    $("#connection-label").textContent = `${state.identity?.id ?? "Connected"} / ${state.identity?.role ?? "unknown"}`;
    $("#connection .status-dot").className = "status-dot succeeded";
    $("#connect-button").textContent = "Disconnect";
    $("#updated").textContent = `Updated ${new Date().toLocaleTimeString()}`;
    render();
  } catch (err) {
    connected = false;
    error(`Workspace unavailable: ${err.message}. Previously loaded data, if any, is stale.`);
    $("#connection-label").textContent = "Connection unavailable";
    $("#connection .status-dot").className = "status-dot failed";
    render();
  } finally {
    loading = false;
    $("#refresh").disabled = false;
  }
}
async function connect() {
  if (demo) {
    location.href = "https://asancheza.github.io/gitlane/guide.html#running";
    return;
  }
  if (token || connected) {
    try { await api("auth/logout", {method: "POST"}); } catch (err) { error(`Sign out failed: ${err.message}`); return; }
    token = ""; connected = false; state = {projects: [], runs: [], allowDeploy: false};
    $("#token").value = ""; $("#connect-button").textContent = "Connect engine";
    $("#connection-label").textContent = "Not connected"; $("#connection .status-dot").className = "status-dot idle";
    error(""); render(); return;
  }
  $("#connect-dialog").showModal();
}
function prepare(projectId, action, environment = "", sourceRun = "") {
  const project = state.projects.find(item => item.id === projectId);
  if (!project) return;
  pending = {projectId, action, environment: environment || targets(project)[0].name, sourceRun, confirmed: true};
  const env = targets(project).find(item => item.name === pending.environment);
  $("#confirm-title").textContent = demo ? `Simulate ${action}` : `Start ${action}`;
  const descriptions = {plan: "Generate a semantic diff and server-side dry-run plan without persisting resources.", drift: "Inspect the last successful desired state against the cluster. This does not correct drift.", reconcile: "Correct drift using the last successful desired-state snapshot. Approval policies still apply.", pipeline: "Run CI, build an immutable artifact if configured, then plan and deliver. Protected environments wait for independent approval.", promote: "Reuse the source run's exact digest in the next environment. No rebuild occurs.", apply: "Apply the stored plan only if its live baseline and approval are still valid.", approve: "Approve the exact displayed plan hash. You cannot approve a plan you initiated.", cancel: "Cancel this operation and delete only its owned CI/build Jobs. Already applied resources may remain.", resume: "Resume the pinned operation and attach to existing Jobs. Stale plans fail rather than silently reapply."};
  $("#confirm-description").textContent = demo ? "This is synthetic only: no cluster, build, promotion or authentication service is contacted." : action === "reconcile" ? `${descriptions[action]} Configured fields are reclaimed only on resources still owned by this Gitlane project.` : descriptions[action] ?? "Confirm this operation.";
  $("#confirm-target").textContent = `${project.name} / ${pending.environment}\n${project.repository} @ ${project.ref}\nNamespace: ${env?.namespace ?? project.namespace}${sourceRun ? `\nSource run: ${sourceRun}` : ""}`;
  $("#confirm-run").textContent = demo ? "Simulate operation" : `Confirm ${action}`;
  $("#confirm-dialog").showModal();
}
async function execute() {
  if (!pending) return;
  $("#confirm-run").disabled = true;
  try {
    if (demo) {
      const project = state.projects.find(project => project.id === pending.projectId);
      const now = new Date().toISOString();
      const revision = latestRun(state.runs, project.id)?.revision ?? "d3e0".padEnd(40, "0");
      const resources = [{kind: "Deployment", name: project.id, namespace: project.namespace, action: "apply"}];
      const source = state.runs.find(item => item.id === pending.sourceRun);
      if (pending.action === "approve") {
        if (!can(state.identity.role, "approve") || source.actor === state.identity.id) throw new Error("Independent approver role required.");
        source.plan.approvedBy = state.identity.id; source.status = "approved";
      } else if (pending.action === "cancel") { source.status = "canceled"; }
      else if (pending.action === "resume") { source.status = "succeeded"; source.endedAt = now; source.log += "\n[SIMULATED RESUME - ORIGINAL RUN ID AND REVISION RETAINED]\n"; }
      else {
        const env = targets(project).find(item => item.name === pending.environment);
        if (pending.action === "apply" && env?.requireApproval && !source?.plan?.approvedBy) throw new Error("Independent plan approval is required.");
        const awaiting = env?.requireApproval && pending.action !== "plan" && pending.action !== "drift" && !source?.plan?.approvedBy;
        resources[0].namespace = env?.namespace ?? project.namespace;
        state.runs.unshift({id: `demo-${crypto.randomUUID().slice(0, 8)}`, projectId: project.id, environment: pending.environment, actor: state.identity.id, sourceRun: source?.id, artifact: source?.artifact, plan: source?.plan, action: pending.action, status: awaiting ? "awaiting_approval" : "succeeded", phase: awaiting ? "approval" : "complete", revision: source?.revision ?? revision, startedAt: now, endedAt: now, resources, log: `[SIMULATED ${pending.action.toUpperCase()} - NO CLUSTER ACCESS]\nNo Git repository was cloned. No Kubernetes resources were created.\nThis run illustrates the console only.\n`});
      }
      state.audit.push({at: now, actor: state.identity.id, action: pending.action, target: pending.sourceRun || project.id, result: "simulated"});
      render();
    } else {
      const endpoint = ["approve", "cancel"].includes(pending.action) ? `api/runs/${encodeURIComponent(pending.sourceRun)}/${pending.action}` : "api/runs";
      await api(endpoint, {method: "POST", body: JSON.stringify(pending)});
      await refresh();
    }
    $("#confirm-dialog").close();
    pending = null;
  } catch (err) {
    error(`Operation failed: ${err.message}`);
    $("#confirm-dialog").close();
  } finally { $("#confirm-run").disabled = false; }
}
function inspect(id, open = true) {
  const run = state.runs.find(item => item.id === id);
  if (!run) return;
  selectedRun = id;
  $("#inspect-title").textContent = `${projectName(run.projectId)} / ${run.id}`;
  $("#inspect-meta").innerHTML = `<div class="inspect-meta">${statusHTML(run.status)}<span>${esc(run.action)} &middot; ${esc(duration(run))}</span><code>${esc(run.revision || "Revision pending")}</code></div>`;
  const attrs = `data-project="${esc(run.projectId)}" data-environment="${esc(run.environment ?? "default")}" data-source="${esc(run.id)}"`;
  const role = state.identity?.role;
  const project = state.projects.find(item => item.id === run.projectId);
  const approvalRequired = project && targets(project).find(item => item.name === (run.environment ?? "default"))?.requireApproval;
  const operations = [];
  if (run.plan && ["awaiting_approval", "succeeded"].includes(run.status) && can(role, "approve") && run.actor !== state.identity.id) operations.push(`<button data-action="approve" ${attrs}>Approve exact plan</button>`);
  if (run.plan && ["awaiting_approval", "approved", "succeeded"].includes(run.status) && can(role, "operate") && state.allowDeploy) operations.push(`<button data-action="apply" ${attrs} ${approvalRequired && !run.plan.approvedBy ? 'disabled title="Independent approval required"' : ""}>Apply reviewed plan</button>`);
  if (["running", "awaiting_approval", "approved"].includes(run.status) && can(role, "operate")) operations.push(`<button data-action="cancel" ${attrs}>Cancel operation</button>`);
  if (["interrupted", "canceled"].includes(run.status) && can(role, "operate") && state.allowDeploy) operations.push(`<button data-action="resume" ${attrs}>Resume pinned run</button>`);
  $("#inspect-actions").innerHTML = operations.join("");
  $("#inspect-artifact").innerHTML = run.artifact ? `<pre>${esc(run.artifact.image)}\nRevision: ${esc(run.artifact.revision)}\nBuild run: ${esc(run.artifact.buildRun)}\nEnvironment: ${esc(run.environment)}${run.rollback ? `\nRollback: ${esc(run.rollback)}` : ""}</pre>` : '<p class="muted">No built artifact recorded. Configure BuildKit to build and promote immutable images.</p>';
  $("#inspect-diff").innerHTML = run.plan ? `<p class="mono">Plan: ${esc(run.plan.hash)}<br>Approval: ${esc(run.plan.approvedBy || "Not approved")}</p><div class="table-wrap"><table><thead><tr><th>Resource / path</th><th>Before</th><th>After</th></tr></thead><tbody>${(run.plan.diffs ?? []).flatMap(diff => diff.changes.length ? diff.changes.map(change => `<tr><td>${esc(diff.kind)}/${esc(diff.name)}<br><code>${esc(change.path || "/")}</code></td><td class="diff-value">${esc(JSON.stringify(change.before))}</td><td class="diff-value">${esc(JSON.stringify(change.after))}</td></tr>`) : [`<tr><td>${esc(diff.kind)}/${esc(diff.name)}</td><td colspan="2">Unchanged</td></tr>`]).join("")}</tbody></table></div>` : '<p class="muted">Plan not available yet.</p>';
  const phases = ["checkout", "ci", "build", "plan", "approval", "deploy", "verify"];
  $("#inspect-stages").innerHTML = phases.map(phase => `<div class="stage ${run.phase === phase ? "active" : ""}">${esc(phase)}${phase === "ci" && run.action !== "pipeline" || phase === "deploy" && run.action === "plan" ? " (skipped)" : ""}</div>`).join("");
  $("#inspect-resources").innerHTML = run.resources.length ? `<div class="table-wrap"><table><tbody>${run.resources.map(resource => `<tr><td>${esc(resource.kind)}</td><td>${esc(resource.name)}</td><td class="mono">${esc(resource.namespace)}</td></tr>`).join("")}</tbody></table></div>` : '<p class="muted">No resource inventory recorded yet.</p>';
  $("#inspect-log").textContent = (run.forceConflicts ? "RECONCILIATION: configured fields may be reclaimed only on this project's owned resources.\n" : "") + (run.log || "Waiting for execution output...") + (run.error ? `\nERROR: ${run.error}` : "");
  if (open) $("#inspector").showModal();
}
document.addEventListener("click", event => {
  const button = event.target.closest("button");
  if (!button) return;
  if (button.dataset.view) navigate(button.dataset.view);
  if (button.dataset.close) $(`#${button.dataset.close}`).close();
  if (button.dataset.action) prepare(button.dataset.project, button.dataset.action, button.dataset.environment, button.dataset.source);
  if (button.dataset.inspect) inspect(button.dataset.inspect);
  if (button.hasAttribute("data-connect")) connect();
});
$("#connect-button").addEventListener("click", connect);
$("#connection").addEventListener("click", connect);
$("#refresh").addEventListener("click", refresh);
$("#view-runs").addEventListener("click", () => navigate("runs"));
$("#search").addEventListener("input", render);
$("#status-filter").addEventListener("change", render);
$("#confirm-run").addEventListener("click", execute);
$("#connect-form").addEventListener("submit", async event => {
  event.preventDefault(); token = $("#token").value.trim(); $("#token").value = ""; $("#connect-dialog").close(); await refresh();
});
$("#theme").addEventListener("click", () => {
  const next = document.documentElement.dataset.theme === "dark" ? "light" : "dark";
  document.documentElement.dataset.theme = next;
  $("#theme").textContent = `Switch to ${next === "dark" ? "light" : "dark"} theme`;
});
document.addEventListener("keydown", event => {
  if (event.ctrlKey || event.metaKey || event.altKey || event.target.matches("input,textarea,select") || document.querySelector("dialog[open]")) return;
  if (event.key === "/") { event.preventDefault(); $("#search").focus(); }
  const next = {"1": "overview", "2": "applications", "3": "runs", "4": "resources", "5": "audit"}[event.key];
  if (next) navigate(next);
});
if (demo) {
  $(".brand").href = "?demo=1";
  $("#demo-role").hidden = false;
  $("#demo-banner").hidden = false;
  $("#mode-label").textContent = "OFFLINE DEMO";
  $("#connect-button").textContent = "Run your own engine";
  $("#connection-label").textContent = "Offline demo";
  $("#updated").textContent = "Synthetic demo data";
}
render();
$("#demo-role").addEventListener("change", () => { state.identity = {id: `demo-${$("#demo-role").value}`, role: $("#demo-role").value}; render(); });
$("#oidc-login").addEventListener("click", () => { location.href = "auth/login"; });
if (!demo) {
  api("auth/status").then(result => {
    $("#oidc-login").hidden = !result.oidc;
    if (result.authenticated) { connected = true; refresh(); }
  }).catch(err => error(`Sign-in discovery unavailable: ${err.message}`));
}
setInterval(() => { if (token || connected) refresh(); }, 4000);
