package gitlane

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testRevision = "0123456789abcdef0123456789abcdef01234567"

type runnerFunc func(context.Context, string, []byte, string, ...string) (string, error)

func (f runnerFunc) Run(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
	return f(ctx, dir, input, binary, args...)
}

func testConfig() Config {
	return Config{WorkerNamespace: "ci", PollSeconds: 30, TimeoutSeconds: 30, Projects: []Project{{
		ID: "api", Name: "API", Repository: "https://github.com/example/api", Ref: "main",
		Path: "manifests", Namespace: "apps", Image: "node:22-alpine", Command: []string{"node", "--test"},
	}}}
}

func testEngine(t *testing.T, runner Runner) *Engine {
	t.Helper()
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return &Engine{Config: testConfig(), Store: store, Runner: runner, AllowDeploy: true}
}

type executionFixture struct {
	mu         sync.Mutex
	calls      []string
	jobFailed  bool
	wrongScope bool
}

func (f *executionFixture) Run(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
	command := binary + " " + strings.Join(args, " ")
	f.mu.Lock()
	f.calls = append(f.calls, command)
	f.mu.Unlock()
	switch {
	case binary == "git" && strings.Contains(command, " clone "):
		checkout := args[len(args)-1]
		if err := os.MkdirAll(filepath.Join(checkout, "manifests"), 0700); err != nil {
			return "", err
		}
		return "checked out\n", os.WriteFile(filepath.Join(checkout, "manifests", "app.yaml"), []byte("fixture"), 0600)
	case binary == "git" && strings.Contains(command, "rev-parse"):
		return testRevision + "\n", nil
	case strings.Contains(command, " get ") && strings.Contains(command, "--ignore-not-found"):
		return "", nil
	case strings.Contains(command, "get job"):
		if f.jobFailed {
			return `{"status":{"conditions":[{"type":"Failed","status":"True","message":"tests failed"}]}}`, nil
		}
		return `{"status":{"conditions":[{"type":"Complete","status":"True"}]}}`, nil
	case strings.Contains(command, "create --dry-run=client"):
		namespace := "apps"
		if f.wrongScope {
			namespace = "other"
		}
		value := object{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": object{"name": "api", "namespace": namespace}}
		content, _ := json.Marshal(value)
		return string(content), nil
	case strings.Contains(command, "--dry-run=server") && strings.Contains(command, "-o json"):
		return string(input), nil
	default:
		return "ok\n", nil
	}
}

func TestPipelinePinsRevisionAndDeploysOnlyAfterCI(t *testing.T) {
	fixture := &executionFixture{}
	engine := testEngine(t, fixture)
	if _, err := engine.Start(context.Background(), "api", "pipeline", true); err != nil {
		t.Fatal(err)
	}
	engine.Wait()
	run := engine.Store.List()[0]
	if run.Status != "succeeded" || run.Revision != testRevision || len(run.Resources) != 1 || run.EndedAt == nil {
		t.Fatalf("unexpected run: %+v", run)
	}
	calls := strings.Join(fixture.calls, "\n")
	ci := strings.Index(calls, "get job")
	deploy := strings.Index(calls, "apply --server-side")
	if ci < 0 || deploy < ci || !strings.Contains(calls, "rollout status deployment/api") {
		t.Fatalf("incorrect execution order:\n%s", calls)
	}
}

func TestFailedCIBlocksAllDeployment(t *testing.T) {
	fixture := &executionFixture{jobFailed: true}
	engine := testEngine(t, fixture)
	if _, err := engine.Start(context.Background(), "api", "pipeline", true); err != nil {
		t.Fatal(err)
	}
	engine.Wait()
	run := engine.Store.List()[0]
	if run.Status != "failed" || run.Phase != "ci" || !strings.Contains(run.Error, "tests failed") || len(run.Resources) != 0 {
		t.Fatalf("CI failure not preserved: %+v", run)
	}
	if strings.Contains(strings.Join(fixture.calls, "\n"), " apply ") {
		t.Fatal("deployment attempted after failed CI")
	}
}

func TestPlanHasNoJobOrPersistentApply(t *testing.T) {
	fixture := &executionFixture{}
	engine := testEngine(t, fixture)
	engine.AllowDeploy = false
	if _, err := engine.Start(context.Background(), "api", "plan", false); err != nil {
		t.Fatal(err)
	}
	engine.Wait()
	if engine.Store.List()[0].Status != "succeeded" {
		t.Fatal(engine.Store.List()[0].Error)
	}
	for _, call := range fixture.calls {
		if strings.Contains(call, " create -f -") || strings.Contains(call, "rollout status") ||
			(strings.Contains(call, " apply ") && !strings.Contains(call, "--dry-run=server")) {
			t.Fatalf("plan attempted mutation: %s", call)
		}
	}
}

func TestNamespaceViolationBlocksPreflightAndApply(t *testing.T) {
	fixture := &executionFixture{wrongScope: true}
	engine := testEngine(t, fixture)
	if _, err := engine.Start(context.Background(), "api", "sync", true); err != nil {
		t.Fatal(err)
	}
	engine.Wait()
	run := engine.Store.List()[0]
	if run.Status != "failed" || !strings.Contains(run.Error, "not apps") {
		t.Fatalf("unexpected outcome: %+v", run)
	}
	if strings.Contains(strings.Join(fixture.calls, "\n"), " apply ") {
		t.Fatal("namespace violation reached apply")
	}
}

func TestWritesRequireFlagConfirmationAndConfiguredProject(t *testing.T) {
	engine := testEngine(t, &executionFixture{})
	cases := []struct {
		id, action     string
		allow, confirm bool
	}{{"api", "pipeline", false, true}, {"api", "sync", true, false}, {"unknown", "plan", true, false}, {"api", "delete", true, true}}
	for _, tc := range cases {
		engine.AllowDeploy = tc.allow
		if _, err := engine.Start(context.Background(), tc.id, tc.action, tc.confirm); err == nil {
			t.Fatalf("unsafe request accepted: %+v", tc)
		}
	}
	if len(engine.Store.List()) != 0 {
		t.Fatal("rejected request created a run")
	}
}

func TestConcurrentRunsAreRejected(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	engine := testEngine(t, runnerFunc(func(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
		close(entered)
		<-release
		return "", errors.New("intentional fixture stop")
	}))
	if _, err := engine.Start(context.Background(), "api", "plan", false); err != nil {
		t.Fatal(err)
	}
	<-entered
	_, err := engine.Start(context.Background(), "api", "plan", false)
	close(release)
	engine.Wait()
	if err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("concurrent run not rejected: %v", err)
	}
}

func TestBatchPreflightFailurePreventsEveryPersistentApply(t *testing.T) {
	var calls []string
	runner := runnerFunc(func(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
		call := strings.Join(args, " ")
		calls = append(calls, call)
		if len(calls) == 2 {
			return "", errors.New("admission rejected second resource")
		}
		return "valid\n", nil
	})
	objects := []object{{"apiVersion": "v1", "kind": "ConfigMap", "metadata": object{"name": "first"}}, {"apiVersion": "v1", "kind": "ConfigMap", "metadata": object{"name": "second"}}}
	err := applyObjects(context.Background(), runner, testConfig().Projects[0], objects, false, false, func(string) error { return nil })
	if err == nil || len(calls) != 2 {
		t.Fatalf("unexpected preflight outcome: %v / %v", err, calls)
	}
	for _, call := range calls {
		if !strings.Contains(call, "--dry-run=server") {
			t.Fatal("persistent apply occurred before all preflights passed")
		}
	}
}

func TestJobChecksOutExactRevisionWithoutAPICredentials(t *testing.T) {
	job := jobManifest(testConfig().Projects[0], "ci", "gl-test", testRevision, 120)
	content, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	text := string(content)
	if !strings.Contains(text, testRevision) || !strings.Contains(text, `\"$GIT_REVISION\"`) ||
		!strings.Contains(text, `"automountServiceAccountToken":false`) ||
		!strings.Contains(text, `"runAsNonRoot":true`) || !strings.Contains(text, `"backoffLimit":0`) {
		t.Fatalf("Job lacks checkout or isolation safeguards: %s", text)
	}
}

func TestUnsupportedResourcesAndSymlinkEscapeFail(t *testing.T) {
	project := testConfig().Projects[0]
	for _, kind := range []string{"Secret", "Namespace", "RoleBinding", "StatefulSet"} {
		if _, err := validateObject(object{"kind": kind, "apiVersion": "v1"}, project); err == nil {
			t.Fatalf("unsupported kind accepted: %s", kind)
		}
	}
	checkout := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(checkout, "manifests")); err != nil {
		t.Fatal(err)
	}
	runner := runnerFunc(func(context.Context, string, []byte, string, ...string) (string, error) {
		t.Fatal("escaping manifests reached kubectl")
		return "", nil
	})
	if _, err := readManifests(context.Background(), runner, checkout, project); err == nil {
		t.Fatal("escaping symlink accepted")
	}
}

func TestManifestDecoderHandlesKubectlStreamsAndLists(t *testing.T) {
	for _, input := range []string{
		`{"kind":"Deployment"} {"kind":"Service"}`,
		`{"kind":"List","items":[{"kind":"Deployment"},{"kind":"Service"}]}`,
	} {
		objects, err := decodeObjects(input)
		if err != nil || len(objects) != 2 || objects[0]["kind"] != "Deployment" || objects[1]["kind"] != "Service" {
			t.Fatalf("multi-resource batch was not decoded: %v / %v", objects, err)
		}
	}
	for _, input := range []string{`{"kind":"Deployment"} broken`, `{"kind":"List","items":[42]}`} {
		if _, err := decodeObjects(input); err == nil {
			t.Fatalf("invalid manifest stream accepted: %s", input)
		}
	}
}

func TestStoreRestartInterruptsInsteadOfRetrying(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(Run{ID: "gl-test", Status: "running", StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	run := reopened.List()[0]
	if run.Status != "interrupted" || run.EndedAt == nil || run.Error == "" {
		t.Fatalf("restart did not preserve interruption: %+v", run)
	}
	content, err := os.ReadFile(filepath.Join(dir, "runs.json"))
	if err != nil || !strings.Contains(string(content), `"interrupted"`) {
		t.Fatal("interruption was not persisted")
	}
}

func TestStoreRejectsCorruptHistoryAndMultipleWriters(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "runs.json"), []byte("not JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenStore(dir); err == nil {
		t.Fatal("corrupt history was silently replaced")
	}
	dir = t.TempDir()
	first, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, err := OpenStore(dir); err == nil {
		t.Fatal("second writer accepted")
	}
}
