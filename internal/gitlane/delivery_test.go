package gitlane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var operator = Principal{ID: "release-operator", Role: "operator"}
var approver = Principal{ID: "release-approver", Role: "approver"}

const fixtureDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func TestBuildContextRejectsCredentialSymlinks(t *testing.T) {
	root := t.TempDir()
	b := &BuildConfig{Context: ".", Dockerfile: "Dockerfile"}
	if err := os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := validateBuildContext(root, b); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/builder/key.pem", filepath.Join(root, "credential")); err != nil {
		t.Fatal(err)
	}
	if err := validateBuildContext(root, b); err == nil {
		t.Fatal("accepted a build context containing a credential symlink")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "outside")); err != nil {
		t.Fatal(err)
	}
	b.Context = "outside"
	if err := validateBuildContext(root, b); err == nil {
		t.Fatal("accepted a build context outside the checkout")
	}
}

func TestResumedJobRequiresMatchingExecution(t *testing.T) {
	p := advancedProject()
	expected := jobManifest(p, "gitlane-ci", "gl-test", testRevision, 300)
	actual, err := cloneObject(expected)
	if err != nil {
		t.Fatal(err)
	}
	actual["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["dnsPolicy"] = "ClusterFirst"
	if err := verifyJobSpec(actual, expected); err != nil {
		t.Fatal(err)
	}
	actual["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = "different:latest"
	if err := ownedJob(actual, expected); err != nil {
		t.Fatal(err)
	}
	if err := verifyJobSpec(actual, expected); err == nil {
		t.Fatal("resumed a changed execution")
	}
}

type deliveryFixture struct {
	mu              sync.Mutex
	live            map[string]object
	jobs            map[string]object
	calls           []string
	failStable      bool
	replicaConflict bool
}

func newDeliveryFixture() *deliveryFixture {
	return &deliveryFixture{live: map[string]object{}, jobs: map[string]object{}}
}
func (f *deliveryFixture) Run(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	command := binary + " " + strings.Join(args, " ")
	f.calls = append(f.calls, command)
	if binary == "git" {
		if strings.Contains(command, " clone ") {
			root := args[len(args)-1]
			if err := os.MkdirAll(filepath.Join(root, "manifests"), 0700); err != nil {
				return "", err
			}
			if err := os.WriteFile(filepath.Join(root, "Dockerfile"), []byte("FROM scratch\n"), 0600); err != nil {
				return "", err
			}
			return "", os.WriteFile(filepath.Join(root, "manifests", "app.yaml"), []byte("fixture"), 0600)
		}
		if strings.Contains(command, "rev-parse") {
			return testRevision, nil
		}
		return "", nil
	}
	namespace := args[1]
	if args[2] == "get" && args[3] == "job" {
		job := f.jobs[namespace+"/"+args[4]]
		if job == nil {
			return "", nil
		}
		copy, err := cloneObject(job)
		if err != nil {
			return "", err
		}
		copy["status"] = object{"conditions": []object{{"type": "Complete", "status": "True"}}}
		content, err := json.Marshal(copy)
		return string(content), err
	}
	if args[2] == "get" {
		value := f.live[namespace+"/"+args[3]]
		if value == nil {
			return "", nil
		}
		content, err := json.Marshal(value)
		return string(content), err
	}
	if args[2] == "logs" {
		if strings.Contains(command, "-c build") {
			return "GITLANE_ARTIFACT={\"containerimage.digest\":\"" + fixtureDigest + "\"}\n", nil
		}
		return "tests passed\n", nil
	}
	if args[2] == "create" && strings.Contains(command, "--dry-run=client") {
		value := object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": object{"name": "api", "namespace": namespace}, "spec": object{"replicas": float64(1), "selector": object{"matchLabels": object{"app": "api"}}, "template": object{"metadata": object{"labels": object{"app": "api"}}, "spec": object{"containers": []object{{"name": "web", "image": "example/api:latest"}}}}}}
		service := object{"apiVersion": "v1", "kind": "Service", "metadata": object{"name": "api", "namespace": namespace}, "spec": object{"type": "ClusterIP", "selector": object{"app": "api"}, "ports": []object{{"port": 80, "targetPort": 8080}}}}
		a, err := json.Marshal(value)
		if err != nil {
			return "", err
		}
		b, err := json.Marshal(service)
		return string(a) + "\n" + string(b), err
	}
	if args[2] == "create" {
		var job object
		if err := json.Unmarshal(input, &job); err != nil {
			return "", err
		}
		f.jobs[namespace+"/"+job["metadata"].(map[string]any)["name"].(string)] = job
		return "created", nil
	}
	if args[2] == "apply" {
		var value object
		if err := json.Unmarshal(input, &value); err != nil {
			return "", err
		}
		meta := value["metadata"].(map[string]any)
		live := f.live[namespace+"/"+strings.ToLower(value["kind"].(string))+"/"+meta["name"].(string)]
		if f.replicaConflict && value["kind"] == "Deployment" && live != nil && live["spec"].(map[string]any)["replicas"] != value["spec"].(map[string]any)["replicas"] && !strings.Contains(command, "--force-conflicts") {
			return "", fmt.Errorf("replicas conflict with another field manager")
		}
		if strings.Contains(command, "--dry-run=server") {
			return string(input), nil
		}
		f.live[namespace+"/"+strings.ToLower(value["kind"].(string))+"/"+meta["name"].(string)] = value
		return "applied\n", nil
	}
	if args[2] == "delete" {
		delete(f.live, namespace+"/"+args[3])
		return "deleted", nil
	}
	if args[2] == "rollout" {
		if f.failStable && args[4] == "deployment/api" {
			f.failStable = false
			return "", fmt.Errorf("stable rollout failed")
		}
		return "successfully rolled out\n", nil
	}
	return "", fmt.Errorf("unexpected fixture command: %s", command)
}

func advancedProject() Project {
	p := testConfig().Projects[0]
	p.Build = &BuildConfig{Address: "tcp://builder.example:1234", TLSSecret: "builder-tls", ImageRepository: "registry.example/api", Context: ".", Dockerfile: "Dockerfile", Container: "web"}
	p.Environments = []Environment{{Name: "dev", Namespace: "dev-apps", Path: "manifests"}, {Name: "staging", Namespace: "stage-apps", Path: "manifests", RequireApproval: true}, {Name: "production", Namespace: "prod-apps", Path: "manifests", RequireApproval: true}}
	return p
}

func finishRun(t *testing.T, e *Engine, request DeliveryRequest, actor Principal) Run {
	t.Helper()
	run, err := e.StartDelivery(context.Background(), request, actor)
	if err != nil {
		t.Fatal(err)
	}
	e.Wait()
	result, err := e.findRun(run.ID)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestArtifactPromotionApprovalAndStalePlan(t *testing.T) {
	fixture := newDeliveryFixture()
	e := testEngine(t, fixture)
	e.Config.Projects = []Project{advancedProject()}
	run := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "pipeline", Confirmed: true}, operator)
	if run.Status != "succeeded" || run.Artifact == nil || run.Artifact.Digest != fixtureDigest {
		t.Fatalf("artifact pipeline: %+v", run)
	}
	builds := len(fixture.jobs)
	promotion := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "promote", Environment: "staging", SourceRun: run.ID, Confirmed: true}, operator)
	if promotion.Status != "awaiting_approval" || promotion.Plan == nil || promotion.Artifact.Image != run.Artifact.Image || len(fixture.jobs) != builds {
		t.Fatalf("promotion did not reuse artifact: %+v", promotion)
	}
	request := DeliveryRequest{ProjectID: "api", Action: "apply", Environment: "staging", SourceRun: promotion.ID, Confirmed: true}
	if _, err := e.StartDelivery(context.Background(), request, operator); err == nil {
		t.Fatal("unapproved production mutation accepted")
	}
	if err := e.Approve(promotion.ID, Principal{ID: operator.ID, Role: "admin"}); err == nil {
		t.Fatal("self approval accepted")
	}
	if err := e.Approve(promotion.ID, approver); err != nil {
		t.Fatal(err)
	}
	applied := finishRun(t, e, request, operator)
	if applied.Status != "succeeded" {
		t.Fatalf("approved apply failed: %+v", applied)
	}
	if _, err := e.StartDelivery(context.Background(), DeliveryRequest{ProjectID: "api", Action: "promote", Environment: "production", SourceRun: run.ID, Confirmed: true}, operator); err == nil {
		t.Fatal("environment skip accepted")
	}
	stale := finishRun(t, e, request, operator)
	if stale.Status != "failed" || !strings.Contains(stale.Error, "stale plan") {
		t.Fatalf("stale approval reused: %+v", stale)
	}
	if len(e.Store.Audits()) < 5 {
		t.Fatal("audit evidence missing")
	}
	fixture.replicaConflict = true
	fixture.live["stage-apps/deployment/api"]["spec"].(map[string]any)["replicas"] = float64(3)
	reconcile := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "reconcile", Environment: "staging", Confirmed: true}, operator)
	if reconcile.Status != "awaiting_approval" || !reconcile.ForceConflicts {
		t.Fatalf("protected reconciliation skipped review: %+v", reconcile)
	}
	if err := e.Approve(reconcile.ID, approver); err != nil {
		t.Fatal(err)
	}
	reconciled := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "apply", Environment: "staging", SourceRun: reconcile.ID, Confirmed: true}, operator)
	if reconciled.Status != "succeeded" || !reconciled.ForceConflicts || fixture.live["stage-apps/deployment/api"]["spec"].(map[string]any)["replicas"] != float64(1) {
		t.Fatalf("reviewed reconciliation did not reclaim owned fields: %+v", reconciled)
	}
}

func TestDriftDetectionAndOptInCorrection(t *testing.T) {
	fixture := newDeliveryFixture()
	e := testEngine(t, fixture)
	initial := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "pipeline", Confirmed: true}, operator)
	if initial.Status != "succeeded" {
		t.Fatal(initial.Error)
	}
	fixture.live["apps/deployment/api"]["spec"].(map[string]any)["replicas"] = float64(3)
	fixture.replicaConflict = true
	e.pollOnce(context.Background())
	if len(e.Drifts()) != 1 || e.Drifts()[0].Status != "drifted" {
		t.Fatal("drift not detected")
	}
	if fixture.live["apps/deployment/api"]["spec"].(map[string]any)["replicas"] != float64(3) {
		t.Fatal("read-only detection mutated cluster")
	}
	e.Config.Projects[0].SelfHeal = true
	e.pollOnce(context.Background())
	e.Wait()
	if fixture.live["apps/deployment/api"]["spec"].(map[string]any)["replicas"] != float64(1) {
		t.Fatal("opt-in correction failed")
	}
	e.pollOnce(context.Background())
	if e.Drifts()[0].Status != "in_sync" {
		t.Fatal("reconciliation did not converge")
	}
}

func TestReconciliationCannotReclaimAnotherProjectsResources(t *testing.T) {
	fixture := newDeliveryFixture()
	e := testEngine(t, fixture)
	initial := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "pipeline", Confirmed: true}, operator)
	if initial.Status != "succeeded" {
		t.Fatal(initial.Error)
	}
	live := fixture.live["apps/deployment/api"]
	live["metadata"].(map[string]any)["labels"].(map[string]any)["gitlane.io/project"] = "different-project"
	live["spec"].(map[string]any)["replicas"] = float64(3)
	fixture.replicaConflict = true
	run := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "reconcile", Confirmed: true}, operator)
	if run.Status != "failed" || !strings.Contains(run.Error, "not owned") {
		t.Fatalf("foreign ownership was not rejected: %+v", run)
	}
	if live["spec"].(map[string]any)["replicas"] != float64(3) {
		t.Fatal("another project's resource was overwritten")
	}
}

func TestResumeAttachesToExistingPinnedJob(t *testing.T) {
	fixture := newDeliveryFixture()
	e := testEngine(t, fixture)
	p := e.Config.Projects[0]
	run := Run{ID: "gl-0123456789abcdef", ProjectID: p.ID, Environment: "default", Action: "pipeline", Status: "interrupted", Actor: operator.ID, Revision: testRevision, StartedAt: time.Now().UTC(), Resources: []Resource{}}
	fixture.jobs["ci/"+run.ID] = jobManifest(p, "ci", run.ID, testRevision, 30)
	if err := e.Store.Put(run); err != nil {
		t.Fatal(err)
	}
	resumed := finishRun(t, e, DeliveryRequest{ProjectID: p.ID, Action: "resume", SourceRun: run.ID, Confirmed: true}, operator)
	if resumed.ID != run.ID || resumed.Status != "succeeded" {
		t.Fatalf("resume failed: %+v", resumed)
	}
	for _, call := range fixture.calls {
		if strings.Contains(call, " create -f -") {
			t.Fatal("existing Job was recreated")
		}
	}
}

func TestCancellationStopsExecutionAndRemainsDurable(t *testing.T) {
	entered := make(chan struct{})
	runner := runnerFunc(func(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
		if binary == "git" {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "", nil
	})
	e := testEngine(t, runner)
	run, err := e.StartDelivery(context.Background(), DeliveryRequest{ProjectID: "api", Action: "pipeline", Confirmed: true}, operator)
	if err != nil {
		t.Fatal(err)
	}
	<-entered
	if err := e.Cancel(run.ID, operator); err != nil {
		t.Fatal(err)
	}
	e.Wait()
	finished, err := e.findRun(run.ID)
	if err != nil || finished.Status != "canceled" {
		t.Fatalf("cancellation lost: %+v / %v", finished, err)
	}
}

func TestProgressiveFailureRestoresAndVerifiesPreviousSnapshot(t *testing.T) {
	fixture := newDeliveryFixture()
	e := testEngine(t, fixture)
	initial := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "pipeline", Confirmed: true}, operator)
	if initial.Status != "succeeded" {
		t.Fatal(initial.Error)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer server.Close()
	e.Config.Projects[0].Progressive = &ProgressiveConfig{CanaryReplicas: 1, Checks: []Check{{Name: "availability", URL: server.URL}}, AutoRollback: true}
	fixture.failStable = true
	run := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "sync", Confirmed: true}, operator)
	if run.Status != "failed" || run.Rollback != "verified" {
		t.Fatalf("rollback evidence missing: %+v", run)
	}
	for key := range fixture.live {
		if strings.Contains(key, "canary") {
			t.Fatalf("canary leaked: %s", key)
		}
	}
}

func TestCanaryDoesNotOverwriteAChangedStableBaseline(t *testing.T) {
	fixture := newDeliveryFixture()
	e := testEngine(t, fixture)
	initial := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "pipeline", Confirmed: true}, operator)
	if initial.Status != "succeeded" {
		t.Fatal(initial.Error)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.mu.Lock()
		fixture.live["apps/deployment/api"]["spec"].(map[string]any)["replicas"] = float64(2)
		fixture.mu.Unlock()
		w.WriteHeader(200)
	}))
	defer server.Close()
	e.Config.Projects[0].Progressive = &ProgressiveConfig{CanaryReplicas: 1, Checks: []Check{{Name: "availability", URL: server.URL}}, AutoRollback: true}
	run := finishRun(t, e, DeliveryRequest{ProjectID: "api", Action: "sync", Confirmed: true}, operator)
	if run.Status != "failed" || !strings.Contains(run.Error, "stale plan") || run.Rollback != "" {
		t.Fatalf("changed baseline was not rejected: %+v", run)
	}
	if fixture.live["apps/deployment/api"]["spec"].(map[string]any)["replicas"] != float64(2) {
		t.Fatal("stable deployment was overwritten")
	}
}

func TestMetricGatesRejectMissingStaleAndNonFiniteSamples(t *testing.T) {
	now := time.Now()
	good := fmt.Sprintf(`{"status":"success","data":{"resultType":"vector","result":[{"value":[%d,"0.01"]}]}}`, now.Unix())
	value, err := metricValue([]byte(good), now)
	if err != nil || value != 0.01 {
		t.Fatal(value, err)
	}

	for _, body := range []string{
		`{"status":"success","data":{"resultType":"vector","result":[]}}`,
		strings.Replace(good, `"0.01"`, `"NaN"`, 1),
		strings.Replace(good, fmt.Sprint(now.Unix()), fmt.Sprint(now.Unix()-300), 1),
	} {
		if _, err := metricValue([]byte(body), now); err == nil {
			t.Fatal("unsafe metric sample accepted")
		}
	}
	max := 0.005
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(good)) }))
	defer server.Close()
	if err := verifyChecks(context.Background(), []Check{{Name: "errors", URL: server.URL, Query: "error_ratio", Max: &max}}, "apps", "api", "api", "gl-test", func(string) error { return nil }); err == nil {
		t.Fatal("metric threshold was not enforced")
	}
}

func TestVerificationWaitsForEndpointRoutingWithoutRetryingFailedGates(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })}
	defer server.Close()
	started := false
	err = verifyChecks(context.Background(), []Check{{Name: "availability", URL: "http://" + address}}, "apps", "api", "api", "gl-test", func(text string) error {
		if strings.Contains(text, "dial failure") && !started {
			listener, err := net.Listen("tcp", address)
			if err != nil {
				return err
			}
			started = true
			go func() {
				if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
					t.Errorf("endpoint server: %v", err)
				}
			}()
		}
		return nil
	})
	if err != nil || !started {
		t.Fatalf("endpoint propagation was not handled: %v", err)
	}
	var requests atomic.Int32
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(503) }))
	defer failed.Close()
	if err := verifyChecks(context.Background(), []Check{{Name: "availability", URL: failed.URL}}, "apps", "api", "api", "gl-test", func(string) error { return nil }); err == nil || requests.Load() != 1 {
		t.Fatal("a failed HTTP gate was retried or accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	err = verifyChecks(ctx, []Check{{Name: "availability", URL: "http://" + address}}, "apps", "api", "api", "gl-test", func(string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("endpoint wait did not cancel: %v", err)
	}
}
