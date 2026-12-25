package gitlane

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var digestPattern = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

func validateBuildContext(checkout string, b *BuildConfig) error {
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return err
	}
	contextDir, err := filepath.EvalSymlinks(filepath.Join(root, b.Context))
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(root, contextDir)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("build context escapes the checkout")
	}
	if err := filepath.WalkDir(contextDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("build context symlinks are not supported: %s", path)
		}
		return nil
	}); err != nil {
		return err
	}
	info, err := os.Stat(filepath.Join(contextDir, b.Dockerfile))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("Dockerfile must be a regular file")
	}
	return nil
}

func buildJob(p Project, config Config, id, revision string) object {
	job := jobManifest(p, config.WorkerNamespace, id, revision, config.TimeoutSeconds)
	b := p.Build
	spec := job["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
	container := spec["containers"].([]object)[0]
	container["name"] = "build"
	container["image"] = "moby/buildkit:v0.24.0-rootless"
	container["command"] = []string{"sh", "-ec", `buildctl --addr "$BUILDKIT_ADDRESS" --tlscacert /builder/ca.pem --tlscert /builder/cert.pem --tlskey /builder/key.pem --tlsservername "$BUILDKIT_SERVER" build --frontend dockerfile.v0 --local "context=/workspace/source/$BUILD_CONTEXT" --local "dockerfile=/workspace/source/$BUILD_CONTEXT" --opt "filename=$BUILD_DOCKERFILE" --output "type=image,name=$IMAGE_REPOSITORY:$GITLANE_REVISION,push=true" --metadata-file /workspace/artifact.json; printf '\nGITLANE_ARTIFACT='; cat /workspace/artifact.json; printf '\n'`}
	endpoint, _ := url.Parse(b.Address)
	container["env"] = append(container["env"].([]object), object{"name": "BUILDKIT_ADDRESS", "value": b.Address}, object{"name": "BUILDKIT_SERVER", "value": endpoint.Hostname()}, object{"name": "BUILD_CONTEXT", "value": b.Context}, object{"name": "BUILD_DOCKERFILE", "value": b.Dockerfile}, object{"name": "IMAGE_REPOSITORY", "value": b.ImageRepository})
	spec["volumes"] = append(spec["volumes"].([]object), object{"name": "builder-tls", "secret": object{"secretName": b.TLSSecret}})
	container["volumeMounts"] = append(container["volumeMounts"].([]object), object{"name": "builder-tls", "mountPath": "/builder", "readOnly": true})
	if b.RegistrySecret != "" {
		spec["volumes"] = append(spec["volumes"].([]object), object{"name": "registry", "secret": object{"secretName": b.RegistrySecret, "items": []object{{"key": ".dockerconfigjson", "path": "config.json"}}}})
		container["volumeMounts"] = append(container["volumeMounts"].([]object), object{"name": "registry", "mountPath": "/registry", "readOnly": true})
		container["env"] = append(container["env"].([]object), object{"name": "DOCKER_CONFIG", "value": "/registry"})
	}
	return job
}

func buildArtifact(ctx context.Context, runner Runner, p Project, config Config, id, revision string, log func(string) error) (*Artifact, error) {
	text, err := runJob(ctx, runner, buildJob(p, config, id+"-build", revision), config.WorkerNamespace, id+"-build", "build", log)
	if err != nil {
		return nil, err
	}
	marker := "GITLANE_ARTIFACT="
	if strings.Count(text, marker) != 1 {
		return nil, fmt.Errorf("build must produce exactly one artifact metadata record")
	}
	_, metadata, _ := strings.Cut(text, marker)
	var value struct {
		Digest string `json:"containerimage.digest"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(metadata)), &value); err != nil {
		return nil, fmt.Errorf("decode build provenance: %w", err)
	}
	if !digestPattern.MatchString(value.Digest) {
		return nil, fmt.Errorf("builder did not report a valid immutable image digest")
	}
	return &Artifact{Repository: p.Build.ImageRepository, Digest: value.Digest, Revision: revision, BuildRun: id, Image: p.Build.ImageRepository + "@" + value.Digest}, nil
}

func pinArtifact(objects []object, p Project, artifact *Artifact) error {
	if artifact == nil {
		return nil
	}
	if p.Build == nil || artifact.Repository != p.Build.ImageRepository || !digestPattern.MatchString(artifact.Digest) || artifact.Image != artifact.Repository+"@"+artifact.Digest {
		return fmt.Errorf("artifact does not match the project's configured registry")
	}
	matched := 0
	for _, value := range objects {
		if value["kind"] != "Deployment" {
			continue
		}
		spec, _ := value["spec"].(map[string]any)
		template, _ := spec["template"].(map[string]any)
		pod, _ := template["spec"].(map[string]any)
		containers, _ := pod["containers"].([]any)
		for _, item := range containers {
			container, ok := item.(map[string]any)
			if !ok {
				return fmt.Errorf("invalid deployment container")
			}
			if container["name"] == p.Build.Container {
				container["image"] = artifact.Image
				matched++
			}
		}
	}
	if matched == 0 {
		return fmt.Errorf("target container %q not found in deployment manifests", p.Build.Container)
	}
	return nil
}
