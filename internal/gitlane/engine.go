package gitlane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

var revisionPattern = regexp.MustCompile(`^[a-f0-9]{40}([a-f0-9]{24})?$`)

type DeliveryRequest struct {
	ProjectID   string `json:"projectId"`
	Action      string `json:"action"`
	Confirmed   bool   `json:"confirmed"`
	Environment string `json:"environment,omitempty"`
	SourceRun   string `json:"sourceRun,omitempty"`
}

type DriftState struct {
	ProjectID   string         `json:"projectId"`
	Environment string         `json:"environment"`
	Status      string         `json:"status"`
	CheckedAt   time.Time      `json:"checkedAt"`
	Diffs       []ResourceDiff `json:"diffs"`
	Error       string         `json:"error,omitempty"`
}

type Engine struct {
	Config      Config
	Store       *Store
	Runner      Runner
	AllowDeploy bool
	mu          sync.Mutex
	busy        bool
	wg          sync.WaitGroup
	active      map[string]context.CancelFunc
	cancelled   map[string]bool
	drift       map[string]DriftState
}

func (e *Engine) Start(ctx context.Context, projectID, action string, confirmed bool) (Run, error) {
	return e.StartDelivery(ctx, DeliveryRequest{ProjectID: projectID, Action: action, Confirmed: confirmed}, Principal{ID: "admin", Role: "admin"})
}

func (e *Engine) project(id, environment string) (Project, Environment, error) {
	for _, p := range e.Config.Projects {
		if p.ID == id {
			return p.Target(environment)
		}
	}
	return Project{}, Environment{}, fmt.Errorf("unknown project")
}

func (e *Engine) findRun(id string) (Run, error) {
	for _, run := range e.Store.List() {
		if run.ID == id {
			return run, nil
		}
	}
	return Run{}, fmt.Errorf("unknown run")
}

func (e *Engine) latestSuccessful(project, environment string) (Run, error) {
	for _, run := range e.Store.List() {
		if run.ProjectID == project && run.Environment == environment && run.Status == "succeeded" && run.Action != "plan" && run.Action != "drift" && run.Plan != nil {
			return run, nil
		}
	}
	return Run{}, fmt.Errorf("no successful desired-state snapshot exists for this environment")
}

func (e *Engine) StartDelivery(parent context.Context, request DeliveryRequest, actor Principal) (Run, error) {
	action := request.Action
	if !actor.Can("operate") {
		return Run{}, fmt.Errorf("operator role required")
	}
	if action != "pipeline" && action != "sync" && action != "plan" && action != "apply" && action != "promote" && action != "drift" && action != "reconcile" && action != "resume" {
		return Run{}, fmt.Errorf("unknown delivery action")
	}
	if action != "plan" && action != "drift" && (!e.AllowDeploy || !request.Confirmed) {
		return Run{}, fmt.Errorf("deployment requires --allow-deploy and explicit confirmation")
	}
	p, env, err := e.project(request.ProjectID, request.Environment)
	if err != nil {
		return Run{}, err
	}
	if (action == "pipeline" || action == "sync") && env.Name != p.Targets()[0].Name {
		return Run{}, fmt.Errorf("use immutable artifact promotion for later environments")
	}
	if action == "sync" && p.Build != nil {
		return Run{}, fmt.Errorf("build-enabled projects require pipeline, promotion or an artifact-backed plan")
	}
	var run Run
	if action == "resume" {
		run, err = e.findRun(request.SourceRun)
		if err != nil {
			return Run{}, err
		}
		if run.ProjectID != p.ID || run.Environment != env.Name || (run.Status != "interrupted" && run.Status != "canceled") {
			return Run{}, fmt.Errorf("only interrupted or canceled operations in the same project/environment can be resumed")
		}
		run.Status = "running"
		run.EndedAt = nil
		run.Error = ""
	} else {
		var entropy [8]byte
		if _, err := rand.Read(entropy[:]); err != nil {
			return Run{}, err
		}
		run = Run{ID: "gl-" + hex.EncodeToString(entropy[:]), ProjectID: p.ID, Environment: env.Name, Actor: actor.ID, Action: action, Status: "running", Phase: "checkout", StartedAt: time.Now().UTC(), Resources: []Resource{}, SourceRun: request.SourceRun}
		switch action {
		case "apply":
			source, err := e.findRun(request.SourceRun)
			if err != nil {
				return Run{}, err
			}
			if source.ProjectID != p.ID || source.Environment != env.Name || source.Plan == nil || (source.Status != "succeeded" && source.Status != "awaiting_approval" && source.Status != "approved") {
				return Run{}, fmt.Errorf("apply requires a completed or pending plan in the same environment")
			}
			if time.Since(source.Plan.CreatedAt) > 30*time.Minute {
				return Run{}, fmt.Errorf("plan expired; create a fresh plan")
			}
			if env.RequireApproval && source.Plan.ApprovedBy == "" {
				return Run{}, fmt.Errorf("environment requires an independently approved plan")
			}
			if env.Name != p.Targets()[0].Name && source.Artifact == nil {
				return Run{}, fmt.Errorf("later environments require an immutable promoted artifact")
			}
			run.Plan = source.Plan
			run.Revision = source.Revision
			run.Artifact = source.Artifact
			run.Phase = "deploy"
			run.ForceConflicts = source.ForceConflicts
		case "promote":
			source, err := e.findRun(request.SourceRun)
			if err != nil {
				return Run{}, err
			}
			if source.ProjectID != p.ID || source.Status != "succeeded" || source.Artifact == nil || source.Plan == nil || source.Action == "plan" || source.Action == "drift" {
				return Run{}, fmt.Errorf("promotion requires a successfully deployed immutable artifact")
			}
			targets := p.Targets()
			valid := false
			for i, target := range targets {
				if target.Name == env.Name && i > 0 && targets[i-1].Name == source.Environment {
					valid = true
				}
			}
			if !valid {
				return Run{}, fmt.Errorf("promotion must advance exactly one configured environment")
			}
			run.Artifact = source.Artifact
			run.Revision = source.Revision
		case "reconcile", "drift":
			run.ForceConflicts = action == "reconcile"
			source, err := e.latestSuccessful(p.ID, env.Name)
			if err != nil {
				return Run{}, err
			}
			run.SourceRun = source.ID
			run.Revision = source.Revision
			run.Artifact = source.Artifact
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy {
		return Run{}, fmt.Errorf("engine is busy; only one operation may run at a time")
	}
	if err := e.Store.Audit(actor.ID, action, run.ID, "accepted"); err != nil {
		return Run{}, err
	}
	if err := e.Store.Put(run); err != nil {
		return Run{}, err
	}
	if e.active == nil {
		e.active = map[string]context.CancelFunc{}
		e.cancelled = map[string]bool{}
	}
	ctx, cancel := context.WithCancel(parent)
	e.active[run.ID] = cancel
	e.cancelled[run.ID] = false
	e.busy = true
	e.wg.Add(1)
	go func(run Run) {
		defer e.wg.Done()
		defer cancel()
		defer func() {
			e.mu.Lock()
			delete(e.active, run.ID)
			delete(e.cancelled, run.ID)
			e.busy = false
			e.mu.Unlock()
		}()
		e.execute(ctx, p, env, run)
	}(run)
	return run, nil
}

func (e *Engine) Wait() { e.wg.Wait() }

func (e *Engine) Approve(id string, actor Principal) error {
	if !actor.Can("approve") {
		return fmt.Errorf("approver role required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, active := e.active[id]; active {
		return fmt.Errorf("plan is still completing; retry approval after the worker settles")
	}
	run, err := e.findRun(id)
	if err != nil {
		return err
	}
	if run.Plan == nil || (run.Status != "succeeded" && run.Status != "awaiting_approval") {
		return fmt.Errorf("run has no completed reviewable plan")
	}
	if actor.ID == run.Actor {
		return fmt.Errorf("plan initiator cannot approve their own plan")
	}
	if time.Since(run.Plan.CreatedAt) > 30*time.Minute {
		return fmt.Errorf("plan expired")
	}
	if err := e.Store.Audit(actor.ID, "approve", id, run.Plan.Hash); err != nil {
		return err
	}
	now := time.Now().UTC()
	run.Plan.ApprovedBy = actor.ID
	run.Plan.ApprovedAt = &now
	if run.Status == "awaiting_approval" {
		run.Status = "approved"
	}
	return e.Store.Put(run)
}

func (e *Engine) Cancel(id string, actor Principal) error {
	if !actor.Can("operate") {
		return fmt.Errorf("operator role required")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	run, err := e.findRun(id)
	if err != nil {
		return err
	}
	if run.Status != "running" && run.Status != "awaiting_approval" && run.Status != "approved" {
		return fmt.Errorf("run is not active or waiting")
	}
	if err := e.Store.Audit(actor.ID, "cancel", id, "requested"); err != nil {
		return err
	}
	if cancel, ok := e.active[id]; ok {
		e.cancelled[id] = true
		cancel()
		return nil
	}
	now := time.Now().UTC()
	run.Status = "canceled"
	run.EndedAt = &now
	return e.Store.Put(run)
}

func (e *Engine) execute(parent context.Context, p Project, env Environment, run Run) {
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
		if run.Plan == nil {
			var objects []object
			if run.Action == "drift" || run.Action == "reconcile" {
				source, err := e.findRun(run.SourceRun)
				if err != nil {
					return err
				}
				objects, err = planObjects(source.Plan)
				if err != nil {
					return err
				}
			} else {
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
				if run.Revision != "" {
					if _, err := e.Runner.Run(ctx, checkout, nil, "git", "fetch", "--depth", "1", "origin", run.Revision); err != nil {
						return err
					}
					if _, err := e.Runner.Run(ctx, checkout, nil, "git", "-c", "core.hooksPath=/dev/null", "checkout", "--detach", "FETCH_HEAD"); err != nil {
						return err
					}
				}
				text, err = e.Runner.Run(ctx, checkout, nil, "git", "rev-parse", "HEAD")
				if err != nil {
					return err
				}
				revision := strings.TrimSpace(text)
				if !revisionPattern.MatchString(revision) {
					return fmt.Errorf("Git returned an invalid revision")
				}
				if run.Revision != "" && run.Revision != revision {
					return fmt.Errorf("pinned revision checkout mismatch")
				}
				run.Revision = revision
				if err := save("checkout", "Pinned revision "+revision+"\n"); err != nil {
					return err
				}
				if run.Action == "pipeline" {
					if err := save("ci", "Starting or attaching to isolated CI Job "+run.ID+"\n"); err != nil {
						return err
					}
					if err := runCI(ctx, e.Runner, p, e.Config, run.ID, revision, func(text string) error { return save("ci", text) }); err != nil {
						return err
					}
					if p.Build != nil && run.Artifact == nil {
						if err := validateBuildContext(checkout, p.Build); err != nil {
							return err
						}
						if err := save("build", "Building and pushing the pinned revision\n"); err != nil {
							return err
						}
						artifact, err := buildArtifact(ctx, e.Runner, p, e.Config, run.ID, revision, func(text string) error { return save("build", text) })
						if err != nil {
							return err
						}
						run.Artifact = artifact
						if err := save("build", "Immutable artifact "+artifact.Image+"\n"); err != nil {
							return err
						}
					}
				}
				if err := save("plan", "Rendering namespace-scoped manifests\n"); err != nil {
					return err
				}
				objects, err = readManifests(ctx, e.Runner, checkout, p)
				if err != nil {
					return err
				}
				if err := pinArtifact(objects, p, run.Artifact); err != nil {
					return err
				}
			}
			plan, err := makePlan(ctx, e.Runner, p, objects, run.Revision, func(text string) error { return save("plan", text) })
			if err != nil {
				return err
			}
			run.Plan = plan
			if err := save("plan", "Reviewable plan "+plan.Hash+"\n"); err != nil {
				return err
			}
		}
		objects, err := planObjects(run.Plan)
		if err != nil {
			return err
		}
		run.Resources = []Resource{}
		for _, value := range objects {
			resource, err := validateObject(value, p)
			if err != nil {
				return err
			}
			if run.Action == "plan" || run.Action == "drift" {
				resource.Action = run.Action
			}
			run.Resources = append(run.Resources, resource)
		}
		if run.Action == "plan" || run.Action == "drift" {
			return save("plan", "Dry run only; no resources persisted\n")
		}
		if p.Build != nil && run.Artifact == nil {
			return fmt.Errorf("deployment requires a successfully built immutable artifact")
		}
		if env.RequireApproval && run.Plan.ApprovedBy == "" {
			run.Status = "awaiting_approval"
			return save("approval", "Independent plan approval is required before deployment\n")
		}
		if env.RequireApproval && time.Since(run.Plan.CreatedAt) > 30*time.Minute {
			return fmt.Errorf("approved plan expired")
		}
		if err := checkBaseline(ctx, e.Runner, p, run.Plan); err != nil {
			return err
		}
		if err := save("deploy", "Applying the reviewed resource batch\n"); err != nil {
			return err
		}
		if p.Progressive != nil {
			return progressiveApply(ctx, e.Runner, p, &run, func(text string) error { return save("verify", text) })
		}
		return applyObjects(ctx, e.Runner, p, objects, false, run.ForceConflicts, func(text string) error { return save("deploy", text) })
	}()
	now := time.Now().UTC()
	run.EndedAt = &now
	e.mu.Lock()
	explicit := e.cancelled[run.ID]
	e.mu.Unlock()
	if explicit && err == nil {
		err = fmt.Errorf("operation canceled; already applied resources may remain")
	}
	if err != nil {
		run.Status = "failed"
		run.Error = err.Error()
		if ctx.Err() != nil {
			run.Status = "interrupted"
		}
		if explicit {
			run.Status = "canceled"
			if cleanupErr := e.cancelJobs(p, run); cleanupErr != nil {
				run.Error += "; cancellation cleanup failed: " + cleanupErr.Error()
			}
		}
	} else if run.Status != "awaiting_approval" {
		run.Status = "succeeded"
		run.Phase = "complete"
	}
	if auditErr := e.Store.Audit(run.Actor, "complete", run.ID, run.Status); auditErr != nil {
		run.Status = "failed"
		run.Error += "; audit persistence failed: " + auditErr.Error()
	}
	if err := e.Store.Put(run); err != nil {
		slog.Error("final run persistence failed", "run", run.ID, "error", err)
	}
}

func (e *Engine) cancelJobs(p Project, run Run) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, id := range []string{run.ID, run.ID + "-build"} {
		text, err := e.Runner.Run(ctx, "", nil, "kubectl", "-n", e.Config.WorkerNamespace, "get", "job", id, "--ignore-not-found", "-o", "json")
		if err != nil {
			return err
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		var job object
		if err := json.Unmarshal([]byte(text), &job); err != nil {
			return err
		}
		if err := ownedJob(job, jobManifest(p, e.Config.WorkerNamespace, id, run.Revision, e.Config.TimeoutSeconds)); err != nil {
			return err
		}
		if _, err := e.Runner.Run(ctx, "", nil, "kubectl", "-n", e.Config.WorkerNamespace, "delete", "job", id, "--wait=false"); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) Drifts() []DriftState {
	e.mu.Lock()
	defer e.mu.Unlock()
	result := []DriftState{}
	for _, state := range e.drift {
		result = append(result, state)
	}
	return result
}

func (e *Engine) pollOnce(ctx context.Context) {
	e.mu.Lock()
	busy := e.busy
	e.mu.Unlock()
	if busy {
		return
	}
	for _, project := range e.Config.Projects {
		if project.AutoSync && e.AllowDeploy {
			probe, cancel := context.WithTimeout(ctx, 20*time.Second)
			text, err := e.Runner.Run(probe, "", nil, "git", "ls-remote", "--exit-code", "--", project.Repository, "refs/heads/"+project.Ref)
			cancel()
			if err != nil {
				slog.Error("Git polling failed", "project", project.ID, "error", err)
			} else {
				fields := strings.Fields(text)
				if len(fields) != 2 || !revisionPattern.MatchString(fields[0]) {
					slog.Error("invalid Git polling response", "project", project.ID)
				} else {
					seen := false
					for _, run := range e.Store.List() {
						if run.ProjectID == project.ID && run.Environment == project.Targets()[0].Name && run.Action != "plan" && run.Action != "drift" && run.Revision == fields[0] {
							seen = true
							break
						}
					}
					if !seen {
						if _, err := e.Start(ctx, project.ID, "pipeline", true); err != nil {
							slog.Warn("automatic pipeline not started", "error", err)
						}
						return
					}
				}
			}
		}
		for _, env := range project.Targets() {
			source, err := e.latestSuccessful(project.ID, env.Name)
			if err != nil {
				continue
			}
			p, _, err := project.Target(env.Name)
			if err != nil {
				slog.Error("drift target invalid", "error", err)
				continue
			}
			state := DriftState{ProjectID: p.ID, Environment: env.Name, CheckedAt: time.Now().UTC(), Status: "in_sync", Diffs: []ResourceDiff{}}
			objects, err := planObjects(source.Plan)
			if err == nil {
				probe, cancel := context.WithTimeout(ctx, 30*time.Second)
				var plan *Plan
				plan, err = makePlan(probe, e.Runner, p, objects, source.Revision, func(string) error { return nil })
				cancel()
				if err == nil {
					state.Diffs = plan.Diffs
					for _, diff := range plan.Diffs {
						if diff.Action != "unchanged" {
							state.Status = "drifted"
						}
					}
				}
			}
			if err != nil {
				state.Status = "unknown"
				state.Error = err.Error()
				slog.Error("drift inspection failed", "project", p.ID, "error", err)
			}
			e.mu.Lock()
			if e.drift == nil {
				e.drift = map[string]DriftState{}
			}
			e.drift[p.ID+"/"+env.Name] = state
			e.mu.Unlock()
			if state.Status == "drifted" && p.SelfHeal && e.AllowDeploy && !env.RequireApproval {
				if _, err := e.StartDelivery(ctx, DeliveryRequest{ProjectID: p.ID, Environment: env.Name, Action: "reconcile", Confirmed: true}, Principal{ID: "system", Role: "operator"}); err != nil {
					slog.Warn("self healing not started", "error", err)
				}
				return
			}
		}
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
			e.pollOnce(ctx)
		}
	}
}
