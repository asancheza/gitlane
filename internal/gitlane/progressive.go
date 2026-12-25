package gitlane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func cloneObject(value object) (object, error) {
	content, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var result object
	err = json.Unmarshal(content, &result)
	return result, err
}

func substitute(value, namespace, deployment, service, id string) string {
	return strings.NewReplacer("{namespace}", namespace, "{deployment}", deployment, "{service}", service, "{run}", id).Replace(value)
}

func verifyChecks(ctx context.Context, checks []Check, namespace, deployment, service, id string, log func(string) error) error {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, check := range checks {
		address, err := url.Parse(substitute(check.URL, namespace, deployment, service, id))
		if err != nil {
			return err
		}
		if check.Query != "" {
			query := address.Query()
			query.Set("query", substitute(check.Query, namespace, deployment, service, id))
			address.RawQuery = query.Encode()
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
		if err != nil {
			return err
		}
		if check.TokenFile != "" {
			content, err := os.ReadFile(check.TokenFile)
			if err != nil {
				return err
			}
			request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(content)))
		}
		// Only dial failures are retried while new Service routing propagates.
		var response *http.Response
		for attempt := 0; ; attempt++ {
			response, err = client.Do(request)
			if err == nil {
				break
			}
			var dialError *net.OpError
			if attempt >= 7 || !errors.As(err, &dialError) || dialError.Op != "dial" {
				return fmt.Errorf("verification %s: %w", check.Name, err)
			}
			if err := log(check.Name + ": waiting for endpoint routing after a dial failure\n"); err != nil {
				return err
			}
			timer := time.NewTimer(time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 1<<20+1))
		closeErr := response.Body.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if len(body) > 1<<20 {
			return fmt.Errorf("verification response too large")
		}
		status := check.Status
		if status == 0 {
			status = 200
		}
		if response.StatusCode != status {
			return fmt.Errorf("verification %s: HTTP %d, expected %d", check.Name, response.StatusCode, status)
		}
		detail := "HTTP check passed"
		if check.Query != "" {
			value, err := metricValue(body, time.Now())
			if err != nil {
				return fmt.Errorf("verification %s: %w", check.Name, err)
			}
			if (check.Min != nil && value < *check.Min) || (check.Max != nil && value > *check.Max) {
				return fmt.Errorf("verification %s: metric %g is outside configured thresholds", check.Name, value)
			}
			detail = fmt.Sprintf("metric %g within thresholds", value)
		}
		if err := log(check.Name + ": " + detail + "\n"); err != nil {
			return err
		}
	}
	return nil
}

func metricValue(body []byte, now time.Time) (float64, error) {
	var response struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		return 0, err
	}
	if response.Status != "success" {
		return 0, fmt.Errorf("Prometheus query did not succeed")
	}
	var sample []json.RawMessage
	switch response.Data.ResultType {
	case "scalar":
		if err := json.Unmarshal(response.Data.Result, &sample); err != nil {
			return 0, err
		}
	case "vector":
		var results []struct {
			Value []json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(response.Data.Result, &results); err != nil {
			return 0, err
		}
		if len(results) != 1 {
			return 0, fmt.Errorf("Prometheus gate requires exactly one sample, got %d", len(results))
		}
		sample = results[0].Value
	default:
		return 0, fmt.Errorf("Prometheus gate requires scalar or single-series vector")
	}
	if len(sample) != 2 {
		return 0, fmt.Errorf("invalid Prometheus sample")
	}
	var timestamp float64
	var text string
	if err := json.Unmarshal(sample[0], &timestamp); err != nil {
		return 0, err
	}
	if err := json.Unmarshal(sample[1], &text); err != nil {
		return 0, err
	}
	if math.IsNaN(timestamp) || math.IsInf(timestamp, 0) || timestamp < float64(now.Unix()-120) || timestamp > float64(now.Unix()+30) {
		return 0, fmt.Errorf("Prometheus sample is stale or from the future")
	}
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("Prometheus sample must be finite")
	}
	return value, nil
}

func canaryObjects(p Project, objects []object, id string) ([]object, string, string, string, error) {
	var deployment object
	for _, value := range objects {
		if value["kind"] == "Deployment" {
			if deployment != nil {
				return nil, "", "", "", fmt.Errorf("progressive delivery currently supports exactly one Deployment")
			}
			deployment = value
		}
	}
	if deployment == nil {
		return nil, "", "", "", fmt.Errorf("progressive delivery requires a Deployment")
	}
	stableName := deployment["metadata"].(map[string]any)["name"].(string)
	base := stableName
	if len(base) > 40 {
		base = base[:40]
	}
	name := base + "-canary-" + id[len(id)-8:]
	canary, err := cloneObject(deployment)
	if err != nil {
		return nil, "", "", "", err
	}
	meta := canary["metadata"].(map[string]any)
	meta["name"] = name
	meta["labels"].(map[string]any)["gitlane.io/run"] = id
	spec := canary["spec"].(map[string]any)
	spec["replicas"] = p.Progressive.CanaryReplicas
	template := spec["template"].(map[string]any)
	originalLabels, _ := template["metadata"].(map[string]any)["labels"].(map[string]any)
	labels := object{"gitlane.io/canary": id}
	spec["selector"] = object{"matchLabels": labels}
	templateMeta := template["metadata"].(map[string]any)
	templateMeta["labels"] = labels
	var service object
	stableService := ""
	for _, value := range objects {
		if value["kind"] != "Service" {
			continue
		}
		serviceSpec, _ := value["spec"].(map[string]any)
		selector, _ := serviceSpec["selector"].(map[string]any)
		if len(selector) == 0 {
			return nil, "", "", "", fmt.Errorf("progressive delivery requires selector-based Services")
		}
		matchesStable, matchesCanary := true, true
		for key, value := range selector {
			if originalLabels[key] != value {
				matchesStable = false
			}
			if labels[key] != value {
				matchesCanary = false
			}
		}
		if matchesCanary {
			return nil, "", "", "", fmt.Errorf("stable Service would route to the canary")
		}
		if matchesStable && service == nil {
			service = value
			stableService = value["metadata"].(map[string]any)["name"].(string)
		}
	}
	if service == nil {
		return nil, "", "", "", fmt.Errorf("progressive delivery requires a matching ClusterIP Service")
	}
	canaryService, err := cloneObject(service)
	if err != nil {
		return nil, "", "", "", err
	}
	serviceMeta := canaryService["metadata"].(map[string]any)
	serviceMeta["name"] = name
	serviceMeta["labels"].(map[string]any)["gitlane.io/run"] = id
	serviceSpec := canaryService["spec"].(map[string]any)
	serviceSpec["selector"] = labels
	for _, field := range []string{"clusterIP", "clusterIPs", "ipFamilies", "ipFamilyPolicy"} {
		delete(serviceSpec, field)
	}
	return []object{canary, canaryService}, stableName, stableService, name, nil
}

func cleanupCanary(ctx context.Context, runner Runner, p Project, objects []object, id string) error {
	for _, value := range objects {
		live, err := liveObject(ctx, runner, p, value)
		if err != nil {
			return err
		}
		if live == nil {
			continue
		}
		meta := live["metadata"].(map[string]any)
		labels, _ := meta["labels"].(map[string]any)
		if labels["gitlane.io/run"] != id || labels["gitlane.io/project"] != p.ID {
			return fmt.Errorf("canary cleanup ownership mismatch")
		}
		if _, err := runner.Run(ctx, "", nil, "kubectl", "-n", p.Namespace, "delete", strings.ToLower(value["kind"].(string))+"/"+meta["name"].(string), "--wait=true", "--timeout=30s"); err != nil {
			return err
		}
	}
	return nil
}

func progressiveApply(ctx context.Context, runner Runner, p Project, run *Run, log func(string) error) (result error) {
	objects, err := planObjects(run.Plan)
	if err != nil {
		return err
	}
	for _, diff := range run.Plan.Diffs {
		if diff.Kind == "ConfigMap" && diff.Action != "unchanged" {
			return fmt.Errorf("progressive delivery cannot change shared ConfigMaps; use versioned configuration first")
		}
	}
	if p.Progressive.AutoRollback {
		for _, before := range run.Plan.Before {
			if string(before) == "null" {
				return fmt.Errorf("automatic rollback needs an existing baseline for every resource")
			}
		}
	}
	canaries, stable, stableService, service, err := canaryObjects(p, objects, run.ID)
	if err != nil {
		return err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 70*time.Second)
		defer cancel()
		if err := cleanupCanary(cleanupCtx, runner, p, canaries, run.ID); err != nil {
			result = fmt.Errorf("%v; canary cleanup failed: %w", result, err)
		}
	}()
	if err := log("Creating isolated replica canary; stable traffic is unchanged\n"); err != nil {
		return err
	}
	if err := applyObjects(ctx, runner, p, canaries, false, false, log); err != nil {
		return err
	}
	if err := verifyChecks(ctx, p.Progressive.Checks, p.Namespace, canaries[0]["metadata"].(map[string]any)["name"].(string), service, run.ID, log); err != nil {
		return err
	}
	if time.Since(run.Plan.CreatedAt) > 30*time.Minute {
		return fmt.Errorf("reviewed plan expired during canary verification")
	}
	if err := checkBaseline(ctx, runner, p, run.Plan); err != nil {
		return err
	}
	if err := log("Canary gates passed; applying the stable workload\n"); err != nil {
		return err
	}
	err = applyObjects(ctx, runner, p, objects, false, run.ForceConflicts, log)
	if err == nil {
		err = verifyChecks(ctx, p.Progressive.Checks, p.Namespace, stable, stableService, run.ID, log)
	}
	if err == nil {
		return nil
	}
	if !p.Progressive.AutoRollback || ctx.Err() != nil {
		return err
	}
	rollbackCtx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	before := make([]object, 0, len(run.Plan.Before))
	for _, raw := range run.Plan.Before {
		var value object
		if decodeErr := json.Unmarshal(raw, &value); decodeErr != nil {
			return decodeErr
		}
		before = append(before, value)
	}
	if rollbackErr := applyObjects(rollbackCtx, runner, p, before, false, run.ForceConflicts, log); rollbackErr != nil {
		run.Rollback = "failed"
		return fmt.Errorf("%v; rollback failed: %w", err, rollbackErr)
	}
	if rollbackErr := verifyChecks(rollbackCtx, p.Progressive.Checks, p.Namespace, stable, stableService, run.ID, log); rollbackErr != nil {
		run.Rollback = "failed"
		return fmt.Errorf("%v; rollback verification failed: %w", err, rollbackErr)
	}
	run.Rollback = "verified"
	return fmt.Errorf("%w; previous resource snapshots restored and verified", err)
}
