// Package api is the admin HTTP API and serves the embedded web UI.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"ntfy-manager/internal/httpx"
	"ntfy-manager/internal/manager"
	"ntfy-manager/internal/ntfy"
	"ntfy-manager/internal/secret"
	"ntfy-manager/internal/store"
)

const (
	sessionCookie = "nm_session"
	sessionTTL    = 14 * 24 * time.Hour
	// csrfHeader must be present on every changing request. Browsers do not let another site
	// set a custom header without a CORS preflight, which this API never approves.
	csrfHeader     = "X-Requested-With"
	minPasswordLen = 10
)

type Server struct {
	Pool       *store.Pool
	Mgr        *manager.Service
	Box        *secret.Box
	TrustProxy bool
	Version    string
	UI         fs.FS

	loginMu  sync.Mutex
	failures map[string][]time.Time
}

type ctxKey struct{}

func adminFrom(ctx context.Context) *store.Admin {
	a, _ := ctx.Value(ctxKey{}).(*store.Admin)
	return a
}

func (s *Server) actor(r *http.Request) store.Actor {
	a := store.Actor{Type: "admin", IP: httpx.ClientIP(r, s.TrustProxy)}
	if admin := adminFrom(r.Context()); admin != nil {
		a.ID, a.Name = admin.ID, admin.Username
	}
	return a
}

type handler func(w http.ResponseWriter, r *http.Request) error

// Handler builds the admin router.
func (s *Server) Handler() http.Handler {
	s.failures = map[string][]time.Time{}
	mux := http.NewServeMux()
	open := func(pattern string, h handler) { mux.Handle(pattern, s.wrap(h, false)) }
	auth := func(pattern string, h handler) { mux.Handle(pattern, s.wrap(h, true)) }

	open("GET /api/state", s.state)
	open("POST /api/setup", s.setup)
	open("POST /api/login", s.login)
	open("POST /api/logout", s.logout)

	auth("GET /api/dashboard", s.dashboard)
	auth("GET /api/meta", s.meta)

	auth("GET /api/settings/ntfy", s.getNtfy)
	auth("POST /api/settings/ntfy/test", s.testNtfy)
	auth("PUT /api/settings/ntfy", s.putNtfy)
	auth("GET /api/settings/general", s.getGeneral)
	auth("PUT /api/settings/general", s.putGeneral)

	auth("GET /api/admins", s.listAdmins)
	auth("POST /api/admins", s.createAdmin)
	auth("DELETE /api/admins/{id}", s.deleteAdmin)
	auth("POST /api/account/password", s.changePassword)

	auth("GET /api/users", s.listUsers)
	auth("POST /api/users", s.createUser)
	auth("GET /api/users/{id}", s.getUser)
	auth("PATCH /api/users/{id}", s.updateUser)
	auth("DELETE /api/users/{id}", s.deleteUser)
	auth("POST /api/users/{id}/reset-password", s.resetPassword)
	auth("POST /api/users/{id}/tokens", s.issueToken)
	auth("PATCH /api/users/{id}/tokens/{token}", s.updateToken)
	auth("DELETE /api/users/{id}/tokens/{token}", s.revokeToken)

	auth("GET /api/topics", s.listTopics)
	auth("POST /api/topics", s.createTopic)
	auth("GET /api/topics/{id}", s.getTopic)
	auth("PATCH /api/topics/{id}", s.updateTopic)
	auth("DELETE /api/topics/{id}", s.deleteTopic)
	auth("POST /api/topics/{id}/test", s.testTopic)

	auth("GET /api/templates", s.listTemplates)
	auth("POST /api/templates", s.createTemplate)
	auth("POST /api/templates/preview", s.previewTemplate)
	auth("GET /api/templates/{id}", s.getTemplate)
	auth("PUT /api/templates/{id}", s.updateTemplate)
	auth("DELETE /api/templates/{id}", s.deleteTemplate)
	auth("PUT /api/grants", s.putGrant)
	auth("PATCH /api/grants/{user}/{topic}", s.patchGrant)
	auth("DELETE /api/grants/{user}/{topic}", s.deleteGrant)

	auth("GET /api/publishers", s.listPublishers)
	auth("POST /api/publishers", s.createPublisher)
	auth("GET /api/publishers/{id}", s.getPublisher)
	auth("PATCH /api/publishers/{id}", s.updatePublisher)
	auth("DELETE /api/publishers/{id}", s.deletePublisher)
	auth("POST /api/publishers/{id}/rotate-key", s.rotateKey)

	auth("PUT /api/permissions", s.putPermission)
	auth("DELETE /api/permissions/{publisher}/{topic}", s.deletePermission)

	auth("GET /api/rules", s.listRules)
	auth("POST /api/rules", s.createRule)
	auth("PATCH /api/rules/{id}", s.updateRule)
	auth("DELETE /api/rules/{id}", s.deleteRule)

	auth("GET /api/audit", s.listAudit)

	auth("GET /api/reconcile", s.listReconcile)
	auth("POST /api/reconcile/run", s.runReconcile)
	auth("GET /api/reconcile/unmanaged", s.listUnmanaged)
	auth("POST /api/reconcile/adopt", s.adopt)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		httpx.JSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.Handle("/", s.ui())
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

// ui serves the embedded single-page app, falling back to index.html for client-side routes.
func (s *Server) ui() http.Handler {
	files := http.FileServerFS(s.UI)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name != "" {
			if f, err := s.UI.Open(name); err == nil {
				st, statErr := f.Stat()
				f.Close()
				if statErr == nil && !st.IsDir() {
					if strings.HasPrefix(name, "assets/") {
						w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
					}
					files.ServeHTTP(w, r)
					return
				}
			}
		}
		index, err := fs.ReadFile(s.UI, "index.html")
		if err != nil {
			http.Error(w, "The web UI is not built into this binary. Build it with: cd web && npm ci && npm run build", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		_, _ = w.Write(index)
	})
}

func (s *Server) wrap(h handler, needAuth bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Header.Get(csrfHeader) == "" {
			httpx.JSON(w, http.StatusForbidden, map[string]any{"error": "missing " + csrfHeader + " header"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if admin := s.sessionAdmin(r); admin != nil {
			r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, admin))
		} else if needAuth {
			httpx.JSON(w, http.StatusUnauthorized, map[string]any{"error": "not logged in"})
			return
		}
		if err := h(w, r); err != nil {
			s.writeError(w, r, err)
		}
	})
}

func (s *Server) sessionAdmin(r *http.Request) *store.Admin {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return nil
	}
	admin, err := store.One[store.Admin](r.Context(), s.Pool, `SELECT a.* FROM sessions s JOIN admins a ON a.id = s.admin_id
		WHERE s.token_hash = $1 AND s.expires_at > now()`, s.Box.SessionHash(c.Value))
	if err != nil {
		return nil
	}
	return admin
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, adminID string) error {
	token := secret.Token(48)
	_, err := s.Pool.Exec(r.Context(), "INSERT INTO sessions (token_hash, admin_id, expires_at, ip) VALUES ($1, $2, $3, $4)",
		s.Box.SessionHash(token), adminID, time.Now().Add(sessionTTL), httpx.ClientIP(r, s.TrustProxy))
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: httpx.IsHTTPS(r, s.TrustProxy), MaxAge: int(sessionTTL.Seconds())})
	return nil
}

func clearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
}

type inputError = manager.InputError

func bad(msg string) error { return &inputError{Msg: msg} }

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var in *manager.InputError
	var pending *manager.PendingError
	var tooBig *http.MaxBytesError
	var apiErr *ntfy.APIError
	body := map[string]any{"error": err.Error()}
	status := http.StatusInternalServerError
	switch {
	case errors.As(err, &pending):
		status = http.StatusBadGateway
		body["pending"] = true
	case errors.As(err, &in):
		status = http.StatusBadRequest
	case errors.As(err, &tooBig):
		status = http.StatusRequestEntityTooLarge
	case errors.Is(err, store.ErrNotFound):
		status = http.StatusNotFound
		body["error"] = "not found"
	case errors.Is(err, manager.ErrNotConfigured), errors.Is(err, manager.ErrSecretMismatch):
		status = http.StatusConflict
		body["ntfy_not_ready"] = true
	case errors.Is(err, ntfy.ErrUnreachable), errors.Is(err, ntfy.ErrUnauthorized), errors.Is(err, ntfy.ErrForbidden),
		errors.Is(err, ntfy.ErrUserNotFound), errors.Is(err, ntfy.ErrUserExists), errors.As(err, &apiErr):
		// ntfy did not do what was asked; say so instead of pretending.
		status = http.StatusBadGateway
		body["error"] = "ntfy did not apply the change: " + err.Error()
	case store.IsUnique(err):
		status = http.StatusConflict
		body["error"] = "that name is already in use"
	case store.IsBadInput(err):
		status = http.StatusBadRequest
		body["error"] = "invalid or unknown reference"
	default:
		log.Printf("api: %s %s: %v", r.Method, r.URL.Path, err)
		body["error"] = "internal error"
	}
	httpx.JSON(w, status, body)
}

func readJSON(r *http.Request, v any) error {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return bad("the request body is not valid JSON")
	}
	return nil
}

func ok(w http.ResponseWriter, v any) error {
	httpx.JSON(w, http.StatusOK, v)
	return nil
}

// ---- setup, login, admins ----

func (s *Server) state(w http.ResponseWriter, r *http.Request) error {
	var admins int
	if err := s.Pool.QueryRow(r.Context(), "SELECT count(*) FROM admins").Scan(&admins); err != nil {
		return err
	}
	out := map[string]any{"setup_required": admins == 0, "authenticated": false, "version": s.Version, "ntfy_tested_version": ntfy.TestedVersion}
	if admin := adminFrom(r.Context()); admin != nil {
		out["authenticated"] = true
		out["admin"] = admin
		settings, err := s.Mgr.Settings(r.Context())
		if err != nil {
			return err
		}
		out["ntfy_configured"] = settings != nil && !s.Mgr.SecretMismatch()
		out["secret_mismatch"] = s.Mgr.SecretMismatch()
	}
	return ok(w, out)
}

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (c *credentials) validate() error {
	c.Username = strings.TrimSpace(c.Username)
	if len(c.Username) < 2 || len(c.Username) > 64 {
		return bad("username must be 2 to 64 characters")
	}
	if len(c.Password) < minPasswordLen {
		return bad("password must be at least 10 characters")
	}
	if len(c.Password) > 256 {
		return bad("password is too long")
	}
	return nil
}

// setup creates the first admin. It works exactly once: the insert only succeeds while the
// admins table is empty, and the table lock stops two requests from both seeing it empty.
func (s *Server) setup(w http.ResponseWriter, r *http.Request) error {
	var in credentials
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := in.validate(); err != nil {
		return err
	}
	hash, err := secret.HashPassword(in.Password)
	if err != nil {
		return err
	}
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "LOCK TABLE admins IN EXCLUSIVE MODE"); err != nil {
		return err
	}
	var id string
	err = tx.QueryRow(ctx, `INSERT INTO admins (username, password_hash)
		SELECT $1, $2 WHERE NOT EXISTS (SELECT 1 FROM admins) RETURNING id`, in.Username, hash).Scan(&id)
	if err != nil {
		httpx.JSON(w, http.StatusConflict, map[string]any{"error": "setup has already been completed"})
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, store.Actor{Type: "admin", ID: id, Name: in.Username, IP: httpx.ClientIP(r, s.TrustProxy)},
		"setup.first_admin", "admin", id, in.Username, store.ResultOK, nil)
	if err := s.startSession(w, r, id); err != nil {
		return err
	}
	return ok(w, map[string]any{"ok": true})
}

// throttled reports whether this address has failed to log in too often recently.
func (s *Server) throttled(ip string, record bool) bool {
	const window, limit = 15 * time.Minute, 10
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	cutoff := time.Now().Add(-window)
	recent := s.failures[ip][:0]
	for _, t := range s.failures[ip] {
		if t.After(cutoff) {
			recent = append(recent, t)
		}
	}
	if record {
		recent = append(recent, time.Now())
	}
	if len(recent) == 0 {
		delete(s.failures, ip)
	} else {
		s.failures[ip] = recent
	}
	return len(recent) >= limit
}

// dummyHash keeps the response time the same whether or not the username exists.
var dummyHash, _ = secret.HashPassword("ntfy-manager-dummy-password")

func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	var in credentials
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ip := httpx.ClientIP(r, s.TrustProxy)
	if s.throttled(ip, false) {
		httpx.JSON(w, http.StatusTooManyRequests, map[string]any{"error": "too many failed logins; try again in a few minutes"})
		return nil
	}
	ctx := r.Context()
	admin, err := store.One[store.Admin](ctx, s.Pool, "SELECT * FROM admins WHERE username = $1", strings.TrimSpace(in.Username))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	hash := dummyHash
	if admin != nil {
		hash = admin.PasswordHash
	}
	if !secret.CheckPassword(hash, in.Password) || admin == nil {
		s.throttled(ip, true)
		store.Audit(ctx, s.Pool, store.Actor{Type: "anonymous", IP: ip}, "admin.login", "admin", "", strings.TrimSpace(in.Username), store.ResultRejected, nil)
		httpx.JSON(w, http.StatusUnauthorized, map[string]any{"error": "wrong username or password"})
		return nil
	}
	if err := s.startSession(w, r, admin.ID); err != nil {
		return err
	}
	_, _ = s.Pool.Exec(ctx, "UPDATE admins SET last_login_at = now() WHERE id = $1", admin.ID)
	store.Audit(ctx, s.Pool, store.Actor{Type: "admin", ID: admin.ID, Name: admin.Username, IP: ip}, "admin.login", "admin", admin.ID, admin.Username, store.ResultOK, nil)
	return ok(w, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_, _ = s.Pool.Exec(r.Context(), "DELETE FROM sessions WHERE token_hash = $1", s.Box.SessionHash(c.Value))
	}
	clearSession(w)
	return ok(w, map[string]any{"ok": true})
}

func (s *Server) listAdmins(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.Many[store.Admin](r.Context(), s.Pool, "SELECT * FROM admins ORDER BY created_at")
	if err != nil {
		return err
	}
	return ok(w, rows)
}

func (s *Server) createAdmin(w http.ResponseWriter, r *http.Request) error {
	var in credentials
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := in.validate(); err != nil {
		return err
	}
	hash, err := secret.HashPassword(in.Password)
	if err != nil {
		return err
	}
	admin, err := store.One[store.Admin](r.Context(), s.Pool, "INSERT INTO admins (username, password_hash) VALUES ($1, $2) RETURNING *", in.Username, hash)
	if err != nil {
		return err
	}
	store.Audit(r.Context(), s.Pool, s.actor(r), "admin.create", "admin", admin.ID, admin.Username, store.ResultOK, nil)
	return ok(w, admin)
}

func (s *Server) deleteAdmin(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if id == adminFrom(ctx).ID {
		return bad("you cannot delete the account you are logged in with")
	}
	admin, err := store.One[store.Admin](ctx, s.Pool, "DELETE FROM admins WHERE id = $1 RETURNING *", id)
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "admin.delete", "admin", admin.ID, admin.Username, store.ResultOK, nil)
	return ok(w, map[string]any{"ok": true})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	admin := adminFrom(ctx)
	if !secret.CheckPassword(admin.PasswordHash, in.Current) {
		return bad("the current password is wrong")
	}
	if len(in.New) < minPasswordLen || len(in.New) > 256 {
		return bad("the new password must be at least 10 characters")
	}
	hash, err := secret.HashPassword(in.New)
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE admins SET password_hash = $2 WHERE id = $1", admin.ID, hash); err != nil {
		return err
	}
	// End every other session of this admin; keep the one making the change.
	if c, err := r.Cookie(sessionCookie); err == nil {
		_, _ = s.Pool.Exec(ctx, "DELETE FROM sessions WHERE admin_id = $1 AND token_hash <> $2", admin.ID, s.Box.SessionHash(c.Value))
	}
	store.Audit(ctx, s.Pool, s.actor(r), "admin.change_password", "admin", admin.ID, admin.Username, store.ResultOK, nil)
	return ok(w, map[string]any{"ok": true})
}
