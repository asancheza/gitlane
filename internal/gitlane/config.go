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
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Repository string   `json:"repository"`
	Ref        string   `json:"ref"`
	Path       string   `json:"path"`
	Namespace  string   `json:"namespace"`
	Image      string   `json:"image"`
	Command    []string `json:"command"`
	AutoSync   bool     `json:"autoSync"`
}

type Config struct {
	WorkerNamespace string    `json:"workerNamespace"`
	PollSeconds     int       `json:"pollSeconds"`
	TimeoutSeconds  int       `json:"timeoutSeconds"`
	Projects        []Project `json:"projects"`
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
	}
	return nil
}
