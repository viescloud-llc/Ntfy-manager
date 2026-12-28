package publish

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"ntfy-manager/internal/httpx"
	"ntfy-manager/internal/manager"
	"ntfy-manager/internal/ntfy"
	"ntfy-manager/internal/secret"
	"ntfy-manager/internal/store"
)

var sequenceRe = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)

// KeyPrefix starts every publisher API key: nmk_<key id>_<secret>.
const KeyPrefix = "nmk_"

// NewKey returns a new publisher key and the ID it is looked up by.
func NewKey() (key, keyID string) {
	keyID = secret.LowerToken(10)
	return KeyPrefix + keyID + "_" + secret.Token(40), keyID
}

type Handler struct {
	Pool       *store.Pool
	Mgr        *manager.Service
	Engine     *Engine
	MaxBody    int64
	TrustProxy bool
}

func NewHandler(pool *store.Pool, mgr *manager.Service, maxBody int64, trustProxy bool) *Handler {
	h := &Handler{Pool: pool, Mgr: mgr, MaxBody: maxBody, TrustProxy: trustProxy}
	h.Engine = NewEngine(h)
	return h
}

// CountDelivered counts delivered messages since a time. An empty ID matches any.
func (h *Handler) CountDelivered(ctx context.Context, publisherID, topicID string, since time.Time) (int, error) {
	var n int
	err := h.Pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'publish' AND result = 'ok' AND ts >= $3
		AND ($1 = '' OR actor_id = $1) AND ($2 = '' OR target_id = $2)`, publisherID, topicID, since).Scan(&n)
	return n, err
}

func fail(w http.ResponseWriter, status int, msg string, extra map[string]any) {
	body := map[string]any{"http": status, "code": status*100 + 1, "error": msg}
	for k, v := range extra {
		body[k] = v
	}
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer realm="ntfy-manager"`)
	}
	httpx.JSON(w, status, body)
}

// apiKey extracts the publisher key from the request, in the same places ntfy accepts credentials.
func apiKey(r *http.Request) string {
	value := r.Header.Get("Authorization")
	if value == "" {
		// ntfy's "auth" query parameter: the Authorization header value, base64url-encoded.
		if q := r.URL.Query().Get("auth"); q != "" {
			if raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(q, "=")); err == nil {
				value = string(raw)
			}
		}
	}
	scheme, rest, ok := strings.Cut(strings.TrimSpace(value), " ")
	if !ok {
		return ""
	}
	rest = strings.TrimSpace(rest)
	switch strings.ToLower(scheme) {
	case "bearer":
		return rest
	case "basic":
		raw, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return ""
		}
		user, pass, _ := strings.Cut(string(raw), ":")
		if pass != "" {
			return pass
		}
		return user
	}
	return ""
}

func (h *Handler) authenticate(ctx context.Context, key string) (*store.Publisher, string) {
	if !strings.HasPrefix(key, KeyPrefix) {
		return nil, "missing or malformed API key"
	}
	keyID, _, ok := strings.Cut(strings.TrimPrefix(key, KeyPrefix), "_")
	if !ok {
		return nil, "missing or malformed API key"
	}
	p, err := store.One[store.Publisher](ctx, h.Pool, "SELECT "+store.PublisherColumns+" FROM publishers p WHERE p.key_id = $1", keyID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("publish: publisher lookup: %v", err)
		}
		return nil, "unknown API key"
	}
	if !secret.Equal(secret.HashKey(key), p.KeyHash) {
		return nil, "unknown API key"
	}
	if p.Status != "active" {
		return p, "publisher is disabled"
	}
	if p.ExpiresAt != nil && p.ExpiresAt.Before(time.Now()) {
		return p, "API key has expired"
	}
	if p.OwnerStatus != nil && *p.OwnerStatus == "pending_delete" {
		return p, "the owner of this API key is being deleted"
	}
	return p, ""
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, PUT, POST, DELETE")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if len(segs) == 1 && segs[0] == "" {
		segs = nil
	}
	post := r.Method == http.MethodPost || r.Method == http.MethodPut
	m := &Message{}
	jsonMode := false
	switch {
	case len(segs) == 0 && post:
		jsonMode = true
	case len(segs) == 0:
		httpx.JSON(w, http.StatusOK, map[string]any{"service": "ntfy-manager", "role": "publish endpoint"})
		return
	case len(segs) == 2 && segs[0] == "v1" && segs[1] == "health":
		httpx.JSON(w, http.StatusOK, map[string]any{"healthy": true})
		return
	case len(segs) == 1 && post:
		m.Topic = segs[0]
	case len(segs) == 2 && r.Method == http.MethodGet && (segs[1] == "publish" || segs[1] == "send" || segs[1] == "trigger"):
		m.Topic = segs[0]
	case len(segs) == 2 && post:
		m.Topic, m.SequenceID = segs[0], segs[1]
	case len(segs) == 2 && r.Method == http.MethodDelete:
		m.Topic, m.SequenceID, m.Control = segs[0], segs[1], "delete"
	case len(segs) == 3 && r.Method == http.MethodPut && (segs[2] == "clear" || segs[2] == "read"):
		m.Topic, m.SequenceID, m.Control = segs[0], segs[1], "clear"
	case len(segs) >= 1 && r.Method == http.MethodGet:
		fail(w, http.StatusMethodNotAllowed, "this endpoint only publishes; subscribe on the ntfy server itself", nil)
		return
	default:
		fail(w, http.StatusNotFound, "not found", nil)
		return
	}
	h.publish(w, r, m, jsonMode)
}

func (h *Handler) publish(w http.ResponseWriter, r *http.Request, m *Message, jsonMode bool) {
	ctx := r.Context()
	ip := httpx.ClientIP(r, h.TrustProxy)
	action := "publish"
	if m.Control != "" {
		action = "publish." + m.Control
	}
	actor := store.Actor{Type: "anonymous", IP: ip}
	topicID, topicName := "", clip(m.Topic, 64)
	detail := map[string]any{}
	reject := func(status int, result, reason string, extra map[string]any) {
		detail["reason"] = reason
		detail["status"] = status
		store.Audit(ctx, h.Pool, actor, action, "topic", topicID, topicName, result, detail)
		fail(w, status, reason, extra)
	}

	// Without any key the request can still be accepted further down, if the topic takes
	// messages from everyone. A key that is present but wrong is always refused.
	key := apiKey(r)
	pub, problem := h.authenticate(ctx, key)
	keyless := key == "" && m.Control == ""
	if pub != nil {
		actor = store.Actor{Type: "publisher", ID: pub.ID, Name: pub.Name, IP: ip}
	}
	if pub != nil && pub.OwnerUserID != nil {
		detail["owner_id"] = *pub.OwnerUserID
		if pub.OwnerName != nil {
			detail["owner"] = *pub.OwnerName
		}
	}
	if problem != "" && !keyless {
		reject(http.StatusUnauthorized, store.ResultRejected, problem, nil)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, h.MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			reject(http.StatusRequestEntityTooLarge, store.ResultRejected, "the request body is larger than this server accepts", nil)
		} else {
			reject(http.StatusBadRequest, store.ResultRejected, "the request body could not be read", nil)
		}
		return
	}
	switch {
	case m.Control != "":
	case jsonMode:
		err = ParseJSON(r, body, m)
	default:
		err = ParseRequest(r, body, m)
	}
	topicName = clip(m.Topic, 64)
	if err == nil && m.SequenceID != "" && !sequenceRe.MatchString(m.SequenceID) {
		// The ID becomes part of the path sent to ntfy, so it must not be able to change that path.
		err = errors.New("a sequence ID may only contain letters, digits, - and _ (64 at most)")
	}
	if err != nil {
		reject(http.StatusBadRequest, store.ResultRejected, err.Error(), nil)
		return
	}
	detail["ntfy_topic"] = topicName

	// An unknown topic and a topic without permission get the same answer, so a key cannot be
	// used to find out which topics exist.
	const denied = "this API key may not publish to that topic"
	topic, err := store.One[store.Topic](ctx, h.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.ntfy_name = $1", m.Topic)
	if errors.Is(err, store.ErrNotFound) {
		if pub == nil {
			reject(http.StatusUnauthorized, store.ResultRejected, problem, nil)
			return
		}
		reject(http.StatusForbidden, store.ResultRejected, denied, nil)
		return
	}
	if err != nil {
		h.internal(w, reject, err)
		return
	}
	topicID, topicName = topic.ID, topic.Name
	var perm *store.Permission
	// What the rules and the sender label see as the publisher: nobody, for a keyless message.
	var pubID any
	pubName, pubKey := "anonymous", ""
	var pubSender *store.Sender
	if pub == nil {
		if !topic.PublicWrite {
			reject(http.StatusUnauthorized, store.ResultRejected, problem, nil)
			return
		}
		// All keyless senders share one identity, so a per-publisher rate limit counts them together.
		actor.ID, actor.Name, pubKey = pubName, pubName, pubName
		detail["access"] = "public"
	} else {
		pubID, pubName, pubKey, pubSender = pub.ID, pub.Name, pub.ID, pub.Sender
		perm, err = store.One[store.Permission](ctx, h.Pool, store.PermissionSelect+" WHERE pp.publisher_id = $1 AND pp.topic_id = $2", pub.ID, topic.ID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			h.internal(w, reject, err)
			return
		}
	}
	if pub != nil && perm == nil && !pub.AllTopics {
		// A key that follows its owner may publish wherever the owner can read right now.
		inherited := false
		if pub.TopicAccess == "inherit" && pub.OwnerUserID != nil {
			err = h.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM grants WHERE user_id = $1 AND topic_id = $2 AND status = 'active')`,
				*pub.OwnerUserID, topic.ID).Scan(&inherited)
			if err != nil {
				h.internal(w, reject, err)
				return
			}
		}
		if !inherited {
			reject(http.StatusForbidden, store.ResultRejected, denied, nil)
			return
		}
		detail["access"] = "inherited"
	}
	if topic.Status != "active" {
		reject(http.StatusForbidden, store.ResultRejected, "this topic is "+topic.Status, nil)
		return
	}

	if m.Control == "" && !m.UnifiedPush {
		tpl, status, err := h.resolveTemplate(ctx, r, topic)
		if err != nil {
			if status == http.StatusInternalServerError {
				h.internal(w, reject, err)
			} else {
				reject(status, store.ResultRejected, err.Error(), nil)
			}
			return
		}
		if tpl != nil {
			detail["template"] = tpl.Name
			if err := applyTemplate(r, tpl, body, jsonMode, m); err != nil {
				reject(http.StatusBadRequest, store.ResultRejected, fmt.Sprintf("template %q: %v", tpl.Name, err), map[string]any{"template": tpl.Name})
				return
			}
		}
	}

	rules, err := store.Many[store.Rule](ctx, h.Pool, store.RuleSelect+` WHERE r.enabled
		AND (r.topic_id IS NULL OR r.topic_id = $1) AND (r.publisher_id IS NULL OR r.publisher_id = $2::uuid)
		ORDER BY r.position, r.created_at`, topic.ID, pubID)
	if err != nil {
		h.internal(w, reject, err)
		return
	}
	decision := h.Engine.Evaluate(ctx, rules, m, Env{PublisherID: pubKey, TopicID: topic.ID, IP: ip, Now: time.Now()})
	if decision.Rejected {
		detail["rule"] = decision.RuleName
		detail["rule_id"] = decision.RuleID
		result := store.ResultRejected
		if decision.Status == http.StatusInternalServerError {
			result = store.ResultError
		}
		reject(decision.Status, result, decision.Reason, map[string]any{"rule": decision.RuleName})
		return
	}
	changes := decision.Changes

	general, err := h.Mgr.General(ctx)
	if err != nil {
		h.internal(w, reject, err)
		return
	}
	var permSender *store.Sender
	if perm != nil {
		permSender = perm.Sender
	}
	topicTitle := ""
	if topic.DefaultTitle {
		topicTitle = topic.Name
	}
	sender := ResolveSender(general.Sender, topic.Sender, pubSender, permSender)
	changes = append(changes, ApplySender(m, sender, pubName, topic.Name, topicTitle)...)

	if m.Control == "" {
		detail["priority"] = m.Priority
		detail["features"] = m.Features()
		detail["message_bytes"] = len(m.Text)
		if n := m.AttachmentSize(); n > 0 {
			detail["attachment_bytes"] = n
		}
		detail["sender_mode"] = sender.Mode
		if general.AuditStoreContent {
			detail["title"] = m.Title
			detail["message"] = clip(m.Text, 4096)
		}
	}
	if m.SequenceID != "" {
		detail["sequence_id"] = clip(m.SequenceID, 64)
	}
	if len(changes) > 0 {
		detail["changes"] = changes
	}

	conn, err := h.Mgr.Conn(ctx)
	if err != nil {
		reject(http.StatusServiceUnavailable, store.ResultError, "not delivered: "+err.Error(), nil)
		return
	}
	method, path, header, out := m.Render()
	resp, err := conn.Client.Publish(ctx, conn.Publisher, ntfy.PublishRequest{Method: method, Path: path, Header: header, Body: out})
	if err != nil {
		log.Printf("publish: forward to ntfy failed: %v", err)
		reject(http.StatusBadGateway, store.ResultError, "not delivered: the ntfy server could not be reached", nil)
		return
	}
	if resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden {
		log.Printf("publish: ntfy refused the manager's publishing account (HTTP %d)", resp.Status)
		reject(http.StatusBadGateway, store.ResultError, "not delivered: ntfy refused the manager's publishing account; check the ntfy connection in Settings", nil)
		return
	}
	if resp.Status < 200 || resp.Status >= 300 {
		var ntfyErr struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(resp.Body, &ntfyErr)
		detail["reason"] = "ntfy: " + ntfyErr.Error
		detail["status"] = resp.Status
		store.Audit(ctx, h.Pool, actor, action, "topic", topicID, topicName, store.ResultRejected, detail)
		passThrough(w, resp.Status, resp.ContentType, resp.Body)
		return
	}

	var delivered struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(resp.Body, &delivered)
	detail["message_id"] = delivered.ID
	h.Engine.Commit(decision)
	store.Audit(ctx, h.Pool, actor, action, "topic", topicID, topicName, store.ResultOK, detail)
	if pub != nil {
		_, _ = h.Pool.Exec(context.WithoutCancel(ctx), "UPDATE publishers SET last_used_at = now(), last_used_ip = $2 WHERE id = $1", pub.ID, ip)
	}
	passThrough(w, resp.Status, resp.ContentType, resp.Body)
}

func (h *Handler) internal(_ http.ResponseWriter, reject func(int, string, string, map[string]any), err error) {
	log.Printf("publish: %v", err)
	reject(http.StatusInternalServerError, store.ResultError, "internal error; the message was not delivered", nil)
}

func passThrough(w http.ResponseWriter, status int, contentType string, body []byte) {
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "…"
}

// resolveTemplate decides which of the manager's templates, if any, shapes this message. A name
// the manager does not know is left for ntfy, which has templates of its own, unless the topic
// only accepts the manager's templates.
func (h *Handler) resolveTemplate(ctx context.Context, r *http.Request, topic *store.Topic) (*store.Template, int, error) {
	choice, name := templateRequest(r)
	var tpl *store.Template
	var err error
	switch choice {
	case templateNamed:
		// A template of this topic comes before a shared one with the same name.
		tpl, err = store.One[store.Template](ctx, h.Pool, store.TemplateSelect+` WHERE lower(tp.name) = $1 AND tp.enabled
			AND (tp.topic_id IS NULL OR tp.topic_id = $2) ORDER BY tp.topic_id IS NULL LIMIT 1`, name, topic.ID)
	case templateNone:
		if topic.DefaultTemplateID != nil {
			tpl, err = store.One[store.Template](ctx, h.Pool, store.TemplateSelect+` WHERE tp.id = $1 AND tp.enabled
				AND (tp.topic_id IS NULL OR tp.topic_id = $2)`, *topic.DefaultTemplateID, topic.ID)
		}
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, http.StatusInternalServerError, err
	}
	if tpl == nil && topic.RequireTemplate {
		if choice == templateNamed {
			return nil, http.StatusBadRequest, fmt.Errorf("this topic has no template named %q, and only accepts messages sent with one of its templates", name)
		}
		return nil, http.StatusBadRequest, errors.New("this topic only accepts messages sent with a template: add ?template=<name>")
	}
	return tpl, 0, nil
}

// applyTemplate replaces the content of a parsed message with what the template makes of the
// values in the request.
func applyTemplate(r *http.Request, tpl *store.Template, body []byte, jsonMode bool, m *Message) error {
	input, err := TemplateInput(r.URL.Query(), body)
	if err != nil {
		return err
	}
	rendered, err := RenderTemplate(tpl, input)
	if err != nil {
		return err
	}
	// The body carried values, not a message, an upload or a payload for ntfy's own templating.
	m.Template, m.Body, m.BodyOpaque, m.Upload = "", nil, false, false
	if !jsonMode {
		m.Text = strings.ReplaceAll(param(r, "message"), `\n`, "\n")
	}
	rendered.Apply(m)
	return nil
}
