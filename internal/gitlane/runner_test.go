package gitlane

import (
	"context"
	"strings"
	"testing"
)

func TestRunnerKeepsDiagnosticsOutOfMachineReadableOutput(t *testing.T) {
	output, err := (ExecRunner{}).Run(context.Background(), "", nil, "sh", "-c", `printf '{"status":"ok"}'; printf 'diagnostic\n' >&2`)
	if err != nil || output != `{"status":"ok"}` {
		t.Fatalf("stderr contaminated JSON: %q / %v", output, err)
	}
	output, err = (ExecRunner{}).Run(context.Background(), "", nil, "sh", "-c", `printf 'details' >&2; exit 1`)
	if err == nil || !strings.Contains(err.Error(), "details") {
		t.Fatalf("failure diagnostics lost: %q / %v", output, err)
	}
}

func TestRunnerDoesNotInheritAdministrativeOrInjectedGitCredentials(t *testing.T) {
	t.Setenv("GITLANE_TOKEN", "test-administrative-value")
	t.Setenv("GH_TOKEN", "test-github-value")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	_, err := (ExecRunner{}).Run(context.Background(), "", nil, "sh", "-c", `test -z "$GITLANE_TOKEN" && test -z "$GH_TOKEN" && test -z "$GIT_CONFIG_COUNT"`)
	if err != nil {
		t.Fatal(err)
	}
}
