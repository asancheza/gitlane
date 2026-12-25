package gitlane

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestHTTPAuthenticationAndStrictRequests(t *testing.T) {
	engine := testEngine(t, &executionFixture{})
	token := strings.Repeat("t", 32)
	handler, err := Handler(context.Background(), engine, token, fstest.MapFS{"index.html": {Data: []byte("console")}})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		method, path, auth, body string
		status                   int
	}{
		{"GET", "/healthz", "", "", 200},
		{"GET", "/api/state", "", "", 401},
		{"GET", "/api/state", "Bearer wrong", "", 401},
		{"GET", "/api/state", "Bearer " + token, "", 200},
		{"POST", "/api/runs", "Bearer " + token, `{"projectId":"api","action":"plan","shell":"evil"}`, 400},
		{"POST", "/api/runs", "Bearer " + token, `{"projectId":"api","action":"plan"} {}`, 400},
		{"POST", "/api/runs", "Bearer " + token, `{"projectId":"api","action":"sync","confirmed":false}`, 409},
	}
	for _, tc := range cases {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Authorization", tc.auth)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != tc.status {
			t.Fatalf("%s %s: got %d, want %d: %s", tc.method, tc.path, response.Code, tc.status, response.Body.String())
		}
		if response.Header().Get("Content-Security-Policy") == "" {
			t.Fatal("missing content security policy")
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(`{"projectId":"api","action":"plan"}`))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != 403 {
		t.Fatal("cross-site POST accepted")
	}
}

func TestConfigRejectsUnsafeSourcesAndPaths(t *testing.T) {
	cases := []func(*Config){
		func(c *Config) { c.Projects[0].Repository = "ssh://github.com/example/api" },
		func(c *Config) { c.Projects[0].Repository = "https://token@github.com/example/api" },
		func(c *Config) { c.Projects[0].Path = "../outside" },
		func(c *Config) { c.Projects[0].Namespace = c.WorkerNamespace },
		func(c *Config) { c.Projects[0].Ref = "--upload-pack=evil" },
		func(c *Config) { c.Projects[0].Command = nil },
		func(c *Config) { c.Projects = append(c.Projects, c.Projects[0]) },
	}
	if err := testConfig().Validate(); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range cases {
		config := testConfig()
		mutate(&config)
		if err := config.Validate(); err == nil {
			t.Fatal("unsafe configuration accepted")
		}
	}
}
