import {labels, latestRun, summary, matches, escapeHTML as esc, safeURL, duration, demoState} from "./model.js";

const $ = selector => document.querySelector(selector);
const demo = new URLSearchParams(location.search).get("demo") === "1";
let state = demo ? demoState() : {projects: [], runs: [], allowDeploy: false};
let view = "overview";
let token = "";
let pending = null;
let selectedRun = null;
let loading = false;
let connected = false;
const titles = {overview: ["Overview", "Every commit has a destination. See the whole journey."], applications: ["Applications", "Git-backed desired state. Explicit delivery boundaries."], runs: ["Pipeline runs", "Durable execution history, from checkout to verified rollout."], resources: ["Resources", "The inventory of your latest successful deployments. Not a live cluster listing."]};

function statusHTML(status) {
  return `<span class="status ${esc(status)}"><span class="status-dot"></span>${esc(labels[status] ?? status)}</span>`;
}
function ago(date) {
  const seconds = Math.max(0, Math.floor((Date.now() - new Date(date).getTime()) / 1000));
  return seconds < 60 ? "just now" : seconds < 3600 ? `${Math.floor(seconds / 60)}m ago` : `${Math.floor(seconds / 3600)}h ago`;
}
function projectName(id) { return state.projects.find(project => project.id === id)?.name ?? id; }
function actions(project) {
  const busy = state.runs.some(run => run.status === "running");
  const disabled = busy || (!demo && !connected);
  const writesDisabled = disabled || !state.allowDeploy;
  return `<div class="row-actions"><button data-action="plan" data-project="${esc(project.id)}" ${disabled ? "disabled" : ""}>Plan</button><button data-action="sync" data-project="${esc(project.id)}" ${writesDisabled ? "disabled" : ""}>Sync</button><button class="pipeline" data-action="pipeline" data-project="${esc(project.id)}" ${writesDisabled ? "disabled" : ""}>&#9655; Pipeline</button></div>`;
}
function empty(message = "No matching results", detail = "Try another search or status filter.") {
  return `<div class="empty"><strong>${esc(message)}</strong><p>${esc(detail)}</p>${!demo && !connected ? '<button data-connect>Connect engine</button><br><a href="?demo=1">Explore the offline demo &#8594;</a>' : ""}</div>`;
}
function applicationTable(projects) {
  if (!projects.length) return empty();
  return `<div class="table-wrap"><table><thead><tr><th>Application</th><th>Latest delivery</th><th>Repository / branch</th><th>Namespace</th><th>Revision</th><th>Actions</th></tr></thead><tbody>${projects.map(project => {
    const run = latestRun(state.runs, project.id);
    return `<tr><td><div class="app-name"><span class="app-avatar">${esc(project.name.slice(0, 1))}</span><div><strong>${esc(project.name)}</strong><small>${project.autoSync ? "Automatic delivery" : "Manual delivery"} &middot; ${esc(project.path)}</small></div></div></td><td>${statusHTML(run?.status ?? "idle")}</td><td><a class="repo-link" href="${esc(safeURL(project.repository))}" target="_blank" rel="noreferrer">${esc(project.repository.replace("https://github.com/", ""))}</a><br><span class="branch">&#8997; ${esc(project.ref)}</span></td><td><span class="tag">${esc(project.namespace)}</span></td><td>${run ? `<button class="text-button mono" data-inspect="${esc(run.id)}">${esc(run.revision?.slice(0, 7) || "pending")}</button>` : '<span class="mono">-</span>'}</td><td>${actions(project)}</td></tr>`;
  }).join("")}</tbody></table></div>`;
}
function runTable(runs) {
  if (!runs.length) return empty("No runs to display", "Start a plan or pipeline from Applications.");
  return `<div class="table-wrap"><table><thead><tr><th>Run</th><th>Application</th><th>Status</th><th>Action / phase</th><th>Revision</th><th>Duration</th><th>Started</th></tr></thead><tbody>${runs.map(run => `<tr><td><button class="text-button mono" data-inspect="${esc(run.id)}">${esc(run.id)}</button></td><td>${esc(projectName(run.projectId))}</td><td>${statusHTML(run.status)}</td><td>${esc(run.action)} <span class="muted">/ ${esc(run.phase)}</span></td><td><code>${esc(run.revision?.slice(0, 7) || "pending")}</code></td><td class="muted">${esc(duration(run))}</td><td class="muted">${esc(ago(run.startedAt))}</td></tr>`).join("")}</tbody></table></div>`;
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
  const projects = state.projects.filter(project => matches(project, search, status, latestRun(state.runs, project.id)?.status ?? "idle"));
  const runs = state.runs.filter(run => matches({...run, application: projectName(run.projectId)}, search, status, run.status));
  let content;
  let count;
  if (!demo && !connected && !state.projects.length) {
    content = empty("Your delivery workspace starts here", "Connect your Gitlane engine to load configured applications and durable execution history. No cluster is contacted before you connect.");
    count = 0;
  } else if (view === "runs") {
    content = runTable(runs); count = runs.length;
  } else if (view === "resources") {
    const resources = state.projects.flatMap(project => {
      const run = state.runs.find(run => run.projectId === project.id && run.status === "succeeded" && run.action !== "plan");
      return (run?.resources ?? []).map(resource => ({...resource, project: project.name, revision: run.revision, status: "succeeded"}));
    }).filter(resource => matches(resource, search, status, resource.status));
    count = resources.length;
    content = resources.length ? `<div class="table-wrap"><table><thead><tr><th>Resource</th><th>Kind</th><th>Namespace</th><th>Application</th><th>Applied revision</th></tr></thead><tbody>${resources.map(resource => `<tr><td>${esc(resource.name)}</td><td><span class="tag">${esc(resource.kind)}</span></td><td class="mono">${esc(resource.namespace)}</td><td>${esc(resource.project)}</td><td class="mono">${esc(resource.revision.slice(0, 7))}</td></tr>`).join("")}</tbody></table></div>` : empty("No successful deployment inventory", "Plans and failed runs do not establish a successful deployment.");
  } else {
    content = applicationTable(projects); count = projects.length;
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
  const response = await fetch(path, {...options, headers: {"Authorization": `Bearer ${token}`, "Content-Type": "application/json"}, signal: AbortSignal.timeout(15000)});
  const body = await response.json();
  if (!response.ok) throw new Error(body.error ?? `Request failed (${response.status})`);
  return body;
}
async function refresh() {
  if (demo) { $("#updated").textContent = "Synthetic demo data"; render(); return; }
  if (!token || loading) return;
  loading = true;
  $("#refresh").disabled = true;
  try {
    state = await api("api/state");
    connected = true;
    error("");
    $("#connection-label").textContent = "Engine connected";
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
function connect() {
  if (demo) {
    $(".brand").href = "?demo=1";
    location.href = "https://asancheza.github.io/gitlane/guide.html#running";
    return;
  }
  if (token) {
    token = ""; connected = false; state = {projects: [], runs: [], allowDeploy: false};
    $("#token").value = ""; $("#connect-button").textContent = "Connect engine";
    $("#connection-label").textContent = "Not connected"; $("#connection .status-dot").className = "status-dot idle";
    error(""); render(); return;
  }
  $("#connect-dialog").showModal();
}
function prepare(projectId, action) {
  const project = state.projects.find(item => item.id === projectId);
  if (!project) return;
  pending = {projectId, action, confirmed: true};
  $("#confirm-title").textContent = demo ? `Simulate ${action}` : `Start ${action}`;
  $("#confirm-description").textContent = demo ? "This adds a clearly labeled synthetic run. It does not contact a cluster, clone a repository or execute commands." : action === "plan" ? "Validate all manifests against the API server without persisting resources. Admission webhooks and cluster discovery may be contacted." : action === "pipeline" ? "Fetch the configured branch, run the configured CI command in an isolated Kubernetes Job, then apply manifests and wait for Deployment rollouts." : "Skip CI and apply the configured Git manifests directly. Confirm that this revision is safe to deploy.";
  $("#confirm-target").textContent = `${project.name}\n${project.repository} @ ${project.ref}\nTarget namespace: ${project.namespace}`;
  $("#confirm-run").textContent = demo ? "Simulate run" : action === "plan" ? "Run dry-run plan" : "Confirm deployment";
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
      state.runs.unshift({id: `demo-${crypto.randomUUID().slice(0, 8)}`, projectId: project.id, action: pending.action, status: "succeeded", phase: "complete", revision, startedAt: now, endedAt: now, resources, log: `[SIMULATED ${pending.action.toUpperCase()} - NO CLUSTER ACCESS]\nNo Git repository was cloned. No Kubernetes resources were created.\nThis run illustrates the console only.\n`});
      render();
    } else {
      await api("api/runs", {method: "POST", body: JSON.stringify(pending)});
      await refresh();
    }
    $("#confirm-dialog").close();
    pending = null;
  } catch (err) {
    error(`Execution not started: ${err.message}`);
    $("#confirm-dialog").close();
  } finally { $("#confirm-run").disabled = false; }
}
function inspect(id, open = true) {
  const run = state.runs.find(item => item.id === id);
  if (!run) return;
  selectedRun = id;
  $("#inspect-title").textContent = `${projectName(run.projectId)} / ${run.id}`;
  $("#inspect-meta").innerHTML = `<div class="inspect-meta">${statusHTML(run.status)}<span>${esc(run.action)} &middot; ${esc(duration(run))}</span><code>${esc(run.revision || "Revision pending")}</code></div>`;
  const phases = ["checkout", "ci", "plan", "deploy"];
  $("#inspect-stages").innerHTML = phases.map(phase => `<div class="stage ${run.phase === phase ? "active" : ""}">${esc(phase)}${phase === "ci" && run.action !== "pipeline" || phase === "deploy" && run.action === "plan" ? " (skipped)" : ""}</div>`).join("");
  $("#inspect-resources").innerHTML = run.resources.length ? `<div class="table-wrap"><table><tbody>${run.resources.map(resource => `<tr><td>${esc(resource.kind)}</td><td>${esc(resource.name)}</td><td class="mono">${esc(resource.namespace)}</td></tr>`).join("")}</tbody></table></div>` : '<p class="muted">No resource inventory recorded yet.</p>';
  $("#inspect-log").textContent = (run.log || "Waiting for execution output...") + (run.error ? `\nERROR: ${run.error}` : "");
  if (open) $("#inspector").showModal();
}
document.addEventListener("click", event => {
  const button = event.target.closest("button");
  if (!button) return;
  if (button.dataset.view) navigate(button.dataset.view);
  if (button.dataset.close) $(`#${button.dataset.close}`).close();
  if (button.dataset.action) prepare(button.dataset.project, button.dataset.action);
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
  const next = {"1": "overview", "2": "applications", "3": "runs", "4": "resources"}[event.key];
  if (next) navigate(next);
});
if (demo) {
  $("#demo-banner").hidden = false;
  $("#mode-label").textContent = "OFFLINE DEMO";
  $("#connect-button").textContent = "Run your own engine";
  $("#connection-label").textContent = "Offline demo";
  $("#updated").textContent = "Synthetic demo data";
}
render();
setInterval(() => { if (token) refresh(); }, 4000);
