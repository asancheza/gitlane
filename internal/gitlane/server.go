package gitlane

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
)

type principalKey struct{}

func requestActor(r *http.Request) Principal {
	actor, _ := r.Context().Value(principalKey{}).(Principal)
	return actor
}

func Handler(ctx context.Context, engine *Engine, token string, assets fs.FS) (http.Handler, error) {
	identity, err := NewIdentity(ctx, engine.Config, token)
	if err != nil {
		return nil, err
	}
	identity.audit = engine.Store.Audit
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"status": "ok"}) })
	mux.HandleFunc("GET /auth/status", func(w http.ResponseWriter, r *http.Request) {
		_, _, authenticated := identity.authenticate(r)
		writeJSON(w, 200, map[string]bool{"oidc": identity.config != nil, "authenticated": authenticated})
	})
	mux.HandleFunc("GET /auth/login", identity.login)
	mux.HandleFunc("GET /auth/callback", identity.callback)
	guard := func(capability string, next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			actor, csrf, ok := identity.authenticate(r)
			if !ok {
				writeJSON(w, 401, map[string]string{"error": "A valid bearer token or OIDC session is required."})
				return
			}
			if !actor.Can(capability) {
				if r.Method != "GET" {
					if err := engine.Store.Audit(actor.ID, r.Method, r.URL.Path, "role denied"); err != nil {
						writeJSON(w, 500, map[string]string{"error": "Audit persistence failed"})
						return
					}
				}
				writeJSON(w, 403, map[string]string{"error": "Your role does not permit this operation."})
				return
			}
			if r.Method != "GET" {
				if r.Header.Get("Sec-Fetch-Site") == "cross-site" || (csrf != "" && (r.Header.Get("Origin") != identity.origin || subtle.ConstantTimeCompare([]byte(csrf), []byte(r.Header.Get("X-Gitlane-CSRF"))) != 1)) {
					writeJSON(w, 403, map[string]string{"error": "Cross-site request or invalid CSRF protection."})
					return
				}
			}
			next(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, actor)))
		}
	}
	mux.HandleFunc("POST /auth/logout", guard("read", identity.logout))
	mux.HandleFunc("GET /api/state", guard("read", func(w http.ResponseWriter, r *http.Request) {
		actor, csrf, _ := identity.authenticate(r)
		writeJSON(w, 200, map[string]any{"projects": engine.Config.Projects, "runs": engine.Store.List(), "allowDeploy": engine.AllowDeploy, "mode": "live", "identity": actor, "csrf": csrf, "drift": engine.Drifts(), "audit": engine.Store.Audits()})
	}))
	mux.HandleFunc("GET /api/audit", guard("read", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, engine.Store.Audits()) }))
	mux.HandleFunc("POST /api/runs", guard("operate", func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		defer r.Body.Close()
		var request DeliveryRequest
		if err := decodeJSON(r.Body, &request); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		run, err := engine.StartDelivery(ctx, request, requestActor(r))
		if err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 202, run)
	}))
	mux.HandleFunc("POST /api/runs/{id}/approve", guard("approve", func(w http.ResponseWriter, r *http.Request) {
		if err := engine.Approve(r.PathValue("id"), requestActor(r)); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "approved"})
	}))
	mux.HandleFunc("POST /api/runs/{id}/cancel", guard("operate", func(w http.ResponseWriter, r *http.Request) {
		if err := engine.Cancel(r.PathValue("id"), requestActor(r)); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 202, map[string]string{"status": "cancellation requested"})
	}))
	mux.Handle("/", http.FileServer(http.FS(assets)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/auth/") {
			w.Header().Set("Cache-Control", "no-store")
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("HTTP response write failed", "error", err)
	}
}
