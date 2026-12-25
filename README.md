# Gitlane

**A clearer path from commit to cluster.**

An independent Kubernetes-native CI/CD engine, built from scratch in Go.
Gitlane checks out an immutable Git revision, runs CI in an isolated Kubernetes
Job, optionally builds an image with a TLS-authenticated remote BuildKit daemon,
and promotes the exact digest across environments. Reviewed semantic plans,
independent approvals, drift reconciliation and replica-canary verification
connect the commit to its delivery evidence. It does **not** depend on Argo CD
or Argo Workflows.

The English web console combines applications, pipeline runs, resource inventory
and execution evidence in a focused interface inspired by Linear and
[kube-commander](https://github.com/asancheza/kube-commander). No frontend
framework, CDNs, telemetry or external runtime JavaScript dependencies.

[Website](https://asancheza.github.io/gitlane/) ·
[Interactive offline demo](https://asancheza.github.io/gitlane/demo/?demo=1) ·
[Documentation](https://asancheza.github.io/gitlane/guide.html)

## Try it without a cluster

Requires Go 1.25 or newer:

```sh
go build -o gitlane ./cmd/gitlane
./gitlane --demo
```

Open <http://127.0.0.1:8080>. Demo data and simulated actions are explicitly
labeled; neither Git nor Kubernetes is contacted. The same console is embedded
in the binary and published as a static GitHub Pages demo.

## Connect your cluster

Live mode requires Git, kubectl, a reviewed kubeconfig and an administrative
token of at least 32 non-whitespace characters, stored outside the repository.

```sh
export KUBECONFIG=/absolute/path/to/reviewed-kubeconfig
kubectl config current-context

./gitlane --config config/projects.json \
  --token-file /absolute/path/to/admin.token \
  --data ./data
```

Enter your token using **Connect engine**. Writes are disabled by default.
Review a **Plan**, the configured namespaces and cluster RBAC before restarting
with `--allow-deploy`. **Pipeline** runs CI before deployment; **Sync** skips CI.
Both require confirmation. Optional `autoSync` starts pipelines for new branch
revisions only when writes are enabled.

`config/projects.json` includes a public self-contained example. The configured
CI image must support UID 1000, a read-only root filesystem and writable
`/workspace` and `/tmp` mounts. Manifests must already reference the desired
application image unless a build is configured. Build-enabled pipelines replace
the configured Deployment container with the reported registry digest.

## Delivery controls

- **Immutable artifacts:** separate BuildKit client Jobs push a revision tag and
  record `repository@sha256:digest`. Registry and mTLS credentials are mounted only
  in the build container, not CI or checkout. Configure an operator-managed
  remote builder; the engine does not install a privileged build daemon. Build
  contexts must stay inside the checkout and cannot contain symlinks.
- **Environment promotion:** ordered targets reuse the exact artifact and Git
  revision without rerunning CI or rebuilding. Direct pipelines run only in the
  first target. Protected targets wait for an independent approver.
- **Reviewed plans:** server-side semantic diffs and pre-deployment snapshots are
  durable. Apply rejects changed live baselines and expired plans. Plan initiators
  cannot approve their own work.
- **Reconciliation:** poll the last successful desired state for drift. Detection
  is read-only; correction is explicit or opt-in `selfHeal`, and never bypasses
  protected-environment approvals. Reconciliation reclaims configured fields
  only on resources still labeled as owned by this Gitlane project; ordinary
  deployment retains server-side field-ownership checks. No pruning.
- **Progressive delivery:** isolate a small replica canary from stable Service
  traffic, run HTTP or fresh single-series Prometheus threshold gates, and then
  verify the stable deployment. Optional rollback restores existing resource
  snapshots and verifies them; the failed delivery remains failed.
- **Identity and recovery:** OIDC authorization-code login with PKCE, nonce,
  signature/issuer/audience verification, HTTP-only sessions and CSRF checks.
  Reader/operator/approver/admin roles apply to API actions. An append-only,
  fsynced audit journal records operator decisions. Cancellation stops the run
  and cleans up owned Jobs. Explicit resume attaches to existing pinned Jobs
  rather than creating duplicates. Existing execution specifications must match;
  changed configuration requires a fresh run.

[`config/advanced.example.json`](config/advanced.example.json) is a template,
not a runnable credential configuration. Replace hosts, registry and identity
subjects; review target manifests and create namespace-specific RBAC. See the
[guide](docs/guide.html) before enabling writes or automatic reconciliation.

## Kubernetes

[`deploy/install.yaml`](deploy/install.yaml) provides dedicated engine, CI and
application namespaces, restricted Pod Security labels, namespace RBAC, a CI
quota, a PVC, one engine replica and an internal Service. Create its ConfigMap
and token Secret separately. The engine starts with application writes disabled.

Follow the [deployment guide](docs/guide.html#kubernetes) using an explicit
reviewed context. The container workflow publishes
`ghcr.io/asancheza/gitlane:main`; review its result and GHCR visibility before
installation. Prefer an immutable tag or digest.

## Development

```sh
gofmt -w cmd internal web/*.go
go vet ./...
go test -race ./...
node --test tests/*.test.mjs examples/hello/app.test.mjs
bash scripts/build-site.sh
```

`web/` is the source of the console; `docs/demo/` is its generated static copy.
GitHub Pages serves `main:/docs`. The landing and documentation are in `docs/`.
Do not place credentials, cluster data or private logs in the public site.

## Boundaries

Early **single-replica alpha**, not a production-ready Argo
replacement. Public HTTPS Git repositories, one CI command per Job and only
`apps/v1 Deployment`, `v1 ClusterIP Service` and `v1 ConfigMap`. All resources
must target the configured namespace. No pruning or force-conflicts.

Runs are serialized and atomically persisted. Restarts mark ongoing runs
interrupted. Jobs may remain after interruption or timeout; inspect before
retrying. Apply is not transactional: earlier resources may remain applied after
a later failure. Deployment readiness does not establish business health.

No Helm/Kustomize, private Git authentication, pipeline DAG, weighted traffic
splitting, multi-cluster, project-scoped roles or HA. OIDC sessions are in memory;
engine restart requires sign-in again. Progressive delivery supports one
Deployment with matching selector-based Services; changed shared ConfigMaps are
rejected, and automatic rollback needs an existing baseline for every resource.
Prometheus gates require one finite sample no older than two minutes.
History has no automatic retention. Logs are bounded and collected at CI
completion, not streamed. Trusted operators and repositories are required:
Deployment manifests can reference namespace Secrets and ServiceAccounts.
The sample does not provide network isolation. Target RBAC includes deletion
for bounded canary cleanup; do not grant it in sensitive shared namespaces.

Project code is MIT licensed. Independent of Argo, Linear and kube-commander.
