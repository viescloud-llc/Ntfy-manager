package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"ntfy-manager/internal/manager"
	"ntfy-manager/internal/ntfy"
	"ntfy-manager/internal/publish"
	"ntfy-manager/internal/secret"
	"ntfy-manager/internal/store"
)

// optional distinguishes "field absent" from "field set to null" in PATCH bodies.
type optional[T any] struct {
	Set   bool
	Value *T
}

func (o *optional[T]) UnmarshalJSON(data []byte) error {
	o.Set = true
	if string(data) == "null" {
		o.Value = nil
		return nil
	}
	o.Value = new(T)
	return json.Unmarshal(data, o.Value)
}

func trimmed(p *string) *string {
	if p == nil {
		return nil
	}
	v := strings.TrimSpace(*p)
	return &v
}

// ---- dashboard and metadata ----

func (s *Server) meta(w http.ResponseWriter, r *http.Request) error {
	modes := []map[string]string{}
	for _, m := range []string{publish.SenderHidden, publish.SenderTag, publish.SenderTitlePrefix, publish.SenderTitleSuffix,
		publish.SenderBodyHeader, publish.SenderBodyFooter, publish.SenderCustom} {
		modes = append(modes, map[string]string{"mode": m, "default_template": publish.SenderModes[m]})
	}
	return ok(w, map[string]any{"features": publish.AllFeatures, "sender_modes": modes, "key_prefix": publish.KeyPrefix})
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	out := map[string]any{}
	var users, topics, publishers, rules, pending, published, rejected int
	err := s.Pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM users), (SELECT count(*) FROM topics), (SELECT count(*) FROM publishers),
		(SELECT count(*) FROM rules WHERE enabled),
		(SELECT count(*) FROM users WHERE status <> 'active') + (SELECT count(*) FROM grants WHERE status <> 'active')
			+ (SELECT count(*) FROM topics WHERE status = 'deleting'),
		(SELECT count(*) FROM audit_log WHERE action = 'publish' AND result = 'ok' AND ts > now() - interval '24 hours'),
		(SELECT count(*) FROM audit_log WHERE action = 'publish' AND result <> 'ok' AND ts > now() - interval '24 hours')`).
		Scan(&users, &topics, &publishers, &rules, &pending, &published, &rejected)
	if err != nil {
		return err
	}
	out["counts"] = map[string]int{"users": users, "topics": topics, "publishers": publishers, "rules": rules,
		"pending": pending, "published_24h": published, "rejected_24h": rejected}

	status := map[string]any{"configured": false, "reachable": false}
	if conn, err := s.Mgr.Conn(ctx); err != nil {
		status["error"] = err.Error()
	} else {
		status["configured"] = true
		status["base_url"] = conn.Settings.BaseURL
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := conn.Client.Health(hctx); err != nil {
			status["error"] = err.Error()
		} else {
			status["reachable"] = true
		}
		cancel()
	}
	out["ntfy"] = status

	last, err := store.One[manager.ReconcileRun](ctx, s.Pool, "SELECT * FROM reconcile_runs ORDER BY id DESC LIMIT 1")
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	out["last_reconcile"] = last
	recent, err := store.Many[store.AuditEntry](ctx, s.Pool, "SELECT * FROM audit_log ORDER BY id DESC LIMIT 12")
	if err != nil {
		return err
	}
	out["recent"] = recent
	return ok(w, out)
}

// ---- settings ----

func (s *Server) getNtfy(w http.ResponseWriter, r *http.Request) error {
	settings, err := s.Mgr.Settings(r.Context())
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"settings": settings, "secret_mismatch": s.Mgr.SecretMismatch(),
		"publisher_account": manager.PublisherAccount, "tested_version": ntfy.TestedVersion})
}

func (s *Server) testNtfy(w http.ResponseWriter, r *http.Request) error {
	var in manager.ConnInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	return ok(w, s.Mgr.TestConnection(r.Context(), in))
}

func (s *Server) putNtfy(w http.ResponseWriter, r *http.Request) error {
	var in manager.ConnInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	rep, err := s.Mgr.SaveConnection(r.Context(), s.actor(r), in)
	if err != nil {
		return err
	}
	return ok(w, rep)
}

func (s *Server) getGeneral(w http.ResponseWriter, r *http.Request) error {
	g, err := s.Mgr.General(r.Context())
	if err != nil {
		return err
	}
	return ok(w, g)
}

func (s *Server) putGeneral(w http.ResponseWriter, r *http.Request) error {
	g, err := s.Mgr.General(r.Context())
	if err != nil {
		return err
	}
	if err := readJSON(r, &g); err != nil {
		return err
	}
	if err := publish.ValidateSender(&g.Sender); err != nil {
		return bad(err.Error())
	}
	if err := s.Mgr.SaveGeneral(r.Context(), s.actor(r), g); err != nil {
		return err
	}
	return ok(w, g)
}

// ---- users ----

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.Many[store.User](r.Context(), s.Pool, "SELECT "+store.UserColumns+" FROM users u ORDER BY lower(u.name)")
	if err != nil {
		return err
	}
	return ok(w, rows)
}

func (s *Server) loadUser(ctx context.Context, id string) (*store.User, error) {
	return store.One[store.User](ctx, s.Pool, "SELECT "+store.UserColumns+" FROM users u WHERE u.id = $1", id)
}

func (s *Server) subscribeInfo(ctx context.Context) map[string]any {
	info := map[string]any{}
	if settings, err := s.Mgr.Settings(ctx); err == nil && settings != nil {
		info["ntfy_url"] = settings.PublicURL
	}
	return info
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	u, err := s.loadUser(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	grants, err := store.Many[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.user_id = $1 ORDER BY lower(t.name)", u.ID)
	if err != nil {
		return err
	}
	tokens, err := store.Many[store.UserToken](ctx, s.Pool, "SELECT * FROM user_tokens WHERE user_id = $1 ORDER BY created_at", u.ID)
	if err != nil {
		return err
	}
	keys, err := store.Many[store.Publisher](ctx, s.Pool, "SELECT "+store.PublisherColumns+" FROM publishers p WHERE p.owner_user_id = $1 ORDER BY lower(p.name)", u.ID)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"user": u, "grants": grants, "tokens": tokens, "publishers": keys, "subscribe": s.subscribeInfo(ctx)})
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) error {
	var in manager.NewUser
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, password, err := s.Mgr.CreateUser(r.Context(), s.actor(r), in)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"user": u, "password": password, "subscribe": s.subscribeInfo(r.Context())})
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name *string `json:"name"`
		Note *string `json:"note"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = trimmed(in.Name)
	if in.Name != nil && *in.Name == "" {
		return bad("name is required")
	}
	ctx := r.Context()
	tag, err := s.Pool.Exec(ctx, "UPDATE users SET name = COALESCE($2, name), note = COALESCE($3, note), updated_at = now() WHERE id = $1",
		r.PathValue("id"), in.Name, in.Note)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	u, err := s.loadUser(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "user.update", "user", u.ID, u.NtfyUsername, store.ResultOK, nil)
	return ok(w, u)
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) error {
	keep := r.URL.Query().Get("keep_in_ntfy") == "true"
	if err := s.Mgr.DeleteUser(r.Context(), s.actor(r), r.PathValue("id"), keep); err != nil {
		return err
	}
	return ok(w, map[string]any{"ok": true})
}

func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request) error {
	password, err := s.Mgr.ResetPassword(r.Context(), s.actor(r), r.PathValue("id"))
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"password": password, "subscribe": s.subscribeInfo(r.Context())})
}

func (s *Server) issueToken(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Label     string     `json:"label"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	row, token, err := s.Mgr.IssueToken(r.Context(), s.actor(r), r.PathValue("id"), in.Label, in.ExpiresAt)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"token": token, "record": row, "subscribe": s.subscribeInfo(r.Context())})
}

func (s *Server) updateToken(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Label     string     `json:"label"`
		ExpiresAt *time.Time `json:"expires_at"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	row, err := s.Mgr.UpdateToken(r.Context(), s.actor(r), r.PathValue("id"), r.PathValue("token"), in.Label, in.ExpiresAt)
	if err != nil {
		return err
	}
	return ok(w, row)
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) error {
	if err := s.Mgr.RevokeToken(r.Context(), s.actor(r), r.PathValue("id"), r.PathValue("token")); err != nil {
		return err
	}
	return ok(w, map[string]any{"ok": true})
}

// ---- topics ----

func (s *Server) loadTopic(ctx context.Context, id string) (*store.Topic, error) {
	return store.One[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.id = $1", id)
}

func (s *Server) listTopics(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.Many[store.Topic](r.Context(), s.Pool, "SELECT "+store.TopicColumns+" FROM topics t ORDER BY lower(t.name)")
	if err != nil {
		return err
	}
	return ok(w, rows)
}

func (s *Server) getTopic(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := s.loadTopic(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	grants, err := store.Many[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.topic_id = $1 ORDER BY lower(u.name)", t.ID)
	if err != nil {
		return err
	}
	perms, err := store.Many[store.Permission](ctx, s.Pool, store.PermissionSelect+" WHERE pp.topic_id = $1 ORDER BY lower(p.name)", t.ID)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"topic": t, "grants": grants, "permissions": perms, "subscribe": s.subscribeInfo(ctx)})
}

func (s *Server) createTopic(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name         string        `json:"name"`
		Description  string        `json:"description"`
		Owner        string        `json:"owner"`
		NtfyName     string        `json:"ntfy_name"` // set to import an existing topic under its current name
		DefaultTitle *bool         `json:"default_title"`
		Sender       *store.Sender `json:"sender"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	in.NtfyName = strings.TrimSpace(in.NtfyName)
	if in.Name == "" {
		return bad("name is required")
	}
	if err := publish.ValidateSender(in.Sender); err != nil {
		return bad(err.Error())
	}
	origin := "generated"
	if in.NtfyName != "" {
		if !manager.ValidTopicName(in.NtfyName) {
			return bad("an ntfy topic name may only contain letters, digits, - and _ (64 at most)")
		}
		origin = "imported"
	} else {
		in.NtfyName = manager.GenerateTopicName(in.Name)
	}
	if strings.TrimSpace(in.Owner) == "" {
		in.Owner = adminFrom(r.Context()).Username
	}
	defaultTitle := in.DefaultTitle == nil || *in.DefaultTitle
	ctx := r.Context()
	var id string
	err := s.Pool.QueryRow(ctx, `INSERT INTO topics (name, ntfy_name, description, owner, origin, default_title, sender)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		in.Name, in.NtfyName, in.Description, strings.TrimSpace(in.Owner), origin, defaultTitle, in.Sender).Scan(&id)
	if store.IsUnique(err) {
		return bad("a topic with that ntfy name is already managed")
	}
	if err != nil {
		return err
	}
	t, err := s.loadTopic(ctx, id)
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "topic.create", "topic", t.ID, t.Name, store.ResultOK, map[string]any{"ntfy_name": t.NtfyName, "origin": origin})
	return ok(w, t)
}

func (s *Server) updateTopic(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name         *string                `json:"name"`
		Description  *string                `json:"description"`
		Owner        *string                `json:"owner"`
		Status       *string                `json:"status"`
		DefaultTitle *bool                  `json:"default_title"`
		Sender       optional[store.Sender] `json:"sender"`
		PublicRead   *bool                  `json:"public_read"`
		PublicWrite  *bool                  `json:"public_write"`
		DirectWrite  *string                `json:"direct_write"`
		// DefaultTemplateID: null or "" for none.
		DefaultTemplateID optional[string] `json:"default_template_id"`
		RequireTemplate   *bool            `json:"require_template"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = trimmed(in.Name)
	if in.Name != nil && *in.Name == "" {
		return bad("name is required")
	}
	if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
		return bad("status must be active or disabled")
	}
	if in.DirectWrite != nil && *in.DirectWrite != "off" && *in.DirectWrite != "users" && *in.DirectWrite != "everyone" {
		return bad("direct_write must be off, users or everyone")
	}
	if err := publish.ValidateSender(in.Sender.Value); err != nil {
		return bad(err.Error())
	}
	ctx := r.Context()
	id := r.PathValue("id")
	if tplID := emptyToNil(in.DefaultTemplateID); tplID != nil {
		var usable bool
		err := s.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM templates WHERE id::text = $1 AND (topic_id IS NULL OR topic_id::text = $2))`, *tplID, id).Scan(&usable)
		if err != nil {
			return err
		}
		if !usable {
			return bad("the default template must be a shared template or one of this topic's own")
		}
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE topics SET name = COALESCE($2, name), description = COALESCE($3, description),
		owner = COALESCE($4, owner), status = COALESCE($5, status), default_title = COALESCE($6, default_title),
		sender = CASE WHEN $7 THEN $8::jsonb ELSE sender END, public_write = COALESCE($9, public_write),
		default_template_id = CASE WHEN $10 THEN $11::uuid ELSE default_template_id END,
		require_template = COALESCE($12, require_template), updated_at = now()
		WHERE id = $1 AND status <> 'deleting'`,
		id, in.Name, in.Description, in.Owner, in.Status, in.DefaultTitle, in.Sender.Set, in.Sender.Value, in.PublicWrite,
		in.DefaultTemplateID.Set, emptyToNil(in.DefaultTemplateID), in.RequireTemplate)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	t, err := s.loadTopic(ctx, id)
	if err != nil {
		return err
	}
	detail := map[string]any{}
	if in.Status != nil {
		detail["status"] = *in.Status
	}
	if in.PublicWrite != nil {
		detail["public_write"] = *in.PublicWrite
	}
	store.Audit(ctx, s.Pool, s.actor(r), "topic.update", "topic", t.ID, t.Name, store.ResultOK, detail)
	// Direct write and public read live in ntfy, so they go last: if ntfy cannot be reached the
	// other changes are kept and these are reported as waiting.
	if in.DirectWrite != nil && *in.DirectWrite != t.DirectWrite {
		if err := s.Mgr.SetDirectWrite(ctx, s.actor(r), id, *in.DirectWrite); err != nil {
			return err
		}
		if t, err = s.loadTopic(ctx, id); err != nil {
			return err
		}
	}
	if in.PublicRead != nil && (*in.PublicRead != t.PublicRead || !t.PublicReadSynced) {
		if err := s.Mgr.SetPublicRead(ctx, s.actor(r), id, *in.PublicRead); err != nil {
			return err
		}
		if t, err = s.loadTopic(ctx, id); err != nil {
			return err
		}
	}
	return ok(w, t)
}

func (s *Server) deleteTopic(w http.ResponseWriter, r *http.Request) error {
	if err := s.Mgr.DeleteTopic(r.Context(), s.actor(r), r.PathValue("id")); err != nil {
		return err
	}
	return ok(w, map[string]any{"ok": true})
}

// testTopic sends a message to a topic as the logged-in admin, to check delivery end to end.
func (s *Server) testTopic(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Title   string `json:"title"`
		Message string `json:"message"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	t, err := s.loadTopic(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	conn, err := s.Mgr.Conn(ctx)
	if err != nil {
		return err
	}
	m := &publish.Message{Topic: t.NtfyName, Title: strings.TrimSpace(in.Title), Text: strings.TrimSpace(in.Message), Tags: []string{"test_tube"}}
	if m.Text == "" {
		m.Text = "Test message from ntfy-manager"
	}
	if m.Title == "" {
		m.Title = t.Name
	}
	method, path, header, body := m.Render()
	resp, err := conn.Client.Publish(ctx, conn.Publisher, ntfy.PublishRequest{Method: method, Path: path, Header: header, Body: body})
	detail := map[string]any{"ntfy_topic": t.NtfyName}
	if err == nil && (resp.Status < 200 || resp.Status >= 300) {
		err = &ntfy.APIError{HTTP: resp.Status, Message: strings.TrimSpace(string(resp.Body))}
	}
	if err != nil {
		detail["reason"] = err.Error()
		store.Audit(ctx, s.Pool, s.actor(r), "publish.test", "topic", t.ID, t.Name, store.ResultError, detail)
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "publish.test", "topic", t.ID, t.Name, store.ResultOK, detail)
	return ok(w, map[string]any{"ok": true})
}

// ---- read grants ----

func (s *Server) patchGrant(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		CanWrite *bool `json:"can_write"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.CanWrite == nil {
		return bad("can_write is required")
	}
	g, err := s.Mgr.SetGrantWrite(r.Context(), s.actor(r), r.PathValue("user"), r.PathValue("topic"), *in.CanWrite)
	if err != nil {
		return err
	}
	return ok(w, g)
}

func (s *Server) putGrant(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		UserID  string `json:"user_id"`
		TopicID string `json:"topic_id"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	g, err := s.Mgr.Grant(r.Context(), s.actor(r), in.UserID, in.TopicID)
	if err != nil {
		return err
	}
	return ok(w, g)
}

func (s *Server) deleteGrant(w http.ResponseWriter, r *http.Request) error {
	if err := s.Mgr.Revoke(r.Context(), s.actor(r), r.PathValue("user"), r.PathValue("topic")); err != nil {
		return err
	}
	return ok(w, map[string]any{"ok": true})
}

// ---- publishers ----

func (s *Server) loadPublisher(ctx context.Context, id string) (*store.Publisher, error) {
	return store.One[store.Publisher](ctx, s.Pool, "SELECT "+store.PublisherColumns+" FROM publishers p WHERE p.id = $1", id)
}

func (s *Server) listPublishers(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.Many[store.Publisher](r.Context(), s.Pool, "SELECT "+store.PublisherColumns+" FROM publishers p ORDER BY lower(p.name)")
	if err != nil {
		return err
	}
	return ok(w, rows)
}

func (s *Server) getPublisher(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := s.loadPublisher(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	perms, err := store.Many[store.Permission](ctx, s.Pool, store.PermissionSelect+" WHERE pp.publisher_id = $1 ORDER BY lower(t.name)", p.ID)
	if err != nil {
		return err
	}
	inherited := []store.Grant{}
	if p.TopicAccess == "inherit" && p.OwnerUserID != nil {
		inherited, err = store.Many[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.user_id = $1 AND g.status = 'active' ORDER BY lower(t.name)", *p.OwnerUserID)
		if err != nil {
			return err
		}
	}
	return ok(w, map[string]any{"publisher": p, "permissions": perms, "inherited": inherited})
}

// publisherOwner checks the owner and topic access of a publisher key and fills in the default:
// a key with an owner follows the owner's topics unless told otherwise.
func (s *Server) publisherOwner(ctx context.Context, owner *string, access string) (*string, string, error) {
	if owner == nil {
		if access == "inherit" {
			return nil, "", bad("only a key that belongs to a user can follow that user's topics")
		}
		return nil, "explicit", nil
	}
	var status string
	err := s.Pool.QueryRow(ctx, "SELECT status FROM users WHERE id::text = $1", *owner).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, "", bad("the owner is not a known user")
	}
	if err != nil {
		return nil, "", err
	}
	if status == "pending_delete" {
		return nil, "", bad("the owner is being deleted")
	}
	switch access {
	case "":
		access = "inherit"
	case "inherit", "explicit":
	default:
		return nil, "", bad("topic_access must be inherit or explicit")
	}
	return owner, access, nil
}

func (s *Server) createPublisher(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name        string        `json:"name"`
		Description string        `json:"description"`
		AllTopics   bool          `json:"all_topics"`
		ExpiresAt   *time.Time    `json:"expires_at"`
		Sender      *store.Sender `json:"sender"`
		OwnerUserID string        `json:"owner_user_id"`
		TopicAccess string        `json:"topic_access"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 100 {
		return bad("name is required (100 characters at most)")
	}
	if err := publish.ValidateSender(in.Sender); err != nil {
		return bad(err.Error())
	}
	ctx := r.Context()
	var wantOwner *string
	if in.OwnerUserID != "" {
		wantOwner = &in.OwnerUserID
	}
	owner, access, err := s.publisherOwner(ctx, wantOwner, in.TopicAccess)
	if err != nil {
		return err
	}
	key, keyID := publish.NewKey()
	var id string
	err = s.Pool.QueryRow(ctx, `INSERT INTO publishers (name, description, key_id, key_hash, all_topics, expires_at, sender, owner_user_id, topic_access)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::uuid, $9) RETURNING id`,
		in.Name, in.Description, keyID, secret.HashKey(key), in.AllTopics, in.ExpiresAt, in.Sender, owner, access).Scan(&id)
	if store.IsUnique(err) {
		return bad("a publisher with that name already exists")
	}
	if err != nil {
		return err
	}
	p, err := s.loadPublisher(ctx, id)
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "publisher.create", "publisher", p.ID, p.Name, store.ResultOK, publisherDetail(p))
	return ok(w, map[string]any{"publisher": p, "key": key})
}

func (s *Server) updatePublisher(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Name        *string                `json:"name"`
		Description *string                `json:"description"`
		Status      *string                `json:"status"`
		AllTopics   *bool                  `json:"all_topics"`
		ExpiresAt   optional[time.Time]    `json:"expires_at"`
		Sender      optional[store.Sender] `json:"sender"`
		OwnerUserID optional[string]       `json:"owner_user_id"`
		TopicAccess *string                `json:"topic_access"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = trimmed(in.Name)
	if in.Name != nil && (*in.Name == "" || len(*in.Name) > 100) {
		return bad("name is required (100 characters at most)")
	}
	if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
		return bad("status must be active or disabled")
	}
	if err := publish.ValidateSender(in.Sender.Value); err != nil {
		return bad(err.Error())
	}
	ctx := r.Context()
	id := r.PathValue("id")
	current, err := s.loadPublisher(ctx, id)
	if err != nil {
		return err
	}
	owner, access := current.OwnerUserID, current.TopicAccess
	if in.OwnerUserID.Set || in.TopicAccess != nil {
		want := ""
		if in.TopicAccess != nil {
			want = *in.TopicAccess
		}
		if in.OwnerUserID.Set {
			owner = emptyToNil(in.OwnerUserID)
		} else if want == "" {
			want = access
		}
		// A key that keeps its owner keeps its setting; a key given to someone else starts
		// from the default again unless the request says otherwise.
		if want == "" && owner != nil && current.OwnerUserID != nil && *owner == *current.OwnerUserID {
			want = access
		}
		if owner, access, err = s.publisherOwner(ctx, owner, want); err != nil {
			return err
		}
	}
	tag, err := s.Pool.Exec(ctx, `UPDATE publishers SET name = COALESCE($2, name), description = COALESCE($3, description),
		status = COALESCE($4, status), all_topics = COALESCE($5, all_topics),
		expires_at = CASE WHEN $6 THEN $7::timestamptz ELSE expires_at END,
		sender = CASE WHEN $8 THEN $9::jsonb ELSE sender END,
		owner_user_id = $10::uuid, topic_access = $11, updated_at = now() WHERE id = $1`,
		id, in.Name, in.Description, in.Status, in.AllTopics, in.ExpiresAt.Set, in.ExpiresAt.Value, in.Sender.Set, in.Sender.Value, owner, access)
	if store.IsUnique(err) {
		return bad("a publisher with that name already exists")
	}
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	p, err := s.loadPublisher(ctx, id)
	if err != nil {
		return err
	}
	detail := publisherDetail(p)
	detail["status"] = p.Status
	store.Audit(ctx, s.Pool, s.actor(r), "publisher.update", "publisher", p.ID, p.Name, store.ResultOK, detail)
	return ok(w, p)
}

func publisherDetail(p *store.Publisher) map[string]any {
	detail := map[string]any{"all_topics": p.AllTopics, "topic_access": p.TopicAccess}
	if p.OwnerName != nil {
		detail["owner"] = *p.OwnerName
	}
	return detail
}

func (s *Server) deletePublisher(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	p, err := s.loadPublisher(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "DELETE FROM publishers WHERE id = $1", p.ID); err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "publisher.delete", "publisher", p.ID, p.Name, store.ResultOK, nil)
	return ok(w, map[string]any{"ok": true})
}

func (s *Server) rotateKey(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	key, keyID := publish.NewKey()
	tag, err := s.Pool.Exec(ctx, "UPDATE publishers SET key_id = $2, key_hash = $3, updated_at = now() WHERE id = $1",
		r.PathValue("id"), keyID, secret.HashKey(key))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	p, err := s.loadPublisher(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "publisher.rotate_key", "publisher", p.ID, p.Name, store.ResultOK, nil)
	return ok(w, map[string]any{"publisher": p, "key": key})
}

// ---- publish permissions ----

func (s *Server) putPermission(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		PublisherID string        `json:"publisher_id"`
		TopicID     string        `json:"topic_id"`
		Sender      *store.Sender `json:"sender"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if err := publish.ValidateSender(in.Sender); err != nil {
		return bad(err.Error())
	}
	ctx := r.Context()
	_, err := s.Pool.Exec(ctx, `INSERT INTO publish_permissions (publisher_id, topic_id, sender) VALUES ($1, $2, $3)
		ON CONFLICT (publisher_id, topic_id) DO UPDATE SET sender = EXCLUDED.sender`, in.PublisherID, in.TopicID, in.Sender)
	if err != nil {
		return err
	}
	perm, err := store.One[store.Permission](ctx, s.Pool, store.PermissionSelect+" WHERE pp.publisher_id = $1 AND pp.topic_id = $2", in.PublisherID, in.TopicID)
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "permission.set", "topic", perm.TopicID, perm.TopicName, store.ResultOK,
		map[string]any{"publisher": perm.PublisherName, "topic": perm.NtfyTopic})
	return ok(w, perm)
}

func (s *Server) deletePermission(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	perm, err := store.One[store.Permission](ctx, s.Pool, store.PermissionSelect+" WHERE pp.publisher_id = $1 AND pp.topic_id = $2",
		r.PathValue("publisher"), r.PathValue("topic"))
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "DELETE FROM publish_permissions WHERE publisher_id = $1 AND topic_id = $2", perm.PublisherID, perm.TopicID); err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "permission.revoke", "topic", perm.TopicID, perm.TopicName, store.ResultOK,
		map[string]any{"publisher": perm.PublisherName, "topic": perm.NtfyTopic})
	return ok(w, map[string]any{"ok": true})
}

// ---- rules ----

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.Many[store.Rule](r.Context(), s.Pool, store.RuleSelect+" ORDER BY r.position, r.created_at")
	if err != nil {
		return err
	}
	return ok(w, rows)
}

type ruleInput struct {
	Name        *string          `json:"name"`
	Type        *string          `json:"type"`
	Config      json.RawMessage  `json:"config"`
	TopicID     optional[string] `json:"topic_id"`
	PublisherID optional[string] `json:"publisher_id"`
	Enabled     *bool            `json:"enabled"`
	Position    *int             `json:"position"`
}

func emptyToNil(o optional[string]) *string {
	if o.Value == nil || *o.Value == "" {
		return nil
	}
	return o.Value
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) error {
	var in ruleInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	in.Name = trimmed(in.Name)
	if in.Name == nil || *in.Name == "" || in.Type == nil {
		return bad("a rule needs a name and a type")
	}
	if err := publish.ValidateRule(*in.Type, in.Config); err != nil {
		return bad(err.Error())
	}
	enabled := in.Enabled == nil || *in.Enabled
	position := 100
	if in.Position != nil {
		position = *in.Position
	}
	ctx := r.Context()
	var id string
	err := s.Pool.QueryRow(ctx, `INSERT INTO rules (name, type, config, topic_id, publisher_id, enabled, position)
		VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
		*in.Name, *in.Type, in.Config, emptyToNil(in.TopicID), emptyToNil(in.PublisherID), enabled, position).Scan(&id)
	if err != nil {
		return err
	}
	return s.ruleResult(w, r, id, "rule.create")
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) error {
	var in ruleInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	ctx := r.Context()
	id := r.PathValue("id")
	current, err := store.One[store.Rule](ctx, s.Pool, store.RuleSelect+" WHERE r.id = $1", id)
	if err != nil {
		return err
	}
	in.Name = trimmed(in.Name)
	if in.Name != nil && *in.Name == "" {
		return bad("a rule needs a name")
	}
	if in.Type != nil && *in.Type != current.Type {
		return bad("a rule's type cannot be changed; create a new rule instead")
	}
	if in.Config != nil {
		if err := publish.ValidateRule(current.Type, in.Config); err != nil {
			return bad(err.Error())
		}
	}
	_, err = s.Pool.Exec(ctx, `UPDATE rules SET name = COALESCE($2, name), config = COALESCE($3, config),
		topic_id = CASE WHEN $4 THEN $5::uuid ELSE topic_id END,
		publisher_id = CASE WHEN $6 THEN $7::uuid ELSE publisher_id END,
		enabled = COALESCE($8, enabled), position = COALESCE($9, position), updated_at = now() WHERE id = $1`,
		id, in.Name, in.Config, in.TopicID.Set, emptyToNil(in.TopicID), in.PublisherID.Set, emptyToNil(in.PublisherID), in.Enabled, in.Position)
	if err != nil {
		return err
	}
	return s.ruleResult(w, r, id, "rule.update")
}

func (s *Server) ruleResult(w http.ResponseWriter, r *http.Request, id, action string) error {
	rule, err := store.One[store.Rule](r.Context(), s.Pool, store.RuleSelect+" WHERE r.id = $1", id)
	if err != nil {
		return err
	}
	store.Audit(r.Context(), s.Pool, s.actor(r), action, "rule", rule.ID, rule.Name, store.ResultOK,
		map[string]any{"type": rule.Type, "enabled": rule.Enabled, "config": rule.Config})
	return ok(w, rule)
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	rule, err := store.One[store.Rule](ctx, s.Pool, store.RuleSelect+" WHERE r.id = $1", r.PathValue("id"))
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "DELETE FROM rules WHERE id = $1", rule.ID); err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "rule.delete", "rule", rule.ID, rule.Name, store.ResultOK, map[string]any{"type": rule.Type})
	return ok(w, map[string]any{"ok": true})
}

// ---- audit log ----

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 200 {
		limit = 50
	}
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	// category narrows to a group of actions: publish, or everything else.
	rows, err := store.Many[store.AuditEntry](r.Context(), s.Pool, `SELECT * FROM audit_log
		WHERE ($1 = 0 OR id < $1)
		AND ($2 = '' OR result = $2)
		AND ($3 = '' OR actor_type = $3)
		AND ($4 = '' OR action = $4 OR action LIKE $4 || '.%')
		AND ($5 = '' OR actor_name ILIKE '%' || $5 || '%' OR target_name ILIKE '%' || $5 || '%' OR action ILIKE '%' || $5 || '%' OR ip = $5)
		ORDER BY id DESC LIMIT $6`,
		before, q.Get("result"), q.Get("actor_type"), q.Get("action"), strings.TrimSpace(q.Get("q")), limit+1)
	if err != nil {
		return err
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	return ok(w, map[string]any{"entries": rows, "more": more})
}

// ---- reconcile ----

func (s *Server) listReconcile(w http.ResponseWriter, r *http.Request) error {
	runs, err := store.Many[manager.ReconcileRun](r.Context(), s.Pool, "SELECT * FROM reconcile_runs ORDER BY id DESC LIMIT 20")
	if err != nil {
		return err
	}
	return ok(w, runs)
}

func (s *Server) runReconcile(w http.ResponseWriter, r *http.Request) error {
	run, err := s.Mgr.Reconcile(r.Context(), "manual")
	if err != nil {
		return err
	}
	result, detail := store.ResultOK, map[string]any{"repaired": run.Repaired, "reported": run.Reported}
	if !run.OK {
		result, detail["error"] = store.ResultError, run.Error
	}
	store.Audit(r.Context(), s.Pool, s.actor(r), "reconcile.run", "ntfy", "", "reconcile", result, detail)
	return ok(w, run)
}

func (s *Server) listUnmanaged(w http.ResponseWriter, r *http.Request) error {
	users, err := s.Mgr.Unmanaged(r.Context())
	if err != nil {
		return err
	}
	return ok(w, users)
}

func (s *Server) adopt(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Username string `json:"username"`
		Name     string `json:"name"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	u, notes, err := s.Mgr.Adopt(r.Context(), s.actor(r), in.Username, in.Name)
	if err != nil {
		return err
	}
	return ok(w, map[string]any{"user": u, "changes": notes})
}

// ---- message templates ----

type templateInput struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	TopicID     string          `json:"topic_id"`
	Syntax      string          `json:"syntax"`
	Title       string          `json:"title"`
	Message     string          `json:"message"`
	Priority    string          `json:"priority"`
	Tags        string          `json:"tags"`
	Click       string          `json:"click"`
	Icon        string          `json:"icon"`
	Attach      string          `json:"attach"`
	Actions     string          `json:"actions"`
	Markdown    bool            `json:"markdown"`
	Variables   json.RawMessage `json:"variables"`
	Sample      json.RawMessage `json:"sample"`
	Enabled     *bool           `json:"enabled"`
}

// template turns the request body into a template and checks it.
func (in *templateInput) template() (*store.Template, error) {
	t := &store.Template{Name: strings.ToLower(strings.TrimSpace(in.Name)), Description: strings.TrimSpace(in.Description),
		Syntax: in.Syntax, Title: in.Title, Message: in.Message, Priority: in.Priority, Tags: in.Tags, Click: in.Click,
		Icon: in.Icon, Attach: in.Attach, Actions: in.Actions, Markdown: in.Markdown, Variables: in.Variables, Sample: in.Sample,
		Enabled: in.Enabled == nil || *in.Enabled}
	if in.TopicID != "" {
		t.TopicID = &in.TopicID
	}
	if t.Syntax == "" {
		t.Syntax = "simple"
	}
	if len(t.Variables) == 0 || string(t.Variables) == "null" {
		t.Variables = json.RawMessage("[]")
	}
	if len(t.Sample) == 0 || string(t.Sample) == "null" {
		t.Sample = json.RawMessage("{}")
	}
	if err := publish.ValidateTemplate(t); err != nil {
		return nil, bad(err.Error())
	}
	return t, nil
}

func (s *Server) loadTemplate(ctx context.Context, id string) (*store.Template, error) {
	return store.One[store.Template](ctx, s.Pool, store.TemplateSelect+" WHERE tp.id::text = $1", id)
}

func (s *Server) listTemplates(w http.ResponseWriter, r *http.Request) error {
	rows, err := store.Many[store.Template](r.Context(), s.Pool, store.TemplateSelect+" ORDER BY tp.topic_id IS NOT NULL, lower(tp.name)")
	if err != nil {
		return err
	}
	return ok(w, rows)
}

func (s *Server) getTemplate(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTemplate(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return ok(w, t)
}

func (s *Server) saveTemplate(w http.ResponseWriter, r *http.Request, id string) error {
	var in templateInput
	if err := readJSON(r, &in); err != nil {
		return err
	}
	t, err := in.template()
	if err != nil {
		return err
	}
	ctx := r.Context()
	if t.TopicID != nil {
		var exists bool
		if err := s.Pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM topics WHERE id::text = $1 AND status <> 'deleting')", *t.TopicID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return bad("the topic does not exist")
		}
	}
	action := "template.update"
	if id == "" {
		action = "template.create"
		err = s.Pool.QueryRow(ctx, `INSERT INTO templates (name, description, topic_id, syntax, title, message, priority, tags, click, icon,
			attach, actions, markdown, variables, sample, enabled)
			VALUES ($1, $2, $3::uuid, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16) RETURNING id`,
			t.Name, t.Description, t.TopicID, t.Syntax, t.Title, t.Message, t.Priority, t.Tags, t.Click, t.Icon,
			t.Attach, t.Actions, t.Markdown, t.Variables, t.Sample, t.Enabled).Scan(&id)
	} else {
		var tag pgconn.CommandTag
		tag, err = s.Pool.Exec(ctx, `UPDATE templates SET name = $2, description = $3, topic_id = $4::uuid, syntax = $5, title = $6,
			message = $7, priority = $8, tags = $9, click = $10, icon = $11, attach = $12, actions = $13, markdown = $14,
			variables = $15, sample = $16, enabled = $17, updated_at = now() WHERE id::text = $1`,
			id, t.Name, t.Description, t.TopicID, t.Syntax, t.Title, t.Message, t.Priority, t.Tags, t.Click, t.Icon,
			t.Attach, t.Actions, t.Markdown, t.Variables, t.Sample, t.Enabled)
		if err == nil && tag.RowsAffected() == 0 {
			return store.ErrNotFound
		}
		if err == nil {
			// A template that moved to another topic can no longer be a different topic's default.
			_, err = s.Pool.Exec(ctx, `UPDATE topics SET default_template_id = NULL
				WHERE default_template_id::text = $1 AND $2::uuid IS NOT NULL AND id <> $2::uuid`, id, t.TopicID)
		}
	}
	if store.IsUnique(err) {
		return bad("a template with that name already exists there")
	}
	if err != nil {
		return err
	}
	saved, err := s.loadTemplate(ctx, id)
	if err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), action, "template", saved.ID, saved.Name, store.ResultOK,
		map[string]any{"syntax": saved.Syntax, "enabled": saved.Enabled, "topic": saved.TopicName})
	return ok(w, saved)
}

func (s *Server) createTemplate(w http.ResponseWriter, r *http.Request) error {
	return s.saveTemplate(w, r, "")
}

func (s *Server) updateTemplate(w http.ResponseWriter, r *http.Request) error {
	return s.saveTemplate(w, r, r.PathValue("id"))
}

func (s *Server) deleteTemplate(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := s.loadTemplate(ctx, r.PathValue("id"))
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "DELETE FROM templates WHERE id = $1", t.ID); err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, s.actor(r), "template.delete", "template", t.ID, t.Name, store.ResultOK, nil)
	return ok(w, map[string]any{"deleted": true})
}

// previewTemplate renders a template that may not be saved yet, so the editor can show the
// result while typing. Nothing is sent or stored.
func (s *Server) previewTemplate(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Template templateInput  `json:"template"`
		Input    map[string]any `json:"input"`
	}
	if err := readJSON(r, &in); err != nil {
		return err
	}
	if in.Template.Name == "" {
		in.Template.Name = "preview"
	}
	t, err := in.Template.template()
	if err != nil {
		return ok(w, map[string]any{"error": err.Error()})
	}
	rendered, err := publish.RenderTemplate(t, in.Input)
	if err != nil {
		return ok(w, map[string]any{"error": err.Error()})
	}
	return ok(w, map[string]any{"rendered": rendered})
}
