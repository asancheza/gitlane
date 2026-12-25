package gitlane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"
)

type Change struct {
	Path   string          `json:"path"`
	Before json.RawMessage `json:"before"`
	After  json.RawMessage `json:"after"`
}

type ResourceDiff struct {
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Action  string   `json:"action"`
	Changes []Change `json:"changes"`
}

type Plan struct {
	Hash       string            `json:"hash"`
	Baseline   string            `json:"baseline"`
	CreatedAt  time.Time         `json:"createdAt"`
	Objects    []json.RawMessage `json:"objects"`
	Before     []json.RawMessage `json:"before"`
	Diffs      []ResourceDiff    `json:"diffs"`
	ApprovedBy string            `json:"approvedBy,omitempty"`
	ApprovedAt *time.Time        `json:"approvedAt,omitempty"`
}

func cleanObject(value object) object {
	delete(value, "status")
	if meta, ok := value["metadata"].(map[string]any); ok {
		for _, key := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "managedFields", "selfLink"} {
			delete(meta, key)
		}
		if annotations, ok := meta["annotations"].(map[string]any); ok {
			delete(annotations, "kubectl.kubernetes.io/last-applied-configuration")
			if len(annotations) == 0 {
				delete(meta, "annotations")
			}
		}
	}
	return value
}

func canonical(value any) (json.RawMessage, error) { return json.Marshal(value) }
func checksum(value any) (string, error) {
	content, err := canonical(value)
	if err != nil {
		return "", err
	}
	hash := sha256.Sum256(content)
	return hex.EncodeToString(hash[:]), nil
}

func liveObject(ctx context.Context, runner Runner, p Project, value object) (object, error) {
	meta := value["metadata"].(map[string]any)
	text, err := runner.Run(ctx, "", nil, "kubectl", "-n", p.Namespace, "get", strings.ToLower(value["kind"].(string))+"/"+meta["name"].(string), "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var live object
	if err := json.Unmarshal([]byte(text), &live); err != nil {
		return nil, fmt.Errorf("decode live resource: %w", err)
	}
	return cleanObject(live), nil
}

func diffValues(path string, before, after any, changes *[]Change) error {
	if reflect.DeepEqual(before, after) {
		return nil
	}
	oldMap, oldOK := before.(map[string]any)
	newMap, newOK := after.(map[string]any)
	if oldOK && newOK {
		keys := map[string]bool{}
		for k := range oldMap {
			keys[k] = true
		}
		for k := range newMap {
			keys[k] = true
		}
		sorted := make([]string, 0, len(keys))
		for k := range keys {
			sorted = append(sorted, k)
		}
		sort.Strings(sorted)
		for _, k := range sorted {
			escaped := strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")
			if err := diffValues(path+"/"+escaped, oldMap[k], newMap[k], changes); err != nil {
				return err
			}
		}
		return nil
	}
	old, err := canonical(before)
	if err != nil {
		return err
	}
	next, err := canonical(after)
	if err != nil {
		return err
	}
	*changes = append(*changes, Change{Path: path, Before: old, After: next})
	return nil
}

func makePlan(ctx context.Context, runner Runner, p Project, objects []object, revision string, log func(string) error) (*Plan, error) {
	plan := &Plan{CreatedAt: time.Now().UTC(), Objects: []json.RawMessage{}, Before: []json.RawMessage{}, Diffs: []ResourceDiff{}}
	if err := log("Read-only desired-state projection permits field ownership conflicts; ordinary deployment still enforces ownership\n"); err != nil {
		return nil, err
	}
	for _, value := range objects {
		before, err := liveObject(ctx, runner, p, value)
		if err != nil {
			return nil, err
		}
		content, err := canonical(value)
		if err != nil {
			return nil, err
		}
		text, err := runner.Run(ctx, "", content, "kubectl", "-n", p.Namespace, "apply", "--server-side", "--field-manager=gitlane", "--force-conflicts", "--dry-run=server", "-f", "-", "-o", "json")
		if err != nil {
			return nil, err
		}
		var after object
		if err := json.Unmarshal([]byte(text), &after); err != nil {
			return nil, fmt.Errorf("decode server-side plan: %w", err)
		}
		beforeRaw, err := canonical(before)
		if err != nil {
			return nil, err
		}
		plan.Objects = append(plan.Objects, content)
		plan.Before = append(plan.Before, beforeRaw)
		meta := value["metadata"].(map[string]any)
		diff := ResourceDiff{Kind: value["kind"].(string), Name: meta["name"].(string), Action: "update", Changes: []Change{}}
		if err := diffValues("", before, cleanObject(after), &diff.Changes); err != nil {
			return nil, err
		}
		if before == nil {
			diff.Action = "create"
		} else if len(diff.Changes) == 0 {
			diff.Action = "unchanged"
		}
		plan.Diffs = append(plan.Diffs, diff)
		if err := log(fmt.Sprintf("%s %s/%s: %d semantic change(s)\n", diff.Action, diff.Kind, diff.Name, len(diff.Changes))); err != nil {
			return nil, err
		}
	}
	var err error
	plan.Baseline, err = checksum(plan.Before)
	if err != nil {
		return nil, err
	}
	plan.Hash, err = checksum(struct {
		Revision, Namespace, Path string
		Objects, Before           []json.RawMessage
	}{revision, p.Namespace, p.Path, plan.Objects, plan.Before})
	return plan, err
}

func planObjects(plan *Plan) ([]object, error) {
	if plan == nil {
		return nil, fmt.Errorf("a persisted delivery plan is required")
	}
	result := make([]object, 0, len(plan.Objects))
	for _, raw := range plan.Objects {
		var value object
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		result = append(result, value)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("delivery plan has no resources")
	}
	return result, nil
}

func checkBaseline(ctx context.Context, runner Runner, p Project, plan *Plan) error {
	objects, err := planObjects(plan)
	if err != nil {
		return err
	}
	var before []json.RawMessage
	for _, value := range objects {
		if _, err := validateObject(value, p); err != nil {
			return err
		}
		live, err := liveObject(ctx, runner, p, value)
		if err != nil {
			return err
		}
		raw, err := canonical(live)
		if err != nil {
			return err
		}
		before = append(before, raw)
	}
	hash, err := checksum(before)
	if err != nil {
		return err
	}
	if hash != plan.Baseline {
		return fmt.Errorf("stale plan: live desired-state fields changed; create and approve a new plan")
	}
	return nil
}
