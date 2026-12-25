import test from "node:test";
import assert from "node:assert/strict";
import {summary, latestRun, matches, escapeHTML, safeURL, demoState, targets, can} from "../web/model.js";

test("plans do not establish delivery and failed latest deployments replace success", () => {
  const projects = [{id: "api"}, {id: "web"}];
  const runs = [
    {projectId: "api", action: "plan", status: "succeeded"},
    {projectId: "api", action: "pipeline", status: "failed"},
    {projectId: "api", action: "pipeline", status: "succeeded"},
    {projectId: "web", action: "sync", status: "running"},
  ];
  assert.equal(latestRun(runs, "api").status, "failed");
  assert.deepEqual(summary(projects, runs), {applications: 2, deployed: 0, running: 1, successRate: 67, finished: 3});
  assert.equal(summary([], []).successRate, null);
});

test("search and status filters both apply", () => {
  assert.ok(matches({name: "Payments API", namespace: "finance"}, " FINANCE ", "succeeded", "succeeded"));
  assert.ok(!matches({name: "Payments API"}, "payments", "failed", "succeeded"));
  assert.ok(!matches({name: "Payments API"}, "storefront", "all", "succeeded"));
});

test("repository and execution content cannot introduce markup or executable links", () => {
  assert.equal(escapeHTML('<img src=x onerror="alert(1)">'), "&lt;img src=x onerror=&quot;alert(1)&quot;&gt;");
  assert.equal(safeURL("javascript:alert(1)"), "#");
  assert.equal(safeURL("https://user:password@example.com/repo"), "#");
  assert.equal(safeURL("https://github.com/asancheza/gitlane"), "https://github.com/asancheza/gitlane");
});

test("every demo execution is explicitly synthetic and failed CI has no deployment inventory", () => {
  const state = demoState(10000000);
  assert.equal(state.mode, "demo");
  assert.ok(state.runs.every(run => run.log.includes("SIMULATED") && run.log.includes("NO CLUSTER ACCESS")));
  assert.deepEqual(state.runs.find(run => run.status === "failed").resources, []);
});

test("delivery state is environment-scoped and reader/approver roles cannot operate", () => {
  const project = {id: "api", environments: [{name: "dev"}, {name: "production"}]};
  const runs = [{projectId: "api", environment: "production", action: "promote", status: "awaiting_approval"}, {projectId: "api", environment: "dev", action: "pipeline", status: "succeeded"}];
  assert.equal(targets(project).length, 2);
  assert.equal(latestRun(runs, "api", "dev").status, "succeeded");
  assert.equal(summary([project], runs).deployed, 1);
  assert.ok(!can("reader", "operate"));
  assert.ok(!can("approver", "operate"));
  assert.ok(can("approver", "approve"));
  assert.ok(can("operator", "operate"));
});
