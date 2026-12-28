package manager

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"ntfy-manager/internal/ntfy"
	"ntfy-manager/internal/secret"
	"ntfy-manager/internal/store"
)

var (
	noExpiry time.Time

	usernameRe = regexp.MustCompile(`^[-_.@a-zA-Z0-9]{1,64}$`)
	topicRe    = regexp.MustCompile(`^[-_A-Za-z0-9]{1,64}$`)
	slugStrip  = regexp.MustCompile(`[^a-z0-9]+`)

	// Names ntfy itself refuses as topics.
	reservedTopics = map[string]bool{"docs": true, "static": true, "file": true, "app": true, "metrics": true,
		"account": true, "settings": true, "signup": true, "login": true, "v1": true}
)

func slug(name string, max int) string {
	s := strings.Trim(slugStrip.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(s) > max {
		s = strings.Trim(s[:max], "-")
	}
	return s
}

// GenerateTopicName returns an unguessable ntfy topic name: a readable prefix plus 24 random
// characters (about 124 bits).
func GenerateTopicName(display string) string {
	prefix := slug(display, 24)
	if prefix == "" {
		prefix = "topic"
	}
	return prefix + "-" + secret.LowerToken(24)
}

// ValidTopicName reports whether ntfy will accept the name as a topic.
func ValidTopicName(name string) bool {
	return topicRe.MatchString(name) && !reservedTopics[name]
}

func (s *Service) getUser(ctx context.Context, id string) (*store.User, error) {
	return store.One[store.User](ctx, s.Pool, "SELECT "+store.UserColumns+" FROM users u WHERE u.id = $1", id)
}

type NewUser struct {
	Name     string `json:"name"`
	Username string `json:"username"`
	Note     string `json:"note"`
}

// CreateUser records the user, creates it in ntfy, and returns the one-time password.
func (s *Service) CreateUser(ctx context.Context, actor store.Actor, in NewUser) (*store.User, string, error) {
	in.Name = strings.TrimSpace(in.Name)
	in.Username = strings.TrimSpace(in.Username)
	if in.Name == "" {
		return nil, "", badInput("name is required")
	}
	if in.Username == "" {
		base := slug(in.Name, 32)
		if base == "" {
			base = "user"
		}
		in.Username = base + "-" + secret.LowerToken(6)
	}
	if !usernameRe.MatchString(in.Username) || in.Username == PublisherAccount {
		return nil, "", badInput("ntfy username may only contain letters, digits and - _ . @ (64 at most)")
	}
	conn, err := s.Conn(ctx)
	if err != nil {
		return nil, "", err
	}
	if in.Username == conn.Settings.AdminUsername || in.Username == conn.Settings.PublisherUsername {
		return nil, "", badInput("that ntfy username is used by the manager itself")
	}

	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()

	u, err := store.One[store.User](ctx, s.Pool, `WITH u AS (
		INSERT INTO users (name, ntfy_username, note) VALUES ($1, $2, $3) RETURNING *)
		SELECT `+store.UserColumns+` FROM u`, in.Name, in.Username, in.Note)
	if store.IsUnique(err) {
		return nil, "", badInput("a user with ntfy username %q already exists", in.Username)
	}
	if err != nil {
		return nil, "", err
	}
	password, err := s.provisionUser(ctx, conn, u, true)
	if errors.Is(err, ntfy.ErrUserExists) {
		// Nothing was changed in ntfy, so the record can simply be withdrawn.
		_, _ = s.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", u.ID)
		store.Audit(ctx, s.Pool, actor, "user.create", "user", u.ID, u.NtfyUsername, store.ResultRejected,
			map[string]any{"reason": "username already exists in ntfy"})
		return nil, "", badInput("ntfy already has a user named %q that the manager does not manage; adopt it from the Reconcile page instead", in.Username)
	}
	if err != nil {
		s.noteUserError(ctx, u.ID, err)
		store.Audit(ctx, s.Pool, actor, "user.create", "user", u.ID, u.NtfyUsername, store.ResultPending, map[string]any{"error": err.Error()})
		return nil, "", &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "user.create", "user", u.ID, u.NtfyUsername, store.ResultOK, map[string]any{"name": u.Name})
	u, err = s.getUser(ctx, u.ID)
	return u, password, err
}

// provisionUser creates the user in ntfy with a fresh password and stores the manager's token for it.
// On a retry an existing ntfy user of that name is the one an earlier attempt created, so its
// password is replaced instead.
func (s *Service) provisionUser(ctx context.Context, conn *Conn, u *store.User, first bool) (string, error) {
	password := secret.Token(24)
	err := conn.Client.CreateUser(ctx, conn.Admin, u.NtfyUsername, password)
	if errors.Is(err, ntfy.ErrUserExists) && !first {
		err = conn.Client.SetPassword(ctx, conn.Admin, u.NtfyUsername, password)
	}
	if err != nil {
		return "", err
	}
	enc, err := s.mintMgmtToken(ctx, conn, u.NtfyUsername, password)
	if err != nil {
		return "", err
	}
	// On a retry nobody has seen this password, so the user is flagged for a reset.
	_, err = s.Pool.Exec(ctx, `UPDATE users SET status = 'active', mgmt_token = $2, needs_reset = $3,
		sync_attempts = 0, last_error = '', updated_at = now() WHERE id = $1`, u.ID, enc, !first)
	if err != nil {
		return "", err
	}
	return password, nil
}

func (s *Service) mintMgmtToken(ctx context.Context, conn *Conn, username, password string) ([]byte, error) {
	tok, err := conn.Client.CreateToken(ctx, ntfy.Auth{Username: username, Password: password}, mgmtLabel, noExpiry)
	if err != nil {
		return nil, fmt.Errorf("create the manager's token for %s: %w", username, err)
	}
	return s.Box.Seal([]byte(tok.Token))
}

func (s *Service) noteUserError(ctx context.Context, id string, err error) {
	_, _ = s.Pool.Exec(context.WithoutCancel(ctx),
		"UPDATE users SET sync_attempts = sync_attempts + 1, last_error = $2, updated_at = now() WHERE id = $1", id, err.Error())
}

// ResetPassword gives the user a new random password and returns it once.
func (s *Service) ResetPassword(ctx context.Context, actor store.Actor, id string) (string, error) {
	conn, err := s.Conn(ctx)
	if err != nil {
		return "", err
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	u, err := s.getUser(ctx, id)
	if err != nil {
		return "", err
	}
	if u.Status != "active" {
		return "", badInput("the user is %s; wait until it is active", strings.ReplaceAll(u.Status, "_", " "))
	}
	password := secret.Token(24)
	if err := conn.Client.SetPassword(ctx, conn.Admin, u.NtfyUsername, password); err != nil {
		store.Audit(ctx, s.Pool, actor, "user.reset_password", "user", u.ID, u.NtfyUsername, store.ResultError, map[string]any{"error": err.Error()})
		return "", err
	}
	// The new password is known right now, which is the only moment the manager can get its own token.
	var enc []byte
	if u.MgmtToken == nil {
		if enc, err = s.mintMgmtToken(ctx, conn, u.NtfyUsername, password); err != nil {
			enc = nil
		}
	}
	_, err = s.Pool.Exec(ctx, `UPDATE users SET needs_reset = false, mgmt_token = COALESCE($2, mgmt_token), updated_at = now() WHERE id = $1`, u.ID, enc)
	if err != nil {
		return "", err
	}
	store.Audit(ctx, s.Pool, actor, "user.reset_password", "user", u.ID, u.NtfyUsername, store.ResultOK, nil)
	return password, nil
}

func (s *Service) mgmtAuth(u *store.User) (ntfy.Auth, error) {
	if u.MgmtToken == nil {
		return ntfy.Auth{}, badInput("the manager has no token for this user yet; reset the user's password once to enable access tokens")
	}
	tok, err := s.Box.Open(u.MgmtToken)
	if err != nil {
		return ntfy.Auth{}, badInput("the manager's token for this user is unreadable; reset the user's password once to renew it")
	}
	return ntfy.Auth{Token: string(tok)}, nil
}

// dropMgmtToken forgets a manager token that ntfy no longer accepts.
func (s *Service) dropMgmtToken(ctx context.Context, id string) {
	_, _ = s.Pool.Exec(context.WithoutCancel(ctx), "UPDATE users SET mgmt_token = NULL, updated_at = now() WHERE id = $1", id)
}

// IssueToken creates an ntfy access token for the user and returns it once.
func (s *Service) IssueToken(ctx context.Context, actor store.Actor, userID, label string, expires *time.Time) (*store.UserToken, string, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		label = "issued by ntfy-manager"
	}
	if label == mgmtLabel {
		return nil, "", badInput("that label is reserved")
	}
	exp := noExpiry
	if expires != nil {
		if !expires.After(time.Now()) {
			return nil, "", badInput("the expiry must be in the future")
		}
		exp = *expires
	}
	conn, err := s.Conn(ctx)
	if err != nil {
		return nil, "", err
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	u, err := s.getUser(ctx, userID)
	if err != nil {
		return nil, "", err
	}
	if u.Status != "active" {
		return nil, "", badInput("the user is not active in ntfy yet")
	}
	auth, err := s.mgmtAuth(u)
	if err != nil {
		return nil, "", err
	}
	tok, err := conn.Client.CreateToken(ctx, auth, label, exp)
	if errors.Is(err, ntfy.ErrUnauthorized) {
		s.dropMgmtToken(ctx, u.ID)
		return nil, "", badInput("ntfy no longer accepts the manager's token for this user; reset the user's password once to renew it")
	}
	if err != nil {
		store.Audit(ctx, s.Pool, actor, "user.token.issue", "user", u.ID, u.NtfyUsername, store.ResultError, map[string]any{"error": err.Error()})
		return nil, "", err
	}
	row, err := store.One[store.UserToken](ctx, s.Pool, `INSERT INTO user_tokens (user_id, label, token_hash, hint, expires_at)
		VALUES ($1, $2, $3, $4, $5) RETURNING *`, u.ID, label, secret.HashKey(tok.Token), hint(tok.Token), expires)
	if err != nil {
		// Don't leave a live token nobody has a record of.
		_ = conn.Client.DeleteToken(context.WithoutCancel(ctx), auth, tok.Token)
		return nil, "", err
	}
	store.Audit(ctx, s.Pool, actor, "user.token.issue", "user", u.ID, u.NtfyUsername, store.ResultOK, map[string]any{"label": label, "hint": row.Hint})
	return row, tok.Token, nil
}

func hint(token string) string {
	if len(token) < 8 {
		return "…"
	}
	return "…" + token[len(token)-4:]
}

// UpdateToken changes the label and expiry of an issued token, in ntfy and in the record. The
// token itself stays the same, so devices using it are not affected.
func (s *Service) UpdateToken(ctx context.Context, actor store.Actor, userID, tokenID, label string, expires *time.Time) (*store.UserToken, error) {
	label = strings.TrimSpace(label)
	if label == "" {
		return nil, badInput("a label is required")
	}
	if label == mgmtLabel {
		return nil, badInput("that label is reserved")
	}
	exp := noExpiry
	if expires != nil {
		if !expires.After(time.Now()) {
			return nil, badInput("the expiry must be in the future")
		}
		exp = *expires
	}
	conn, err := s.Conn(ctx)
	if err != nil {
		return nil, err
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	u, err := s.getUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	row, err := store.One[store.UserToken](ctx, s.Pool, "SELECT * FROM user_tokens WHERE id = $1 AND user_id = $2", tokenID, userID)
	if err != nil {
		return nil, err
	}
	auth, err := s.mgmtAuth(u)
	if err != nil {
		return nil, err
	}
	acct, err := conn.Client.Account(ctx, auth)
	if errors.Is(err, ntfy.ErrUnauthorized) {
		s.dropMgmtToken(ctx, u.ID)
		return nil, badInput("ntfy no longer accepts the manager's token for this user; reset the user's password once to renew it")
	}
	if err != nil {
		return nil, err
	}
	found := false
	for _, t := range acct.Tokens {
		if secret.Equal(secret.HashKey(t.Token), row.TokenHash) {
			if err := conn.Client.UpdateToken(ctx, auth, t.Token, label, exp); err != nil {
				store.Audit(ctx, s.Pool, actor, "user.token.update", "user", u.ID, u.NtfyUsername, store.ResultError, map[string]any{"error": err.Error()})
				return nil, err
			}
			found = true
			break
		}
	}
	if !found {
		return nil, badInput("ntfy no longer has this token; revoke it here and issue a new one")
	}
	row, err = store.One[store.UserToken](ctx, s.Pool, "UPDATE user_tokens SET label = $2, expires_at = $3 WHERE id = $1 RETURNING *", row.ID, label, expires)
	if err != nil {
		return nil, err
	}
	store.Audit(ctx, s.Pool, actor, "user.token.update", "user", u.ID, u.NtfyUsername, store.ResultOK, map[string]any{"label": label, "hint": row.Hint})
	return row, nil
}

// RevokeToken deletes one issued token from ntfy and from the record.
func (s *Service) RevokeToken(ctx context.Context, actor store.Actor, userID, tokenID string) error {
	conn, err := s.Conn(ctx)
	if err != nil {
		return err
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	u, err := s.getUser(ctx, userID)
	if err != nil {
		return err
	}
	row, err := store.One[store.UserToken](ctx, s.Pool, "SELECT * FROM user_tokens WHERE id = $1 AND user_id = $2", tokenID, userID)
	if err != nil {
		return err
	}
	auth, err := s.mgmtAuth(u)
	if err != nil {
		return err
	}
	acct, err := conn.Client.Account(ctx, auth)
	if errors.Is(err, ntfy.ErrUnauthorized) {
		s.dropMgmtToken(ctx, u.ID)
		return badInput("ntfy no longer accepts the manager's token for this user; reset the user's password once to renew it")
	}
	if err != nil {
		return err
	}
	for _, t := range acct.Tokens {
		if secret.Equal(secret.HashKey(t.Token), row.TokenHash) {
			if err := conn.Client.DeleteToken(ctx, auth, t.Token); err != nil {
				store.Audit(ctx, s.Pool, actor, "user.token.revoke", "user", u.ID, u.NtfyUsername, store.ResultError, map[string]any{"error": err.Error()})
				return err
			}
			break
		}
	}
	// Reaching here means ntfy no longer has the token, whether it was just deleted or already gone.
	if _, err := s.Pool.Exec(ctx, "DELETE FROM user_tokens WHERE id = $1", row.ID); err != nil {
		return err
	}
	store.Audit(ctx, s.Pool, actor, "user.token.revoke", "user", u.ID, u.NtfyUsername, store.ResultOK, map[string]any{"label": row.Label, "hint": row.Hint})
	return nil
}

// DeleteUser removes the user from ntfy and then from the record. With keepInNtfy the ntfy
// account is left as it is and only the manager stops managing it.
func (s *Service) DeleteUser(ctx context.Context, actor store.Actor, id string, keepInNtfy bool) error {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	u, err := s.getUser(ctx, id)
	if err != nil {
		return err
	}
	if keepInNtfy {
		if _, err := s.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", id); err != nil {
			return err
		}
		store.Audit(ctx, s.Pool, actor, "user.release", "user", u.ID, u.NtfyUsername, store.ResultOK, nil)
		return nil
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE users SET status = 'pending_delete', updated_at = now() WHERE id = $1", id); err != nil {
		return err
	}
	conn, err := s.Conn(ctx)
	if err == nil {
		err = s.finishDeleteUser(ctx, conn, u)
	}
	if err != nil {
		s.noteUserError(ctx, id, err)
		store.Audit(ctx, s.Pool, actor, "user.delete", "user", u.ID, u.NtfyUsername, store.ResultPending, map[string]any{"error": err.Error()})
		return &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "user.delete", "user", u.ID, u.NtfyUsername, store.ResultOK, nil)
	return nil
}

func (s *Service) finishDeleteUser(ctx context.Context, conn *Conn, u *store.User) error {
	if err := conn.Client.DeleteUser(ctx, conn.Admin, u.NtfyUsername); err != nil {
		return err
	}
	_, err := s.Pool.Exec(ctx, "DELETE FROM users WHERE id = $1", u.ID)
	return err
}

func (s *Service) getGrant(ctx context.Context, userID, topicID string) (*store.Grant, error) {
	return store.One[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.user_id = $1 AND g.topic_id = $2", userID, topicID)
}

// Grant gives a user read access to a topic.
func (s *Service) Grant(ctx context.Context, actor store.Actor, userID, topicID string) (*store.Grant, error) {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	u, err := s.getUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	if u.Status == "pending_delete" {
		return nil, badInput("the user is being deleted")
	}
	t, err := store.One[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.id = $1", topicID)
	if err != nil {
		return nil, err
	}
	if t.Status == "deleting" {
		return nil, badInput("the topic is being deleted")
	}
	_, err = s.Pool.Exec(ctx, `INSERT INTO grants (user_id, topic_id) VALUES ($1, $2)
		ON CONFLICT (user_id, topic_id) DO UPDATE SET status = CASE WHEN grants.status = 'active' THEN 'active' ELSE 'pending_grant' END,
		updated_at = now()`, userID, topicID)
	if err != nil {
		return nil, err
	}
	g, err := s.getGrant(ctx, userID, topicID)
	if err != nil {
		return nil, err
	}
	conn, err := s.Conn(ctx)
	if err == nil {
		err = s.applyGrant(ctx, conn, g)
	}
	detail := map[string]any{"user": u.NtfyUsername, "topic": t.NtfyName}
	if err != nil {
		detail["error"] = err.Error()
		store.Audit(ctx, s.Pool, actor, "grant.create", "topic", t.ID, t.Name, store.ResultPending, detail)
		return nil, &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "grant.create", "topic", t.ID, t.Name, store.ResultOK, detail)
	return s.getGrant(ctx, userID, topicID)
}

// Revoke removes a user's read access. Deleting the grant in ntfy also ends open subscriptions.
func (s *Service) Revoke(ctx context.Context, actor store.Actor, userID, topicID string) error {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	g, err := s.getGrant(ctx, userID, topicID)
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE grants SET status = 'pending_revoke', updated_at = now() WHERE user_id = $1 AND topic_id = $2", userID, topicID); err != nil {
		return err
	}
	g.Status = "pending_revoke"
	conn, err := s.Conn(ctx)
	if err == nil {
		err = s.applyGrant(ctx, conn, g)
	}
	detail := map[string]any{"user": g.NtfyUsername, "topic": g.NtfyTopic}
	if err != nil {
		detail["error"] = err.Error()
		store.Audit(ctx, s.Pool, actor, "grant.revoke", "topic", g.TopicID, g.TopicName, store.ResultPending, detail)
		return &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "grant.revoke", "topic", g.TopicID, g.TopicName, store.ResultOK, detail)
	return nil
}

// applyGrant pushes one pending grant or revocation to ntfy and settles its row.
// Both ntfy calls are safe to repeat.
func (s *Service) applyGrant(ctx context.Context, conn *Conn, g *store.Grant) error {
	var err error
	switch g.Status {
	case "pending_grant":
		if g.UserStatus != "active" {
			err = fmt.Errorf("user %s is not active in ntfy yet", g.NtfyUsername)
			break
		}
		if err = conn.Client.SetAccess(ctx, conn.Admin, g.NtfyUsername, g.NtfyTopic, grantPerm(g)); err == nil {
			_, err = s.Pool.Exec(ctx, `UPDATE grants SET status = 'active', sync_attempts = 0, last_error = '', updated_at = now()
				WHERE user_id = $1 AND topic_id = $2 AND status = 'pending_grant'`, g.UserID, g.TopicID)
		}
	case "pending_revoke":
		// A user that was never created in ntfy has nothing to revoke.
		if g.UserStatus != "pending_create" {
			err = conn.Client.ResetAccess(ctx, conn.Admin, g.NtfyUsername, g.NtfyTopic)
		}
		if err == nil {
			_, err = s.Pool.Exec(ctx, "DELETE FROM grants WHERE user_id = $1 AND topic_id = $2 AND status = 'pending_revoke'", g.UserID, g.TopicID)
		}
	default:
		return nil
	}
	if err != nil {
		_, _ = s.Pool.Exec(context.WithoutCancel(ctx), `UPDATE grants SET sync_attempts = sync_attempts + 1, last_error = $3, updated_at = now()
			WHERE user_id = $1 AND topic_id = $2`, g.UserID, g.TopicID, err.Error())
	}
	return err
}

// grantPerm is the ntfy permission a read grant should have.
func grantPerm(g *store.Grant) string {
	if g.Writes() {
		return ntfy.PermRW
	}
	return ntfy.PermRead
}

// anonPerm is the ntfy permission people without a login should have on a topic; empty for none.
func anonPerm(publicRead bool, directWrite string) string {
	switch write := directWrite == "everyone"; {
	case publicRead && write:
		return ntfy.PermRW
	case publicRead:
		return ntfy.PermRead
	case write:
		return ntfy.PermWrite
	}
	return ""
}

// SetGrantWrite lets one user publish to a topic on ntfy itself, or takes that away again.
func (s *Service) SetGrantWrite(ctx context.Context, actor store.Actor, userID, topicID string, on bool) (*store.Grant, error) {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	g, err := s.getGrant(ctx, userID, topicID)
	if err != nil {
		return nil, err
	}
	if g.Status == "pending_revoke" {
		return nil, badInput("this access is being revoked")
	}
	if _, err := s.Pool.Exec(ctx, `UPDATE grants SET can_write = $3, status = 'pending_grant', updated_at = now()
		WHERE user_id = $1 AND topic_id = $2`, userID, topicID, on); err != nil {
		return nil, err
	}
	if g, err = s.getGrant(ctx, userID, topicID); err != nil {
		return nil, err
	}
	detail := map[string]any{"user": g.NtfyUsername, "topic": g.NtfyTopic, "direct_write": on}
	conn, err := s.Conn(ctx)
	if err == nil {
		err = s.applyGrant(ctx, conn, g)
	}
	if err != nil {
		detail["error"] = err.Error()
		store.Audit(ctx, s.Pool, actor, "grant.direct_write", "topic", g.TopicID, g.TopicName, store.ResultPending, detail)
		return nil, &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "grant.direct_write", "topic", g.TopicID, g.TopicName, store.ResultOK, detail)
	return s.getGrant(ctx, userID, topicID)
}

// SetDirectWrite chooses who may publish to a topic on ntfy itself, past the manager: "off",
// "users" (every user with access to the topic) or "everyone" (also people without a login).
func (s *Service) SetDirectWrite(ctx context.Context, actor store.Actor, id, mode string) error {
	if mode != "off" && mode != "users" && mode != "everyone" {
		return badInput("direct_write must be off, users or everyone")
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	tag, err := s.Pool.Exec(ctx, `UPDATE topics SET direct_write = $2, public_read_synced = false, updated_at = now()
		WHERE id = $1 AND status <> 'deleting'`, id, mode)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	// Every settled grant has to be sent to ntfy again with its new permission.
	if _, err := s.Pool.Exec(ctx, "UPDATE grants SET status = 'pending_grant', updated_at = now() WHERE topic_id = $1 AND status = 'active'", id); err != nil {
		return err
	}
	t, err := store.One[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.id = $1", id)
	if err != nil {
		return err
	}
	detail := map[string]any{"direct_write": mode, "ntfy_name": t.NtfyName}
	conn, err := s.Conn(ctx)
	if err == nil {
		err = s.applyPublicRead(ctx, conn, t)
	}
	if err == nil {
		var grants []store.Grant
		grants, err = store.Many[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.topic_id = $1 AND g.status = 'pending_grant'", id)
		for i := range grants {
			if e := s.applyGrant(ctx, conn, &grants[i]); e != nil && err == nil {
				err = e
			}
		}
	}
	if err != nil {
		detail["error"] = err.Error()
		store.Audit(ctx, s.Pool, actor, "topic.direct_write", "topic", t.ID, t.Name, store.ResultPending, detail)
		return &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "topic.direct_write", "topic", t.ID, t.Name, store.ResultOK, detail)
	return nil
}

// SetPublicRead opens a topic to subscribers without a login, or closes it again. Closing it
// refuses new anonymous connections; ntfy leaves anonymous streams that are already open
// running until they reconnect (it only closes streams of user accounts).
func (s *Service) SetPublicRead(ctx context.Context, actor store.Actor, id string, on bool) error {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	tag, err := s.Pool.Exec(ctx, `UPDATE topics SET public_read = $2, public_read_synced = false, updated_at = now()
		WHERE id = $1 AND status <> 'deleting'`, id, on)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return store.ErrNotFound
	}
	t, err := store.One[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.id = $1", id)
	if err != nil {
		return err
	}
	detail := map[string]any{"public_read": on, "ntfy_name": t.NtfyName}
	conn, err := s.Conn(ctx)
	if err == nil {
		err = s.applyPublicRead(ctx, conn, t)
	}
	if err != nil {
		detail["error"] = err.Error()
		store.Audit(ctx, s.Pool, actor, "topic.public_read", "topic", t.ID, t.Name, store.ResultPending, detail)
		return &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "topic.public_read", "topic", t.ID, t.Name, store.ResultOK, detail)
	return nil
}

// applyPublicRead makes ntfy's anonymous access to the topic match what is recorded.
func (s *Service) applyPublicRead(ctx context.Context, conn *Conn, t *store.Topic) error {
	var err error
	if perm := anonPerm(t.PublicRead, t.DirectWrite); perm != "" && t.Status != "deleting" {
		err = conn.Client.SetAccess(ctx, conn.Admin, ntfy.Everyone, t.NtfyName, perm)
	} else {
		err = conn.Client.ResetAccess(ctx, conn.Admin, ntfy.Everyone, t.NtfyName)
	}
	if err != nil {
		_, _ = s.Pool.Exec(context.WithoutCancel(ctx), "UPDATE topics SET public_read_error = $2 WHERE id = $1", t.ID, err.Error())
		return err
	}
	_, err = s.Pool.Exec(ctx, "UPDATE topics SET public_read_synced = true, public_read_error = '' WHERE id = $1 AND public_read = $2", t.ID, t.PublicRead)
	return err
}

// DeleteTopic revokes every read grant on the topic and then removes it.
func (s *Service) DeleteTopic(ctx context.Context, actor store.Actor, id string) error {
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()
	t, err := store.One[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.id = $1", id)
	if err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE topics SET status = 'deleting', updated_at = now() WHERE id = $1", id); err != nil {
		return err
	}
	if _, err := s.Pool.Exec(ctx, "UPDATE grants SET status = 'pending_revoke', updated_at = now() WHERE topic_id = $1", id); err != nil {
		return err
	}
	err = s.finishDeleteTopic(ctx, id)
	if err != nil {
		store.Audit(ctx, s.Pool, actor, "topic.delete", "topic", t.ID, t.Name, store.ResultPending, map[string]any{"ntfy_name": t.NtfyName, "error": err.Error()})
		return &PendingError{Err: err}
	}
	store.Audit(ctx, s.Pool, actor, "topic.delete", "topic", t.ID, t.Name, store.ResultOK, map[string]any{"ntfy_name": t.NtfyName})
	return nil
}

// finishDeleteTopic applies the topic's outstanding revocations and deletes it once none remain.
func (s *Service) finishDeleteTopic(ctx context.Context, id string) error {
	t, err := store.One[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.id = $1", id)
	if err != nil {
		return err
	}
	if t.PublicRead || t.DirectWrite == "everyone" || !t.PublicReadSynced {
		conn, err := s.Conn(ctx)
		if err != nil {
			return err
		}
		if err := conn.Client.ResetAccess(ctx, conn.Admin, ntfy.Everyone, t.NtfyName); err != nil {
			return err
		}
		if _, err := s.Pool.Exec(ctx, "UPDATE topics SET public_read = false, direct_write = 'off', public_read_synced = true, public_read_error = '' WHERE id = $1", id); err != nil {
			return err
		}
	}
	grants, err := store.Many[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.topic_id = $1", id)
	if err != nil {
		return err
	}
	if len(grants) > 0 {
		conn, err := s.Conn(ctx)
		if err != nil {
			return err
		}
		var firstErr error
		for i := range grants {
			if err := s.applyGrant(ctx, conn, &grants[i]); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		if firstErr != nil {
			return firstErr
		}
	}
	_, err = s.Pool.Exec(ctx, "DELETE FROM topics WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM grants WHERE topic_id = $1)", id)
	return err
}
