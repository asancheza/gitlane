package gitlane

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

type Principal struct {
	ID   string `json:"id"`
	Role string `json:"role"`
}

func validRole(role string) bool {
	return role == "reader" || role == "operator" || role == "approver" || role == "admin"
}
func (p Principal) Can(action string) bool {
	if p.Role == "admin" {
		return true
	}
	switch action {
	case "read":
		return validRole(p.Role)
	case "operate":
		return p.Role == "operator"
	case "approve":
		return p.Role == "approver"
	}
	return false
}

type tokenIdentity struct {
	hash      [32]byte
	principal Principal
}
type loginState struct {
	nonce, verifier string
	expires         time.Time
}
type webSession struct {
	principal Principal
	csrf      string
	expires   time.Time
}
type Identity struct {
	mu       sync.Mutex
	tokens   []tokenIdentity
	states   map[string]loginState
	sessions map[string]webSession
	config   *OIDCConfig
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	client   *http.Client
	secure   bool
	origin   string
	audit    func(string, string, string, string) error
}

func randomToken() (string, error) {
	var data [32]byte
	if _, err := rand.Read(data[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data[:]), nil
}

func NewIdentity(ctx context.Context, config Config, admin string) (*Identity, error) {
	i := &Identity{states: map[string]loginState{}, sessions: map[string]webSession{}, client: &http.Client{Timeout: 15 * time.Second}}
	if admin != "" {
		i.tokens = append(i.tokens, tokenIdentity{hash: sha256.Sum256([]byte(admin)), principal: Principal{ID: "admin", Role: "admin"}})
	}
	seen := map[[32]byte]bool{}
	for _, t := range i.tokens {
		seen[t.hash] = true
	}
	for _, token := range config.Tokens {
		content, err := os.ReadFile(token.File)
		if err != nil {
			return nil, err
		}
		value := strings.TrimSpace(string(content))
		if len(value) < 32 || strings.ContainsAny(value, " \r\n\t") {
			return nil, fmt.Errorf("access token %s must contain 32 non-whitespace characters", token.ID)
		}
		hash := sha256.Sum256([]byte(value))
		if seen[hash] {
			return nil, fmt.Errorf("duplicate access credential")
		}
		seen[hash] = true
		i.tokens = append(i.tokens, tokenIdentity{hash: hash, principal: Principal{ID: token.ID, Role: token.Role}})
	}
	if config.OIDC != nil {
		i.config = config.OIDC
		if client, ok := ctx.Value(oauth2.HTTPClient).(*http.Client); ok {
			i.client = client
		}
		provider, err := oidc.NewProvider(oidc.ClientContext(ctx, i.client), i.config.Issuer)
		if err != nil {
			return nil, fmt.Errorf("OIDC discovery failed: %w", err)
		}
		secret := ""
		if i.config.ClientSecretFile != "" {
			content, err := os.ReadFile(i.config.ClientSecretFile)
			if err != nil {
				return nil, err
			}
			secret = strings.TrimSpace(string(content))
			if secret == "" {
				return nil, fmt.Errorf("OIDC client secret file is empty")
			}
		}
		i.oauth = oauth2.Config{ClientID: i.config.ClientID, ClientSecret: secret, RedirectURL: i.config.RedirectURL, Endpoint: provider.Endpoint(), Scopes: []string{oidc.ScopeOpenID}}
		i.verifier = provider.Verifier(&oidc.Config{ClientID: i.config.ClientID})
		redirect, _ := url.Parse(i.config.RedirectURL)
		i.secure = redirect.Scheme == "https"
		i.origin = redirect.Scheme + "://" + redirect.Host
	}
	if len(i.tokens) == 0 && i.config == nil {
		return nil, fmt.Errorf("configure an administrative token, role tokens or OIDC")
	}
	return i, nil
}

func (i *Identity) authenticate(r *http.Request) (Principal, string, bool) {
	header := r.Header.Get("Authorization")
	if strings.HasPrefix(header, "Bearer ") {
		hash := sha256.Sum256([]byte(strings.TrimPrefix(header, "Bearer ")))
		for _, token := range i.tokens {
			if subtle.ConstantTimeCompare(hash[:], token.hash[:]) == 1 {
				return token.principal, "", true
			}
		}
		return Principal{}, "", false
	}
	cookie, err := r.Cookie("gitlane_session")
	if err != nil {
		return Principal{}, "", false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	session, ok := i.sessions[cookie.Value]
	if !ok {
		return Principal{}, "", false
	}
	if time.Now().After(session.expires) {
		delete(i.sessions, cookie.Value)
		return Principal{}, "", false
	}
	return session.principal, session.csrf, true
}

func (i *Identity) login(w http.ResponseWriter, r *http.Request) {
	if i.config == nil {
		writeJSON(w, 404, map[string]string{"error": "OIDC is not configured"})
		return
	}
	state, err := randomToken()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "Cannot create login state"})
		return
	}
	nonce, err := randomToken()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "Cannot create login nonce"})
		return
	}
	verifier, err := randomToken()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "Cannot create PKCE verifier"})
		return
	}
	i.mu.Lock()
	for key, value := range i.states {
		if time.Now().After(value.expires) {
			delete(i.states, key)
		}
	}
	if len(i.states) >= 1000 {
		i.mu.Unlock()
		writeJSON(w, 429, map[string]string{"error": "Too many pending logins"})
		return
	}
	i.states[state] = loginState{nonce: nonce, verifier: verifier, expires: time.Now().Add(10 * time.Minute)}
	i.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "gitlane_login", Value: state, Path: "/auth", HttpOnly: true, Secure: i.secure, SameSite: http.SameSiteLaxMode, MaxAge: 600})
	http.Redirect(w, r, i.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

func (i *Identity) callback(w http.ResponseWriter, r *http.Request) {
	if i.config == nil {
		writeJSON(w, 404, map[string]string{"error": "OIDC is not configured"})
		return
	}
	state := r.URL.Query().Get("state")
	cookie, err := r.Cookie("gitlane_login")
	if err != nil || state == "" || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) != 1 {
		writeJSON(w, 401, map[string]string{"error": "Invalid login state"})
		return
	}
	i.mu.Lock()
	pending, ok := i.states[state]
	delete(i.states, state)
	i.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "gitlane_login", Path: "/auth", MaxAge: -1, HttpOnly: true, Secure: i.secure, SameSite: http.SameSiteLaxMode})
	if !ok || time.Now().After(pending.expires) {
		writeJSON(w, 401, map[string]string{"error": "Expired login state"})
		return
	}
	ctx := context.WithValue(r.Context(), oauth2.HTTPClient, i.client)
	token, err := i.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(pending.verifier))
	if err != nil {
		writeJSON(w, 401, map[string]string{"error": "OIDC code exchange failed"})
		return
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		writeJSON(w, 401, map[string]string{"error": "Provider did not supply an ID token"})
		return
	}
	idToken, err := i.verifier.Verify(oidc.ClientContext(ctx, i.client), raw)
	if err != nil || idToken.Nonce != pending.nonce {
		writeJSON(w, 401, map[string]string{"error": "Invalid ID token or nonce"})
		return
	}
	role, ok := i.config.Subjects[idToken.Subject]
	if !ok || !validRole(role) {
		writeJSON(w, 403, map[string]string{"error": "Subject has no configured Gitlane role"})
		return
	}
	if i.audit != nil {
		if err := i.audit(idToken.Subject, "login", "oidc", "authenticated"); err != nil {
			writeJSON(w, 500, map[string]string{"error": "Login audit persistence failed"})
			return
		}
	}
	sessionID, err := randomToken()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "Cannot create session"})
		return
	}
	csrf, err := randomToken()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": "Cannot create CSRF token"})
		return
	}
	expiry := time.Now().Add(8 * time.Hour)
	if idToken.Expiry.Before(expiry) {
		expiry = idToken.Expiry
	}
	i.mu.Lock()
	for key, value := range i.sessions {
		if time.Now().After(value.expires) {
			delete(i.sessions, key)
		}
	}
	if len(i.sessions) >= 1000 {
		i.mu.Unlock()
		writeJSON(w, 429, map[string]string{"error": "Session capacity reached"})
		return
	}
	i.sessions[sessionID] = webSession{principal: Principal{ID: idToken.Subject, Role: role}, csrf: csrf, expires: expiry}
	i.mu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "gitlane_session", Value: sessionID, Path: "/", HttpOnly: true, Secure: i.secure, SameSite: http.SameSiteStrictMode, MaxAge: int(time.Until(expiry).Seconds())})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (i *Identity) logout(w http.ResponseWriter, r *http.Request) {
	if i.audit != nil {
		actor, _, ok := i.authenticate(r)
		if ok {
			if err := i.audit(actor.ID, "logout", "session", "signed out"); err != nil {
				writeJSON(w, 500, map[string]string{"error": "Logout audit persistence failed"})
				return
			}
		}
	}
	if cookie, err := r.Cookie("gitlane_session"); err == nil {
		i.mu.Lock()
		delete(i.sessions, cookie.Value)
		i.mu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "gitlane_session", Path: "/", MaxAge: -1, HttpOnly: true, Secure: i.secure, SameSite: http.SameSiteStrictMode})
	writeJSON(w, 200, map[string]string{"status": "signed out"})
}
