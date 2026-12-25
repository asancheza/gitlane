package gitlane

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"
)

func TestOIDCVerifiesPKCEStateNonceAudienceAndSubjectRole(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "test-key"))
	if err != nil {
		t.Fatal(err)
	}
	var issuer, nonce, challenge string
	badNonce := false
	badAudience := false
	unknownSubject := false
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "test-key", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Error(err)
			return
		}
		if r.Form.Get("code_verifier") == "" || oauth2.S256ChallengeOption(r.Form.Get("code_verifier")) == nil {
			t.Error("PKCE verifier missing")
		}
		// Compare the verifier against the challenge saved from the authorization redirect.
		checkURL := (&oauth2.Config{Endpoint: oauth2.Endpoint{AuthURL: "https://example.com"}}).AuthCodeURL("", oauth2.S256ChallengeOption(r.Form.Get("code_verifier")))
		parsed, _ := url.Parse(checkURL)
		if parsed.Query().Get("code_challenge") != challenge {
			t.Error("PKCE challenge mismatch")
		}
		subject := "operator-subject"
		if unknownSubject {
			subject = "unknown-subject"
		}
		value := nonce
		if badNonce {
			value = "wrong-nonce"
		}
		audience := "gitlane-client"
		if badAudience {
			audience = "other-client"
		}
		claims, err := json.Marshal(map[string]any{"iss": issuer, "aud": audience, "sub": subject, "nonce": value, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()})
		if err != nil {
			t.Error(err)
			return
		}
		signed, err := signer.Sign(claims)
		if err != nil {
			t.Error(err)
			return
		}
		token, err := signed.CompactSerialize()
		if err != nil {
			t.Error(err)
			return
		}
		writeJSON(w, 200, map[string]any{"access_token": "provider-test-value", "token_type": "Bearer", "id_token": token})
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	issuer = server.URL
	config := testConfig()
	config.OIDC = &OIDCConfig{Issuer: issuer, ClientID: "gitlane-client", RedirectURL: "http://127.0.0.1:8080/auth/callback", Subjects: map[string]string{"operator-subject": "operator"}}
	identity, err := NewIdentity(context.WithValue(context.Background(), oauth2.HTTPClient, server.Client()), config, "")
	if err != nil {
		t.Fatal(err)
	}
	login := func() (*http.Cookie, string) {
		result := httptest.NewRecorder()
		identity.login(result, httptest.NewRequest("GET", "http://127.0.0.1:8080/auth/login", nil))
		if result.Code != 302 {
			t.Fatal(result.Body.String())
		}
		location, err := url.Parse(result.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		nonce = location.Query().Get("nonce")
		challenge = location.Query().Get("code_challenge")
		if nonce == "" || challenge == "" || location.Query().Get("code_challenge_method") != "S256" {
			t.Fatal("OIDC login protections missing")
		}
		return result.Result().Cookies()[0], location.Query().Get("state")
	}
	callback := func(cookie *http.Cookie, state string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", "http://127.0.0.1:8080/auth/callback?code=test-code&state="+url.QueryEscape(state), nil)
		request.AddCookie(cookie)
		result := httptest.NewRecorder()
		identity.callback(result, request)
		return result
	}
	cookie, state := login()
	result := callback(cookie, state)
	if result.Code != 303 {
		t.Fatal(result.Code, result.Body.String())
	}
	var session *http.Cookie
	for _, cookie := range result.Result().Cookies() {
		if cookie.Name == "gitlane_session" {
			session = cookie
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteStrictMode {
		t.Fatal("unsafe session cookie")
	}
	request := httptest.NewRequest("GET", "/api/state", nil)
	request.AddCookie(session)
	actor, csrf, ok := identity.authenticate(request)
	if !ok || actor.Role != "operator" || csrf == "" {
		t.Fatal("verified identity not mapped to role")
	}
	if callback(cookie, state).Code != 401 {
		t.Fatal("replayed login state accepted")
	}
	badNonce = true
	cookie, state = login()
	if callback(cookie, state).Code != 401 {
		t.Fatal("wrong nonce accepted")
	}
	badNonce = false
	unknownSubject = true
	cookie, state = login()
	if callback(cookie, state).Code != 403 {
		t.Fatal("unmapped subject accepted")
	}
	unknownSubject = false
	badAudience = true
	cookie, state = login()
	if callback(cookie, state).Code != 401 {
		t.Fatal("wrong token audience accepted")
	}
	badAudience = false

	engine := testEngine(t, &executionFixture{})
	engine.Config = config
	handler, err := Handler(context.WithValue(context.Background(), oauth2.HTTPClient, server.Client()), engine, "", fstest.MapFS{"index.html": {Data: []byte("console")}})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest("GET", "http://127.0.0.1:8080/auth/login", nil))
	location, err := url.Parse(response.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	nonce = location.Query().Get("nonce")
	challenge = location.Query().Get("code_challenge")
	callbackRequest := httptest.NewRequest("GET", "http://127.0.0.1:8080/auth/callback?code=test-code&state="+url.QueryEscape(location.Query().Get("state")), nil)
	callbackRequest.AddCookie(response.Result().Cookies()[0])
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, callbackRequest)
	if response.Code != 303 {
		t.Fatal(response.Code, response.Body.String())
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "gitlane_session" {
			session = cookie
		}
	}
	stateRequest := httptest.NewRequest("GET", "/api/state", nil)
	stateRequest.AddCookie(session)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, stateRequest)
	var stateResponse struct {
		CSRF string `json:"csrf"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &stateResponse); err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || stateResponse.CSRF == "" {
		t.Fatal("authenticated state did not return CSRF evidence")
	}
	for _, check := range []struct {
		origin, csrf string
		status       int
	}{
		{"http://127.0.0.1:8080", "", 403},
		{"https://other.example", stateResponse.CSRF, 403},
		{"http://127.0.0.1:8080", stateResponse.CSRF, 409},
	} {
		request := httptest.NewRequest("POST", "/api/runs", strings.NewReader(`{"projectId":"unknown","action":"plan"}`))
		request.AddCookie(session)
		request.Header.Set("Origin", check.origin)
		request.Header.Set("X-Gitlane-CSRF", check.csrf)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != check.status {
			t.Fatalf("cookie origin/CSRF guard: got %d, want %d: %s", response.Code, check.status, response.Body.String())
		}
	}
}

func TestRoleTokensDenyWritesAndRequireIndependentApprovers(t *testing.T) {
	e := testEngine(t, &executionFixture{})
	dir := t.TempDir()
	readerToken := strings.Repeat("r", 32)
	approverToken := strings.Repeat("a", 32)
	for name, value := range map[string]string{"reader": readerToken, "approver": approverToken} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	e.Config.Tokens = []AccessToken{{ID: "reader", Role: "reader", File: filepath.Join(dir, "reader")}, {ID: "approver", Role: "approver", File: filepath.Join(dir, "approver")}}
	handler, err := Handler(context.Background(), e, "", fstest.MapFS{"index.html": {Data: []byte("console")}})
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{readerToken, approverToken} {
		request := httptest.NewRequest("POST", "/api/runs", strings.NewReader(`{"projectId":"api","action":"plan"}`))
		request.Header.Set("Authorization", "Bearer "+token)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, request)
		if result.Code != 403 {
			t.Fatalf("non-operator could start run: %d", result.Code)
		}
	}
	if len(e.Store.List()) != 0 || len(e.Store.Audits()) != 2 {
		t.Fatal("denied actions were not audited")
	}
	identity := &Identity{origin: "https://gitlane.example", sessions: map[string]webSession{"session": {principal: operator, csrf: "test-csrf", expires: time.Now().Add(time.Hour)}}}
	request := httptest.NewRequest("GET", "/api/state", nil)
	request.AddCookie(&http.Cookie{Name: "gitlane_session", Value: "session"})
	if _, csrf, ok := identity.authenticate(request); !ok || csrf != "test-csrf" {
		t.Fatal("session authentication failed")
	}
	identity.sessions["session"] = webSession{principal: operator, expires: time.Now().Add(-time.Hour)}
	if _, _, ok := identity.authenticate(request); ok {
		t.Fatal("expired session accepted")
	}
}
