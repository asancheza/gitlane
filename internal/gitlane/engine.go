package gitlane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var revisionPattern = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)

type Engine struct {
	Config      Config
	Store       *Store
	Runner      Runner
	AllowDeploy bool
	mu          sync.Mutex
	busy        bool
	wg          sync.WaitGroup
}

func (e *Engine) Start(ctx context.Context, projectID, action string, confirmed bool) (Run, error) {
	if action != "pipeline" && action != "sync" && action != "plan" {
		return Run{}, fmt.Errorf("action must be pipeline, sync or plan")
	}
	if action != "plan" && (!e.AllowDeploy || !confirmed) {
		return Run{}, fmt.Errorf("deployment requires --allow-deploy and explicit confirmation")
	}
	var project *Project
	for i := range e.Config.Projects {
		if e.Config.Projects[i].ID == projectID {
			project = &e.Config.Projects[i]
			break
		}
	}
	if project == nil {
		return Run{}, fmt.Errorf("unknown project")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy {
		return Run{}, fmt.Errorf("engine is busy; only one operation may run at a time")
	}
	var entropy [8]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return Run{}, err
	}
	run := Run{ID: "gl-" + hex.EncodeToString(entropy[:]), ProjectID: projectID, Action: action, Status: "running", Phase: "checkout", StartedAt: time.Now().UTC(), Resources: []Resource{}}
	if err := e.Store.Put(run); err != nil {
		return Run{}, err
	}
	e.busy = true
	e.wg.Add(1)
	go func(p Project, run Run) {
		defer e.wg.Done()
		defer func() {
			e.mu.Lock()
			e.busy = false
			e.mu.Unlock()
		}()
		e.execute(ctx, p, run)
	}(*project, run)
	return run, nil
}

func (e *Engine) Wait() { e.wg.Wait() }

func (e *Engine) execute(parent context.Context, p Project, run Run) {
	ctx, cancel := context.WithTimeout(parent, time.Duration(e.Config.TimeoutSeconds)*time.Second)
	defer cancel()
	save := func(phase, text string) error {
		run.Phase = phase
		if len(run.Log) < 2<<20 {
			remaining := 2<<20 - len(run.Log)
			if len(text) > remaining {
				text = text[:remaining] + "\n[run log truncated at 2 MiB]\n"
			}
			run.Log += text
		}
		return e.Store.Put(run)
	}
	err := func() error {
		dir, err := os.MkdirTemp("", "gitlane-checkout-")
		if err != nil {
			return err
		}
		defer func() {
			if err := os.RemoveAll(dir); err != nil {
				slog.Error("checkout cleanup failed", "error", err)
			}
		}()
		checkout := dir + "/source"
		text, err := e.Runner.Run(ctx, "", nil, "git", "-c", "core.hooksPath=/dev/null", "clone", "--depth", "1", "--single-branch", "--branch", p.Ref, "--", p.Repository, checkout)
		if logErr := save("checkout", text); logErr != nil {
			return logErr
		}
		if err != nil {
			return err
		}
		text, err = e.Runner.Run(ctx, checkout, nil, "git", "rev-parse", "HEAD")
		if err != nil {
			return err
		}
		run.Revision = strings.TrimSpace(text)
		if !revisionPattern.MatchString(run.Revision) {
			return fmt.Errorf("Git returned an invalid revision")
		}
		if err := save("checkout", "Pinned revision "+run.Revision+"\n"); err != nil {
			return err
		}
		if run.Action == "pipeline" {
			if err := save("ci", "Starting isolated Kubernetes Job "+run.ID+"\n"); err != nil {
				return err
			}
			if err := runCI(ctx, e.Runner, p, e.Config, run.ID, run.Revision, func(text string) error { return save("ci", text) }); err != nil {
				return err
			}
		}
		if err := save("plan", "Rendering namespace-scoped manifests\n"); err != nil {
			return err
		}
		objects, err := readManifests(ctx, e.Runner, checkout, p)
		if err != nil {
			return err
		}
		for _, value := range objects {
			resource, err := validateObject(value, p)
			if err != nil {
				return err
			}
			if run.Action == "plan" {
				resource.Action = "plan"
			}
			run.Resources = append(run.Resources, resource)
		}
		phase := "deploy"
		if run.Action == "plan" {
			phase = "plan"
		}
		if err := save(phase, "Preflighting all resources with server-side dry run\n"); err != nil {
			return err
		}
		return applyObjects(ctx, e.Runner, p, objects, run.Action == "plan", func(text string) error { return save(phase, text) })
	}()
	now := time.Now().UTC()
	run.EndedAt = &now
	run.Status = "succeeded"
	if err != nil {
		run.Status = "failed"
		run.Error = err.Error()
	} else {
		run.Phase = "complete"
	}
	if err := e.Store.Put(run); err != nil {
		slog.Error("final run persistence failed; history must be inspected", "run", run.ID, "error", err)
	}
}

func (e *Engine) Poll(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(e.Config.PollSeconds) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !e.AllowDeploy {
				continue
			}
			for _, p := range e.Config.Projects {
				if !p.AutoSync {
					continue
				}
				probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				text, err := e.Runner.Run(probeCtx, "", nil, "git", "ls-remote", "--exit-code", "--", p.Repository, "refs/heads/"+p.Ref)
				cancel()
				if err != nil {
					slog.Error("Git polling failed", "project", p.ID, "error", err)
					continue
				}
				fields := strings.Fields(text)
				if len(fields) != 2 || !revisionPattern.MatchString(fields[0]) {
					slog.Error("Git polling returned an invalid branch response", "project", p.ID)
					continue
				}
				seen := false
				for _, run := range e.Store.List() {
					if run.ProjectID == p.ID && run.Action != "plan" && run.Revision == fields[0] {
						seen = true
						break
					}
				}
				if !seen {
					if _, err := e.Start(ctx, p.ID, "pipeline", true); err != nil {
						slog.Warn("automatic pipeline not started", "project", p.ID, "error", err)
					}
				}
			}
		}
	}
}
