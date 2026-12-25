package gitlane

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
)

type Runner interface {
	Run(context.Context, string, []byte, string, ...string) (string, error)
}

type ExecRunner struct{}

type limitedOutput struct {
	bytes.Buffer
	truncated bool
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	n := len(p)
	remaining := 1<<20 - b.Len()
	if len(p) > remaining {
		p = p[:remaining]
		b.truncated = true
	}
	_, _ = b.Buffer.Write(p)
	return n, nil
}

func (ExecRunner) Run(ctx context.Context, dir string, input []byte, binary string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	// Repository processes must not inherit the administrative API credential
	// or injected Git configuration. Kubernetes authentication is retained.
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(key, "GIT_") || key == "GITLANE_TOKEN" || key == "GH_TOKEN" || key == "GITHUB_TOKEN" {
			continue
		}
		cmd.Env = append(cmd.Env, value)
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	output := &limitedOutput{}
	diagnostics := &limitedOutput{}
	cmd.Stdout = output
	cmd.Stderr = diagnostics
	err := cmd.Run()
	text := output.String()
	if output.truncated {
		text += "\n[output truncated at 1 MiB]\n"
	}
	if err != nil {
		return text, fmt.Errorf("%s failed: %w: %s%s", binary, err, text, diagnostics.String())
	}
	if diagnostics.Len() > 0 {
		slog.Info("command diagnostic", "command", binary, "output", strings.TrimSpace(diagnostics.String()), "truncated", diagnostics.truncated)
	}
	return text, nil
}

var _ io.Writer = (*limitedOutput)(nil)
