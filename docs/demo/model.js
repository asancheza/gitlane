export const labels = {succeeded: "Succeeded", failed: "Failed", running: "Running", interrupted: "Interrupted", canceled: "Canceled", awaiting_approval: "Awaiting approval", approved: "Approved", in_sync: "In sync", drifted: "Drifted", unknown: "Unknown", idle: "Not deployed"};

export function latestRun(runs, projectId, environment) {
  return runs.find(run => run.projectId === projectId && run.action !== "plan" && run.action !== "drift" && (!environment || (run.environment ?? "default") === environment)) ?? null;
}

export function targets(project) {
  return project.environments?.length ? project.environments : [{name: "default", namespace: project.namespace, path: project.path}];
}

export function can(role, action) {
  return role === "admin" || (action === "operate" && role === "operator") || (action === "approve" && role === "approver");
}

export function summary(projects, runs) {
  const latest = projects.flatMap(project => targets(project).map(env => latestRun(runs, project.id, env.name)));
  const finished = runs.filter(run => run.status === "succeeded" || run.status === "failed");
  return {
    applications: projects.length,
    deployed: latest.filter(run => run?.status === "succeeded").length,
    running: runs.filter(run => run.status === "running").length,
    successRate: finished.length ? Math.round(100 * finished.filter(run => run.status === "succeeded").length / finished.length) : null,
    finished: finished.length,
  };
}

export function matches(item, search, status, itemStatus) {
  const text = Object.values(item).filter(value => typeof value === "string").join(" ").toLowerCase();
  return text.includes(search.trim().toLowerCase()) && (status === "all" || status === itemStatus);
}

export function escapeHTML(value) {
  return String(value ?? "").replace(/[&<>"']/g, char => ({"&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;"}[char]));
}

export function safeURL(value) {
  try {
    const url = new URL(value);
    return url.protocol === "https:" && !url.username && !url.password ? url.href : "#";
  } catch {
    return "#";
  }
}

export function duration(run) {
  const end = run.endedAt ? new Date(run.endedAt).getTime() : Date.now();
  const seconds = Math.max(0, Math.floor((end - new Date(run.startedAt).getTime()) / 1000));
  return seconds >= 60 ? `${Math.floor(seconds / 60)}m ${seconds % 60}s` : `${seconds}s`;
}

export function demoState(now = Date.now()) {
  const projects = [
    {id: "storefront", name: "Storefront", repository: "https://github.com/example/storefront", ref: "main", path: "deploy", namespace: "commerce", image: "node:22-alpine", command: ["npm", "test"], autoSync: true},
    {id: "payments-api", name: "Payments API", repository: "https://github.com/example/payments-api", ref: "main", path: "k8s", namespace: "payments", image: "golang:1.25-alpine", command: ["go", "test", "./..."], autoSync: false},
    {id: "edge-gateway", name: "Edge gateway", repository: "https://github.com/example/edge-gateway", ref: "release", path: "manifests", namespace: "platform", image: "node:22-alpine", command: ["npm", "test"], autoSync: false},
    {id: "notification-worker", name: "Notification worker", repository: "https://github.com/example/notification-worker", ref: "main", path: "deploy", namespace: "messaging", image: "golang:1.25-alpine", command: ["go", "test", "./..."], autoSync: true},
  ];
  const specs = [
    ["storefront", "succeeded", "a8f3c91", 420, 76],
    ["payments-api", "succeeded", "7d29b4e", 780, 113],
    ["edge-gateway", "failed", "e3b8a62", 1100, 42],
    ["notification-worker", "succeeded", "c46d901", 1500, 61],
    ["storefront", "succeeded", "59bf821", 3600, 84],
    ["payments-api", "succeeded", "21e4d8c", 5400, 95],
  ];
  const runs = specs.map(([projectId, status, revision, ago, elapsed], i) => {
    const project = projects.find(item => item.id === projectId);
    return {
      id: `demo-${String(i + 1).padStart(3, "0")}`, projectId, action: "pipeline", status, phase: status === "failed" ? "ci" : "complete",
      revision: revision.padEnd(40, "0"), startedAt: new Date(now - (ago + elapsed) * 1000).toISOString(), endedAt: new Date(now - ago * 1000).toISOString(),
      resources: status === "failed" ? [] : [{kind: "Deployment", name: projectId, namespace: project.namespace, action: "apply"}, {kind: "Service", name: projectId, namespace: project.namespace, action: "apply"}],
      log: status === "failed" ? "[SIMULATED EXECUTION - NO CLUSTER ACCESS]\nPinned revision e3b8a62\n[checkout] Source fetched\n[ci] Integration test failed: upstream timeout\nCI Job failed. Deployment was not attempted.\n" : `[SIMULATED EXECUTION - NO CLUSTER ACCESS]\nPinned revision ${revision}\n[checkout] Source fetched at immutable revision\n[ci] Tests passed\n[plan] Server-side dry run: 2 resources accepted\n[deploy] Deployment/${projectId} applied\n[deploy] Service/${projectId} applied\n[rollout] Deployment successfully rolled out\n`,
      ...(status === "failed" ? {error: "Simulated CI failure: upstream timeout. Deployment was not attempted."} : {}),
    };
  });
  projects[0].environments = [{name: "dev", namespace: "commerce", path: "deploy"}, {name: "staging", namespace: "commerce-stage", path: "deploy", requireApproval: true}, {name: "production", namespace: "commerce-prod", path: "deploy", requireApproval: true}];
  const artifact = {repository: "registry.example/storefront", digest: `sha256:${"a".repeat(64)}`, revision: runs[0].revision, buildRun: runs[0].id, image: `registry.example/storefront@sha256:${"a".repeat(64)}`};
  runs.forEach(run => {
    run.actor = "demo-operator";
    run.environment = run.projectId === "storefront" ? "dev" : "default";
    run.plan = {hash: "b".repeat(64), createdAt: run.startedAt, diffs: [{kind: "Deployment", name: run.projectId, action: "update", changes: [{path: "/spec/replicas", before: 1, after: 2}]}]};
    if (run.projectId === "storefront") run.artifact = {...artifact, revision: run.revision};
  });
  runs.unshift({id: "demo-approval", projectId: "storefront", action: "promote", environment: "staging", sourceRun: "demo-001", actor: "demo-operator", status: "awaiting_approval", phase: "approval", revision: artifact.revision, artifact, plan: {hash: "c".repeat(64), createdAt: new Date(now).toISOString(), diffs: [{kind: "Deployment", name: "storefront", action: "create", changes: [{path: "/spec/template/spec/containers/0/image", before: null, after: artifact.image}]}]}, startedAt: new Date(now - 30000).toISOString(), endedAt: new Date(now).toISOString(), resources: [], log: "[SIMULATED EXECUTION - NO CLUSTER ACCESS]\nThe same digest is staged for promotion. Independent approval is required.\n"});
  return {projects, runs, mode: "demo", allowDeploy: true, identity: {id: "demo-operator", role: "operator"}, drift: [{projectId: "edge-gateway", environment: "default", status: "drifted", checkedAt: new Date(now).toISOString()}], audit: [{at: new Date(now).toISOString(), actor: "demo-operator", action: "promote", target: "demo-approval", result: "awaiting_approval"}]};
}
