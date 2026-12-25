package gitlane

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
var namespacePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type Project struct {
	ID           string             `json:"id"`
	Name         string             `json:"name"`
	Repository   string             `json:"repository"`
	Ref          string             `json:"ref"`
	Path         string             `json:"path"`
	Namespace    string             `json:"namespace"`
	Image        string             `json:"image"`
	Command      []string           `json:"command"`
	AutoSync     bool               `json:"autoSync"`
	Build        *BuildConfig       `json:"build,omitempty"`
	Environments []Environment      `json:"environments,omitempty"`
	SelfHeal     bool               `json:"selfHeal"`
	Progressive  *ProgressiveConfig `json:"progressive,omitempty"`
}

type BuildConfig struct {
	Address         string `json:"address"`
	TLSSecret       string `json:"tlsSecret"`
	RegistrySecret  string `json:"registrySecret,omitempty"`
	ImageRepository string `json:"imageRepository"`
	Context         string `json:"context"`
	Dockerfile      string `json:"dockerfile"`
	Container       string `json:"container"`
}

type Environment struct {
	Name            string `json:"name"`
	Namespace       string `json:"namespace"`
	Path            string `json:"path"`
	RequireApproval bool   `json:"requireApproval"`
}

type Check struct {
	Name      string   `json:"name"`
	URL       string   `json:"url"`
	Query     string   `json:"query,omitempty"`
	Min       *float64 `json:"min,omitempty"`
	Max       *float64 `json:"max,omitempty"`
	Status    int      `json:"status,omitempty"`
	TokenFile string   `json:"tokenFile,omitempty"`
}

type ProgressiveConfig struct {
	CanaryReplicas int     `json:"canaryReplicas"`
	Checks         []Check `json:"checks"`
	AutoRollback   bool    `json:"autoRollback"`
}

type AccessToken struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	File string `json:"file"`
}

type OIDCConfig struct {
	Issuer           string            `json:"issuer"`
	ClientID         string            `json:"clientId"`
	ClientSecretFile string            `json:"clientSecretFile,omitempty"`
	RedirectURL      string            `json:"redirectUrl"`
	Subjects         map[string]string `json:"subjects"`
}

type Config struct {
	WorkerNamespace string        `json:"workerNamespace"`
	PollSeconds     int           `json:"pollSeconds"`
	TimeoutSeconds  int           `json:"timeoutSeconds"`
	Projects        []Project     `json:"projects"`
	Tokens          []AccessToken `json:"tokens,omitempty"`
	OIDC            *OIDCConfig   `json:"oidc,omitempty"`
}

func (p Project) Target(name string) (Project, Environment, error) {
	envs := p.Targets()
	if name == "" {
		name = envs[0].Name
	}
	for _, env := range envs {
		if env.Name == name {
			p.Namespace, p.Path = env.Namespace, env.Path
			return p, env, nil
		}
	}
	return p, Environment{}, fmt.Errorf("unknown environment %q", name)
}

func (p Project) Targets() []Environment {
	if len(p.Environments) > 0 {
		return p.Environments
	}
	return []Environment{{Name: "default", Namespace: p.Namespace, Path: p.Path}}
}

func repoPath(value string) bool {
	return value != "" && !filepath.IsAbs(value) && filepath.Clean(value) == value && value != ".." && !strings.HasPrefix(value, "../")
}

func LoadConfig(path string) (Config, error) {
	var config Config
	file, err := os.Open(path)
	if err != nil {
		return config, err
	}
	defer file.Close()
	if err := decodeJSON(file, &config); err != nil {
		return config, fmt.Errorf("configuration: %w", err)
	}
	return config, config.Validate()
}

func decodeJSON(reader io.Reader, target any) error {
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON object")
	}
	return nil
}

func (c Config) Validate() error {
	if !namespacePattern.MatchString(c.WorkerNamespace) {
		return fmt.Errorf("workerNamespace must be a Kubernetes namespace")
	}
	if c.PollSeconds < 30 || c.TimeoutSeconds < 30 || c.TimeoutSeconds > 3600 {
		return fmt.Errorf("pollSeconds must be >= 30; timeoutSeconds must be 30..3600")
	}
	if len(c.Projects) == 0 {
		return fmt.Errorf("at least one project is required")
	}
	ids := map[string]bool{}
	for _, p := range c.Projects {
		if !namePattern.MatchString(p.ID) || ids[p.ID] {
			return fmt.Errorf("project ID %q must be unique, lowercase and at most 40 characters", p.ID)
		}
		ids[p.ID] = true
		u, err := url.Parse(p.Repository)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("project %s: repository must be a credential-free HTTPS URL", p.ID)
		}
		if strings.TrimSpace(p.Name) == "" || !namespacePattern.MatchString(p.Namespace) || p.Namespace == c.WorkerNamespace {
			return fmt.Errorf("project %s: name and a target namespace separate from workers are required", p.ID)
		}
		if p.Ref == "" || strings.HasPrefix(p.Ref, "-") || strings.ContainsAny(p.Ref, " \t\r\n~^:?*[\\") || strings.Contains(p.Ref, "..") {
			return fmt.Errorf("project %s: invalid Git ref", p.ID)
		}
		if p.Path == "" || filepath.IsAbs(p.Path) || filepath.Clean(p.Path) != p.Path || p.Path == ".." || strings.HasPrefix(p.Path, "../") {
			return fmt.Errorf("project %s: path must stay inside the Git repository", p.ID)
		}
		if p.Image == "" || strings.HasPrefix(p.Image, "-") || len(p.Command) == 0 || p.Command[0] == "" {
			return fmt.Errorf("project %s: CI image and command are required", p.ID)
		}
		targets := map[string]bool{}
		namespaces := map[string]bool{}
		for _, env := range p.Targets() {
			if !namePattern.MatchString(env.Name) || targets[env.Name] || namespaces[env.Namespace] || !namespacePattern.MatchString(env.Namespace) || env.Namespace == c.WorkerNamespace || !repoPath(env.Path) {
				return fmt.Errorf("project %s: environments need unique names, separate namespaces and safe manifest paths", p.ID)
			}
			targets[env.Name], namespaces[env.Namespace] = true, true
		}
		if p.Build != nil {
			b := p.Build
			u, err := url.Parse(b.Address)
			image := regexp.MustCompile(`^[a-z0-9][a-z0-9./:_-]*[a-z0-9]$`)
			if err != nil || u.Scheme != "tcp" || u.Hostname() == "" || u.Port() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !namespacePattern.MatchString(b.TLSSecret) || (b.RegistrySecret != "" && !namespacePattern.MatchString(b.RegistrySecret)) || !image.MatchString(b.ImageRepository) || strings.Contains(b.ImageRepository, "@") || !repoPath(b.Context) || !repoPath(b.Dockerfile) || b.Container == "" {
				return fmt.Errorf("project %s: build requires a TLS BuildKit endpoint, secret, safe context/Dockerfile, registry repository and target container", p.ID)
			}
			last := b.ImageRepository[strings.LastIndex(b.ImageRepository, "/")+1:]
			if strings.Contains(last, ":") {
				return fmt.Errorf("build image repository must not contain a tag")
			}
		}
		if p.Progressive != nil {
			if p.Progressive.CanaryReplicas < 1 || p.Progressive.CanaryReplicas > 3 || len(p.Progressive.Checks) == 0 {
				return fmt.Errorf("progressive delivery requires 1..3 canary replicas and at least one verification check")
			}
			for _, check := range p.Progressive.Checks {
				u, err := url.Parse(substitute(check.URL, "apps", "app", "app", "gl-test"))
				if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil || check.Name == "" || (check.Query != "" && check.Min == nil && check.Max == nil) || (check.Min != nil && check.Max != nil && *check.Min > *check.Max) {
					return fmt.Errorf("invalid progressive verification check %q", check.Name)
				}
			}
		}
	}
	tokenIDs := map[string]bool{}
	for _, t := range c.Tokens {
		if t.ID == "" || t.ID == "admin" || tokenIDs[t.ID] || !validRole(t.Role) || t.File == "" {
			return fmt.Errorf("invalid or duplicate access token identity")
		}
		tokenIDs[t.ID] = true
	}
	if c.OIDC != nil {
		o := c.OIDC
		u, err := url.Parse(o.Issuer)
		redirect, redirectErr := url.Parse(o.RedirectURL)
		if err != nil || u.Scheme != "https" || u.User != nil || redirectErr != nil || redirect.Hostname() == "" || redirect.User != nil || (redirect.Scheme != "https" && !(redirect.Scheme == "http" && (redirect.Hostname() == "127.0.0.1" || redirect.Hostname() == "localhost"))) || redirect.Path != "/auth/callback" || redirect.RawQuery != "" || redirect.Fragment != "" || o.ClientID == "" || len(o.Subjects) == 0 {
			return fmt.Errorf("OIDC needs HTTPS issuer, client ID, exact /auth/callback URL and subject roles")
		}
		for subject, role := range o.Subjects {
			if subject == "" || !validRole(role) {
				return fmt.Errorf("invalid OIDC subject role")
			}
		}
	}
	return nil
}
