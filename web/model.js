export const labels = {succeeded: "Succeeded", failed: "Failed", running: "Running", interrupted: "Interrupted", idle: "Not deployed"};

export function latestRun(runs, projectId) {
  return runs.find(run => run.projectId === projectId && run.action !== "plan") ?? null;
}

export function summary(projects, runs) {
  const latest = projects.map(project => latestRun(runs, project.id));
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
  return {projects, runs, mode: "demo", allowDeploy: true};
}
