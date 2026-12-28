// Package store holds the row types and the small query helpers shared by the rest of the app.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("not found")

// Querier is satisfied by a pool, a connection and a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// Many runs a query and maps each row onto T by column name.
func Many[T any](ctx context.Context, q Querier, sql string, args ...any) ([]T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByNameLax[T])
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

// One returns the single row of a query, or ErrNotFound.
func One[T any](ctx context.Context, q Querier, sql string, args ...any) (*T, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	v, err := pgx.CollectOneRow(rows, pgx.RowToStructByNameLax[T])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// IsUnique reports whether err is a unique-constraint violation.
func IsUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// IsBadInput reports errors caused by a malformed value, such as an ID that is not a UUID.
func IsBadInput(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "22P02" || pg.Code == "23503" || pg.Code == "23514")
}

// Sender says how the publisher is shown to subscribers. A nil *Sender means "inherit".
type Sender struct {
	// Mode is one of hidden, tag, title_prefix, title_suffix, body_header, body_footer, custom.
	Mode string `json:"mode"`
	// Template is the text added by the single-part modes; empty uses the mode's default.
	Template string `json:"template,omitempty"`
	// The three below are used by the custom mode. Empty leaves that part unchanged.
	Title   string `json:"title,omitempty"`
	Message string `json:"message,omitempty"`
	Tag     string `json:"tag,omitempty"`
}

type Admin struct {
	ID           string     `db:"id" json:"id"`
	Username     string     `db:"username" json:"username"`
	PasswordHash string     `db:"password_hash" json:"-"`
	CreatedAt    time.Time  `db:"created_at" json:"created_at"`
	LastLoginAt  *time.Time `db:"last_login_at" json:"last_login_at"`
}

type User struct {
	ID           string    `db:"id" json:"id"`
	Name         string    `db:"name" json:"name"`
	NtfyUsername string    `db:"ntfy_username" json:"ntfy_username"`
	Note         string    `db:"note" json:"note"`
	Origin       string    `db:"origin" json:"origin"`
	Status       string    `db:"status" json:"status"`
	NeedsReset   bool      `db:"needs_reset" json:"needs_reset"`
	MgmtToken    []byte    `db:"mgmt_token" json:"-"`
	CanIssue     bool      `db:"can_issue" json:"can_issue_tokens"`
	SyncAttempts int       `db:"sync_attempts" json:"sync_attempts"`
	LastError    string    `db:"last_error" json:"last_error"`
	CreatedAt    time.Time `db:"created_at" json:"created_at"`
	UpdatedAt    time.Time `db:"updated_at" json:"updated_at"`
	GrantCount   int       `db:"grant_count" json:"grant_count"`
}

// UserColumns selects a User including the derived columns.
const UserColumns = `u.id, u.name, u.ntfy_username, u.note, u.origin, u.status, u.needs_reset, u.mgmt_token,
	(u.mgmt_token IS NOT NULL) AS can_issue, u.sync_attempts, u.last_error, u.created_at, u.updated_at,
	(SELECT count(*) FROM grants g WHERE g.user_id = u.id AND g.status <> 'pending_revoke')::int AS grant_count`

type UserToken struct {
	ID        string     `db:"id" json:"id"`
	UserID    string     `db:"user_id" json:"user_id"`
	Label     string     `db:"label" json:"label"`
	TokenHash []byte     `db:"token_hash" json:"-"`
	Hint      string     `db:"hint" json:"hint"`
	ExpiresAt *time.Time `db:"expires_at" json:"expires_at"`
	CreatedAt time.Time  `db:"created_at" json:"created_at"`
}

type Topic struct {
	ID           string    `db:"id" json:"id"`
	Name         string    `db:"name" json:"name"`
	NtfyName     string    `db:"ntfy_name" json:"ntfy_name"`
	Description  string    `db:"description" json:"description"`
	Owner        string    `db:"owner" json:"owner"`
	Origin       string    `db:"origin" json:"origin"`
	Status       string    `db:"status" json:"status"`
	DefaultTitle bool      `db:"default_title" json:"default_title"`
	Sender       *Sender   `db:"sender" json:"sender"`
	CreatedAt    time.Time `db:"created_at" json:"created_at"`
	UpdatedAt    time.Time `db:"updated_at" json:"updated_at"`
	Subscribers  int       `db:"subscribers" json:"subscribers"`
	Publishers   int       `db:"publishers" json:"publishers"`
	// PublicRead lets anyone subscribe on ntfy without a login; PublicReadSynced is false until
	// ntfy has confirmed the wanted state. PublicWrite lets anyone publish through the manager
	// without an API key.
	PublicRead       bool   `db:"public_read" json:"public_read"`
	PublicReadSynced bool   `db:"public_read_synced" json:"public_read_synced"`
	PublicReadError  string `db:"public_read_error" json:"public_read_error"`
	PublicWrite      bool   `db:"public_write" json:"public_write"`
	// DirectWrite says who may publish on ntfy itself, past the manager: off, users (every user
	// with access to the topic) or everyone (also people without a login).
	DirectWrite string `db:"direct_write" json:"direct_write"`
	// DefaultTemplateID is the template used when a publisher names none; RequireTemplate
	// refuses messages that do not go through one of the manager's templates.
	DefaultTemplateID *string `db:"default_template_id" json:"default_template_id"`
	RequireTemplate   bool    `db:"require_template" json:"require_template"`
}

// Template turns a few values sent by a publisher into a full notification.
type Template struct {
	ID          string          `db:"id" json:"id"`
	Name        string          `db:"name" json:"name"`
	Description string          `db:"description" json:"description"`
	TopicID     *string         `db:"topic_id" json:"topic_id"`
	Syntax      string          `db:"syntax" json:"syntax"`
	Title       string          `db:"title" json:"title"`
	Message     string          `db:"message" json:"message"`
	Priority    string          `db:"priority" json:"priority"`
	Tags        string          `db:"tags" json:"tags"`
	Click       string          `db:"click" json:"click"`
	Icon        string          `db:"icon" json:"icon"`
	Attach      string          `db:"attach" json:"attach"`
	Actions     string          `db:"actions" json:"actions"`
	Markdown    bool            `db:"markdown" json:"markdown"`
	Variables   json.RawMessage `db:"variables" json:"variables"`
	Sample      json.RawMessage `db:"sample" json:"sample"`
	Enabled     bool            `db:"enabled" json:"enabled"`
	CreatedAt   time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time       `db:"updated_at" json:"updated_at"`
	TopicName   *string         `db:"topic_name" json:"topic_name"`
}

const TemplateSelect = `SELECT tp.id, tp.name, tp.description, tp.topic_id, tp.syntax, tp.title, tp.message, tp.priority, tp.tags,
	tp.click, tp.icon, tp.attach, tp.actions, tp.markdown, tp.variables, tp.sample, tp.enabled, tp.created_at, tp.updated_at,
	(SELECT t.name FROM topics t WHERE t.id = tp.topic_id) AS topic_name
	FROM templates tp`

const TopicColumns = `t.id, t.name, t.ntfy_name, t.description, t.owner, t.origin, t.status, t.default_title,
	t.sender, t.created_at, t.updated_at, t.public_read, t.public_read_synced, t.public_read_error, t.public_write, t.direct_write,
	t.default_template_id, t.require_template,
	(SELECT count(*) FROM grants g WHERE g.topic_id = t.id AND g.status <> 'pending_revoke')::int AS subscribers,
	(SELECT count(*) FROM publish_permissions p WHERE p.topic_id = t.id)::int AS publishers`

// Grant is a read grant joined with the names needed to show and apply it.
type Grant struct {
	UserID       string    `db:"user_id" json:"user_id"`
	TopicID      string    `db:"topic_id" json:"topic_id"`
	Status       string    `db:"status" json:"status"`
	SyncAttempts int       `db:"sync_attempts" json:"sync_attempts"`
	LastError    string    `db:"last_error" json:"last_error"`
	CreatedAt    time.Time `db:"created_at" json:"created_at"`
	UserName     string    `db:"user_name" json:"user_name"`
	NtfyUsername string    `db:"ntfy_username" json:"ntfy_username"`
	UserStatus   string    `db:"user_status" json:"user_status"`
	TopicName    string    `db:"topic_name" json:"topic_name"`
	NtfyTopic    string    `db:"ntfy_topic" json:"ntfy_topic"`
	// CanWrite lets this user publish to the topic on ntfy itself. DirectWrite is the topic's
	// own setting, which can give the same to every user of the topic.
	CanWrite    bool   `db:"can_write" json:"can_write"`
	DirectWrite string `db:"direct_write" json:"direct_write"`
}

// Writes reports whether the grant should let the user publish on ntfy itself.
func (g *Grant) Writes() bool { return g.CanWrite || g.DirectWrite != "off" }

const GrantSelect = `SELECT g.user_id, g.topic_id, g.status, g.sync_attempts, g.last_error, g.created_at,
	u.name AS user_name, u.ntfy_username, u.status AS user_status, t.name AS topic_name, t.ntfy_name AS ntfy_topic,
	g.can_write, t.direct_write
	FROM grants g JOIN users u ON u.id = g.user_id JOIN topics t ON t.id = g.topic_id`

type Publisher struct {
	ID          string     `db:"id" json:"id"`
	Name        string     `db:"name" json:"name"`
	Description string     `db:"description" json:"description"`
	KeyID       string     `db:"key_id" json:"key_id"`
	KeyHash     []byte     `db:"key_hash" json:"-"`
	Status      string     `db:"status" json:"status"`
	AllTopics   bool       `db:"all_topics" json:"all_topics"`
	ExpiresAt   *time.Time `db:"expires_at" json:"expires_at"`
	Sender      *Sender    `db:"sender" json:"sender"`
	LastUsedAt  *time.Time `db:"last_used_at" json:"last_used_at"`
	LastUsedIP  string     `db:"last_used_ip" json:"last_used_ip"`
	CreatedAt   time.Time  `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time  `db:"updated_at" json:"updated_at"`
	TopicCount  int        `db:"topic_count" json:"topic_count"`
	// OwnerUserID is the user this key belongs to, if any. TopicAccess is "inherit" (the topics
	// the owner can read, plus any listed for the key) or "explicit" (only the listed topics).
	OwnerUserID *string `db:"owner_user_id" json:"owner_user_id"`
	TopicAccess string  `db:"topic_access" json:"topic_access"`
	OwnerName   *string `db:"owner_name" json:"owner_name"`
	OwnerStatus *string `db:"owner_status" json:"owner_status"`
}

const PublisherColumns = `p.id, p.name, p.description, p.key_id, p.key_hash, p.status, p.all_topics, p.expires_at,
	p.sender, p.last_used_at, p.last_used_ip, p.created_at, p.updated_at,
	p.owner_user_id, p.topic_access,
	(SELECT u.ntfy_username FROM users u WHERE u.id = p.owner_user_id) AS owner_name,
	(SELECT u.status FROM users u WHERE u.id = p.owner_user_id) AS owner_status,
	(SELECT count(*) FROM (
		SELECT pp.topic_id FROM publish_permissions pp WHERE pp.publisher_id = p.id
		UNION
		SELECT g.topic_id FROM grants g WHERE p.topic_access = 'inherit' AND g.user_id = p.owner_user_id AND g.status = 'active'
	) allowed)::int AS topic_count`

type Permission struct {
	PublisherID   string    `db:"publisher_id" json:"publisher_id"`
	TopicID       string    `db:"topic_id" json:"topic_id"`
	Sender        *Sender   `db:"sender" json:"sender"`
	CreatedAt     time.Time `db:"created_at" json:"created_at"`
	PublisherName string    `db:"publisher_name" json:"publisher_name"`
	TopicName     string    `db:"topic_name" json:"topic_name"`
	NtfyTopic     string    `db:"ntfy_topic" json:"ntfy_topic"`
}

const PermissionSelect = `SELECT pp.publisher_id, pp.topic_id, pp.sender, pp.created_at,
	p.name AS publisher_name, t.name AS topic_name, t.ntfy_name AS ntfy_topic
	FROM publish_permissions pp JOIN publishers p ON p.id = pp.publisher_id JOIN topics t ON t.id = pp.topic_id`

type Rule struct {
	ID            string          `db:"id" json:"id"`
	Name          string          `db:"name" json:"name"`
	Type          string          `db:"type" json:"type"`
	Config        json.RawMessage `db:"config" json:"config"`
	TopicID       *string         `db:"topic_id" json:"topic_id"`
	PublisherID   *string         `db:"publisher_id" json:"publisher_id"`
	Enabled       bool            `db:"enabled" json:"enabled"`
	Position      int             `db:"position" json:"position"`
	CreatedAt     time.Time       `db:"created_at" json:"created_at"`
	UpdatedAt     time.Time       `db:"updated_at" json:"updated_at"`
	TopicName     *string         `db:"topic_name" json:"topic_name"`
	PublisherName *string         `db:"publisher_name" json:"publisher_name"`
}

const RuleSelect = `SELECT r.id, r.name, r.type, r.config, r.topic_id, r.publisher_id, r.enabled, r.position,
	r.created_at, r.updated_at, t.name AS topic_name, p.name AS publisher_name
	FROM rules r LEFT JOIN topics t ON t.id = r.topic_id LEFT JOIN publishers p ON p.id = r.publisher_id`

type AuditEntry struct {
	ID         int64           `db:"id" json:"id"`
	TS         time.Time       `db:"ts" json:"ts"`
	ActorType  string          `db:"actor_type" json:"actor_type"`
	ActorID    string          `db:"actor_id" json:"actor_id"`
	ActorName  string          `db:"actor_name" json:"actor_name"`
	Action     string          `db:"action" json:"action"`
	TargetType string          `db:"target_type" json:"target_type"`
	TargetID   string          `db:"target_id" json:"target_id"`
	TargetName string          `db:"target_name" json:"target_name"`
	Result     string          `db:"result" json:"result"`
	IP         string          `db:"ip" json:"ip"`
	Detail     json.RawMessage `db:"detail" json:"detail"`
}

// Actor identifies who did something, for the audit log.
type Actor struct {
	Type string
	ID   string
	Name string
	IP   string
}

var System = Actor{Type: "system", Name: "ntfy-manager"}

// Audit results.
const (
	ResultOK       = "ok"
	ResultPending  = "pending"
	ResultRejected = "rejected"
	ResultError    = "error"
)

// Audit appends one entry. A failure to write is logged and does not undo the action it describes.
func Audit(ctx context.Context, q Querier, a Actor, action, targetType, targetID, targetName, result string, detail map[string]any) {
	if detail == nil {
		detail = map[string]any{}
	}
	d, err := json.Marshal(detail)
	if err != nil {
		d = []byte(`{}`)
	}
	// The entry must be written even if the request that caused it has been cancelled, and a
	// slow moment in the database or the network must not lose it: wait generously, try twice.
	for attempt := 0; attempt < 2; attempt++ {
		err = func() error {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
			defer cancel()
			_, err := q.Exec(ctx, `INSERT INTO audit_log (actor_type, actor_id, actor_name, action, target_type, target_id, target_name, result, ip, detail)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
				a.Type, a.ID, a.Name, action, targetType, targetID, targetName, result, a.IP, d)
			return err
		}()
		if err == nil {
			return
		}
	}
	if err != nil {
		log.Printf("audit: could not record %s %s/%s (%s): %v", action, targetType, targetName, result, err)
	}
}

// GetSetting loads one settings row. found is false when the row does not exist.
func GetSetting(ctx context.Context, q Querier, key string) (value json.RawMessage, secret []byte, found bool, err error) {
	rows, err := q.Query(ctx, "SELECT value, secret FROM settings WHERE key = $1", key)
	if err != nil {
		return nil, nil, false, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, nil, false, rows.Err()
	}
	if err := rows.Scan(&value, &secret); err != nil {
		return nil, nil, false, err
	}
	return value, secret, true, rows.Err()
}

// PutSetting writes a settings row, replacing any existing one.
func PutSetting(ctx context.Context, q Querier, key string, value any, secret []byte) error {
	v, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO settings (key, value, secret) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, secret = EXCLUDED.secret, updated_at = now()`, key, v, secret)
	return err
}

// Pool is the concrete pool type, re-exported so callers need one import.
type Pool = pgxpool.Pool
