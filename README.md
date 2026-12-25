# Gitlane

**A clearer path from commit to cluster.**

An independent Kubernetes-native CI/CD engine, built from scratch in Go.
Gitlane checks out an immutable Git revision, runs CI in an isolated Kubernetes
Job, preflights namespace-scoped manifests, applies them and verifies Deployment
rollouts. It does **not** depend on Argo CD or Argo Workflows.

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
application image; artifact publishing/promotion is not implemented.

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

Early **single-operator, single-replica alpha**, not a production-ready Argo
replacement. Public HTTPS Git repositories, one CI command per Job and only
`apps/v1 Deployment`, `v1 ClusterIP Service` and `v1 ConfigMap`. All resources
must target the configured namespace. No pruning or force-conflicts.

Runs are serialized and atomically persisted. Restarts mark ongoing runs
interrupted. Jobs may remain after interruption or timeout; inspect before
retrying. Apply is not transactional: earlier resources may remain applied after
a later failure. Deployment readiness does not establish business health.

No Helm/Kustomize, private Git authentication, artifact promotion, pipeline DAG,
drift self-healing, rollback, multi-cluster, SSO, multi-user RBAC or HA.
History has no automatic retention. Logs are bounded and collected at CI
completion, not streamed. Trusted operators and repositories are required:
Deployment manifests can reference namespace Secrets and ServiceAccounts.
The sample does not provide network isolation.

Project code is MIT licensed. Independent of Argo, Linear and kube-commander.
