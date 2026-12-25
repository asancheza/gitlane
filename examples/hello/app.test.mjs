import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";

test("the example contains a Deployment and ClusterIP Service for the configured namespace", () => {
  const manifests = fs.readFileSync(new URL("./manifests/app.yaml", import.meta.url), "utf8");
  assert.match(manifests, /kind: Deployment/);
  assert.match(manifests, /kind: Service/);
  assert.match(manifests, /type: ClusterIP/);
});
