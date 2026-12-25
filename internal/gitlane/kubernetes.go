package gitlane

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"
)

type object = map[string]any

func jobManifest(p Project, namespace, id, revision string, timeout int) object {
	mounts := []object{{"name": "workspace", "mountPath": "/workspace"}, {"name": "tmp", "mountPath": "/tmp"}}
	security := object{"allowPrivilegeEscalation": false, "readOnlyRootFilesystem": true, "capabilities": object{"drop": []string{"ALL"}}}
	return object{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": object{"name": id, "namespace": namespace, "labels": object{"app.kubernetes.io/managed-by": "gitlane", "gitlane.io/project": p.ID}, "annotations": object{"gitlane.io/revision": revision}},
		"spec": object{
			"backoffLimit": 0, "activeDeadlineSeconds": timeout, "ttlSecondsAfterFinished": 86400,
			"template": object{"metadata": object{"labels": object{"app.kubernetes.io/name": "gitlane-ci"}},
				"spec": object{
					"restartPolicy": "Never", "automountServiceAccountToken": false,
					"securityContext": object{"runAsNonRoot": true, "runAsUser": 1000, "runAsGroup": 1000, "fsGroup": 1000, "seccompProfile": object{"type": "RuntimeDefault"}},
					"volumes":         []object{{"name": "workspace", "emptyDir": object{"sizeLimit": "1Gi"}}, {"name": "tmp", "emptyDir": object{"sizeLimit": "256Mi"}}},
					"initContainers": []object{{
						"name": "checkout", "image": "alpine/git:2.47.2", "command": []string{"sh", "-ec",
							`mkdir -p /workspace/source; cd /workspace/source; git init; git remote add origin "$GIT_REPOSITORY"; git fetch --depth 1 origin "$GIT_REVISION"; git checkout --detach FETCH_HEAD`},
						"env":          []object{{"name": "GIT_REPOSITORY", "value": p.Repository}, {"name": "GIT_REVISION", "value": revision}, {"name": "HOME", "value": "/tmp"}, {"name": "GIT_TERMINAL_PROMPT", "value": "0"}},
						"volumeMounts": mounts, "securityContext": security,
						"resources": object{"requests": object{"cpu": "100m", "memory": "64Mi"}, "limits": object{"cpu": "1", "memory": "256Mi"}},
					}},
					"containers": []object{{
						"name": "ci", "image": p.Image, "command": p.Command, "workingDir": "/workspace/source",
						"env":          []object{{"name": "HOME", "value": "/tmp"}, {"name": "CI", "value": "true"}, {"name": "GITLANE_REVISION", "value": revision}},
						"volumeMounts": mounts, "securityContext": security,
						"resources": object{"requests": object{"cpu": "100m", "memory": "128Mi"}, "limits": object{"cpu": "1", "memory": "512Mi"}},
					}},
				}},
		},
	}
}

func runCI(ctx context.Context, runner Runner, p Project, config Config, id, revision string, log func(string) error) error {
	_, err := runJob(ctx, runner, jobManifest(p, config.WorkerNamespace, id, revision, config.TimeoutSeconds), config.WorkerNamespace, id, "ci", log)
	return err
}

func runJob(ctx context.Context, runner Runner, manifest object, namespace, id, container string, log func(string) error) (string, error) {
	content, err := json.Marshal(manifest)
	if err != nil {
		return "", err
	}
	existing, err := runner.Run(ctx, "", nil, "kubectl", "-n", namespace, "get", "job", id, "--ignore-not-found", "-o", "json")
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(existing) != "" {
		var job object
		if err := json.Unmarshal([]byte(existing), &job); err != nil {
			return "", err
		}
		if err := ownedJob(job, manifest); err != nil {
			return "", err
		}
		if err := verifyJobSpec(job, manifest); err != nil {
			return "", err
		}
	} else {
		output, err := runner.Run(ctx, "", content, "kubectl", "-n", namespace, "create", "-f", "-")
		if logErr := log(output); logErr != nil {
			return "", logErr
		}
		if err != nil {
			return "", err
		}
	}
	for {
		output, err := runner.Run(ctx, "", nil, "kubectl", "-n", namespace, "get", "job", id, "-o", "json")
		if err != nil {
			return "", err
		}
		var job struct {
			Status struct {
				Conditions []struct {
					Type    string `json:"type"`
					Status  string `json:"status"`
					Message string `json:"message"`
				} `json:"conditions"`
			} `json:"status"`
		}
		if err := json.Unmarshal([]byte(output), &job); err != nil {
			return "", fmt.Errorf("decode Job status: %w", err)
		}
		for _, condition := range job.Status.Conditions {
			if condition.Status == "True" && (condition.Type == "Complete" || condition.Type == "Failed") {
				var evidence string
				for _, name := range []string{"checkout", container} {
					text, logErr := runner.Run(ctx, "", nil, "kubectl", "-n", namespace, "logs", "job/"+id, "-c", name, "--tail=1000")
					if logErr != nil {
						if err := log("Log retrieval failed: " + logErr.Error() + "\n"); err != nil {
							return "", err
						}
						// CI success cannot be reported if its execution evidence is unavailable.
						if condition.Type == "Complete" {
							return "", logErr
						}
					} else if err := log("[" + name + "]\n" + text); err != nil {
						return "", err
					}
					if name == container {
						evidence = text
					}
				}
				if condition.Type == "Failed" {
					return "", fmt.Errorf("%s Job failed: %s", container, condition.Message)
				}
				return evidence, nil
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("waiting for %s Job %s: %w; inspect the Job before retrying", container, id, ctx.Err())
		case <-time.After(2 * time.Second):
		}
	}
}

func ownedJob(actual, expected object) error {
	meta, ok := actual["metadata"].(map[string]any)
	if !ok {
		return fmt.Errorf("Job metadata missing")
	}
	desired := expected["metadata"].(map[string]any)
	labels, _ := meta["labels"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	expectedLabels := desired["labels"].(map[string]any)
	expectedAnnotations := desired["annotations"].(map[string]any)
	if meta["name"] != desired["name"] || meta["namespace"] != desired["namespace"] || labels["app.kubernetes.io/managed-by"] != "gitlane" || labels["gitlane.io/project"] != expectedLabels["gitlane.io/project"] || annotations["gitlane.io/revision"] != expectedAnnotations["gitlane.io/revision"] {
		return fmt.Errorf("existing Job does not belong to this pinned execution")
	}
	return nil
}

func verifyJobSpec(actual, expected object) error {
	content, err := json.Marshal(expected["spec"])
	if err != nil {
		return err
	}
	var spec any
	if err := json.Unmarshal(content, &spec); err != nil {
		return err
	}
	if !containsSpec(actual["spec"], spec) {
		return fmt.Errorf("existing Job execution specification differs; configuration changes require a fresh run")
	}
	return nil
}

func containsSpec(actual, expected any) bool {
	switch value := expected.(type) {
	case map[string]any:
		got, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for key, item := range value {
			if !containsSpec(got[key], item) {
				return false
			}
		}
		return true
	case []any:
		got, ok := actual.([]any)
		if !ok || len(got) != len(value) {
			return false
		}
		for i, item := range value {
			if !containsSpec(got[i], item) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(actual, expected)
	}
}
func readManifests(ctx context.Context, runner Runner, checkout string, p Project) ([]object, error) {
	dir := filepath.Join(checkout, p.Path)
	// Check every path component, including the configured manifest directory.
	checkoutRoot, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(checkoutRoot, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("manifest path escapes the checkout")
	}
	files := []string{}
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("manifest symlinks are not supported: %s", path)
		}
		if !entry.IsDir() {
			switch strings.ToLower(filepath.Ext(path)) {
			case ".yaml", ".yml", ".json":
				files = append(files, path)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	if len(files) == 0 {
		return nil, fmt.Errorf("no YAML or JSON manifests found in %s", p.Path)
	}
	objects := []object{}
	seen := map[string]bool{}
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			return nil, err
		}
		if info.Size() > 1<<20 {
			return nil, fmt.Errorf("manifest exceeds 1 MiB: %s", file)
		}
		text, err := runner.Run(ctx, "", nil, "kubectl", "-n", p.Namespace, "create", "--dry-run=client", "--validate=false", "-f", file, "-o", "json")
		if err != nil {
			return nil, err
		}
		batch, err := decodeObjects(text)
		if err != nil {
			return nil, fmt.Errorf("decode rendered manifests: %w", err)
		}
		for _, value := range batch {
			resource, err := validateObject(value, p)
			if err != nil {
				return nil, err
			}
			key := resource.Kind + "/" + resource.Name
			if seen[key] {
				return nil, fmt.Errorf("duplicate resource: %s", key)
			}
			seen[key] = true
			objects = append(objects, value)
		}
	}
	if len(objects) == 0 {
		return nil, fmt.Errorf("manifest list is empty")
	}
	return objects, nil
}

func decodeObjects(text string) ([]object, error) {
	decoder := json.NewDecoder(strings.NewReader(text))
	var result []object
	// kubectl prints a JSON stream for multi-document YAML, but a List for
	// some other inputs. Both represent one manifest batch.
	for {
		var parsed object
		if err := decoder.Decode(&parsed); err == io.EOF {
			return result, nil
		} else if err != nil {
			return nil, err
		}
		if parsed["kind"] != "List" {
			result = append(result, parsed)
			continue
		}
		items, ok := parsed["items"].([]any)
		if !ok {
			return nil, fmt.Errorf("invalid manifest List")
		}
		for _, item := range items {
			value, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("invalid manifest List item")
			}
			result = append(result, value)
		}
	}
}

func validateObject(value object, p Project) (Resource, error) {
	kind, _ := value["kind"].(string)
	version, _ := value["apiVersion"].(string)
	allowed := map[string]string{"Deployment": "apps/v1", "Service": "v1", "ConfigMap": "v1"}
	if expected, ok := allowed[kind]; !ok || version != expected {
		return Resource{}, fmt.Errorf("unsupported resource %s %s; only apps/v1 Deployment, v1 Service and v1 ConfigMap are supported", version, kind)
	}
	meta, ok := value["metadata"].(map[string]any)
	if !ok {
		return Resource{}, fmt.Errorf("resource metadata is required")
	}
	name, _ := meta["name"].(string)
	namespace, _ := meta["namespace"].(string)
	if name == "" || meta["generateName"] != nil {
		return Resource{}, fmt.Errorf("resource must have a stable metadata.name")
	}
	if namespace != "" && namespace != p.Namespace {
		return Resource{}, fmt.Errorf("resource %s/%s targets namespace %s, not %s", kind, name, namespace, p.Namespace)
	}
	meta["namespace"] = p.Namespace
	labels, ok := meta["labels"].(map[string]any)
	if !ok {
		labels = map[string]any{}
		meta["labels"] = labels
	}
	labels["app.kubernetes.io/managed-by"] = "gitlane"
	labels["gitlane.io/project"] = p.ID
	if kind == "Service" {
		spec, _ := value["spec"].(map[string]any)
		if spec["type"] != nil && spec["type"] != "ClusterIP" {
			return Resource{}, fmt.Errorf("only ClusterIP Services are supported")
		}
	}
	return Resource{Kind: kind, Name: name, Namespace: p.Namespace, Action: "apply"}, nil
}

func applyObjects(ctx context.Context, runner Runner, p Project, objects []object, dryRun, forceConflicts bool, log func(string) error) error {
	for _, value := range objects {
		if _, err := validateObject(value, p); err != nil {
			return err
		}
	}
	flags := []string{"-n", p.Namespace, "apply", "--server-side", "--field-manager=gitlane"}
	if forceConflicts {
		if err := log("Reconciliation explicitly reclaims configured fields on owned Gitlane resources\n"); err != nil {
			return err
		}
		for _, value := range objects {
			live, err := liveObject(ctx, runner, p, value)
			if err != nil {
				return err
			}
			if live == nil {
				continue
			}
			meta, _ := live["metadata"].(map[string]any)
			labels, _ := meta["labels"].(map[string]any)
			if labels["gitlane.io/project"] != p.ID || labels["app.kubernetes.io/managed-by"] != "gitlane" {
				return fmt.Errorf("reconciliation cannot reclaim fields on resources not owned by this Gitlane project")
			}
		}
		flags = append(flags, "--force-conflicts")
	}
	// Preflight the whole batch before the first persistent mutation.
	for _, value := range objects {
		content, err := json.Marshal(value)
		if err != nil {
			return err
		}
		text, err := runner.Run(ctx, "", content, "kubectl", append(append([]string{}, flags...), "--dry-run=server", "-f", "-")...)
		if logErr := log(text); logErr != nil {
			return logErr
		}
		if err != nil {
			return err
		}
	}
	if dryRun {
		return nil
	}
	for _, value := range objects {
		content, err := json.Marshal(value)
		if err != nil {
			return err
		}
		text, err := runner.Run(ctx, "", content, "kubectl", append(append([]string{}, flags...), "-f", "-")...)
		if logErr := log(text); logErr != nil {
			return logErr
		}
		if err != nil {
			return fmt.Errorf("apply failed; earlier resources may already be applied: %w", err)
		}
	}
	for _, value := range objects {
		if value["kind"] == "Deployment" {
			meta := value["metadata"].(map[string]any)
			text, err := runner.Run(ctx, "", nil, "kubectl", "-n", p.Namespace, "rollout", "status", "deployment/"+meta["name"].(string), "--timeout=120s")
			if logErr := log(text); logErr != nil {
				return logErr
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}
