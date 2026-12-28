package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ntfy-manager/internal/ntfy"
	"ntfy-manager/internal/store"
)

// Finding is one difference between PostgreSQL and ntfy, or one risky ntfy setting.
type Finding struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"` // info | warning | critical
	Subject  string `json:"subject"`
	Detail   string `json:"detail"`
	Repaired bool   `json:"repaired"`
}

type ReconcileRun struct {
	ID         int64           `db:"id" json:"id"`
	StartedAt  time.Time       `db:"started_at" json:"started_at"`
	FinishedAt *time.Time      `db:"finished_at" json:"finished_at"`
	Trigger    string          `db:"trigger" json:"trigger"`
	Mode       string          `db:"mode" json:"mode"`
	OK         bool            `db:"ok" json:"ok"`
	Error      string          `db:"error" json:"error"`
	Repaired   int             `db:"repaired" json:"repaired"`
	Reported   int             `db:"reported" json:"reported"`
	Findings   json.RawMessage `db:"findings" json:"findings"`
}

// UnmanagedUser is an ntfy user the manager does not manage.
type UnmanagedUser struct {
	Username string       `json:"username"`
	Role     string       `json:"role"`
	Grants   []ntfy.Grant `json:"grants"`
}

// Reconcile compares PostgreSQL with ntfy. In repair mode it fixes what the manager owns;
// anything it does not recognise is only reported.
func (s *Service) Reconcile(ctx context.Context, trigger string) (*ReconcileRun, error) {
	general, err := s.General(ctx)
	if err != nil {
		return nil, err
	}
	conn, err := s.Conn(ctx)
	if err != nil {
		return nil, err
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()

	var runID int64
	if err := s.Pool.QueryRow(ctx, "INSERT INTO reconcile_runs (trigger, mode) VALUES ($1, $2) RETURNING id", trigger, general.ReconcileMode).Scan(&runID); err != nil {
		return nil, err
	}
	findings, runErr := s.reconcile(ctx, conn, general.ReconcileMode == "repair")
	repaired, reported := 0, 0
	for _, f := range findings {
		if f.Repaired {
			repaired++
		} else {
			reported++
		}
	}
	if findings == nil {
		findings = []Finding{}
	}
	fj, _ := json.Marshal(findings)
	errText := ""
	if runErr != nil {
		errText = runErr.Error()
	}
	fctx := context.WithoutCancel(ctx)
	if _, err := s.Pool.Exec(fctx, `UPDATE reconcile_runs SET finished_at = now(), ok = $2, error = $3, repaired = $4, reported = $5, findings = $6 WHERE id = $1`,
		runID, runErr == nil, errText, repaired, reported, fj); err != nil {
		return nil, err
	}
	if repaired > 0 {
		s.Kick()
	}
	return store.One[ReconcileRun](fctx, s.Pool, "SELECT * FROM reconcile_runs WHERE id = $1", runID)
}

func (s *Service) reconcile(ctx context.Context, conn *Conn, repair bool) ([]Finding, error) {
	ntfyUsers, err := conn.Client.ListUsers(ctx, conn.Admin)
	if err != nil {
		return nil, err
	}
	byName := map[string]ntfy.User{}
	for _, u := range ntfyUsers {
		byName[u.Username] = u
	}
	var out []Finding
	add := func(kind, severity, subject, detail string, repaired bool) {
		out = append(out, Finding{Kind: kind, Severity: severity, Subject: subject, Detail: detail, Repaired: repaired})
		if repaired {
			store.Audit(ctx, s.Pool, store.System, "reconcile.repair", "ntfy", "", subject, store.ResultOK, map[string]any{"kind": kind, "detail": detail})
		}
	}
	// fix runs a repair when allowed and reports whether it happened.
	fix := func(kind, subject, detail string, do func() error) {
		if !repair {
			add(kind, "warning", subject, detail+" (not repaired: report-only mode)", false)
			return
		}
		if err := do(); err != nil {
			add(kind, "warning", subject, detail+" (repair failed: "+err.Error()+")", false)
			return
		}
		add(kind, "info", subject, detail, true)
	}

	// Server-wide settings the design depends on.
	if anon, ok := byName[ntfy.Everyone]; ok {
		if anon.DefaultAccess != ntfy.PermDeny {
			add("default_access", "critical", "ntfy server", fmt.Sprintf(
				"default access is %q, so topics can be used without the manager. Set auth-default-access: deny-all in ntfy's config.", anon.DefaultAccess), false)
		}
		// Topics the manager itself opened to everyone. Ones still waiting for ntfy belong to the worker.
		public, err := s.publicTopics(ctx)
		if err != nil {
			return out, err
		}
		seen := map[string]bool{}
		for _, g := range anon.Grants {
			want, known := public[g.Topic]
			seen[g.Topic] = true
			switch {
			case known && want == "":
			case known && g.Permission == want:
			case known:
				topic := g.Topic
				fix("public_topic", "topic "+topic, fmt.Sprintf("anonymous access to this topic was %s instead of %s", g.Permission, want), func() error {
					return conn.Client.SetAccess(ctx, conn.Admin, ntfy.Everyone, topic, want)
				})
			case g.Permission == ntfy.PermDeny:
			default:
				add("anonymous_grant", "warning", "topic "+g.Topic, fmt.Sprintf("anonymous visitors have %s access", g.Permission), false)
			}
		}
		for topic, want := range public {
			if want != "" && !seen[topic] {
				topic, want := topic, want
				fix("public_topic", "topic "+topic, "the topic is open to people without a login but that access was missing in ntfy", func() error {
					return conn.Client.SetAccess(ctx, conn.Admin, ntfy.Everyone, topic, want)
				})
			}
		}
	}

	// The manager's own publishing account.
	pubName := conn.Settings.PublisherUsername
	if pub, ok := byName[pubName]; !ok {
		add("publisher_account", "critical", pubName, "the publishing account does not exist in ntfy; save the ntfy connection again in Settings", false)
	} else {
		if pub.Role != "user" {
			add("publisher_account", "critical", pubName, "the publishing account has role "+pub.Role+"; it should be a plain user", false)
		}
		if !hasGrant(ntfyUsers, pubName, ntfy.Everyone, ntfy.PermWrite) {
			fix("publisher_account", pubName, `the publishing account lacked its write-only grant on "*"`, func() error {
				return conn.Client.SetAccess(ctx, conn.Admin, pubName, ntfy.Everyone, ntfy.PermWrite)
			})
		}
		for _, g := range pub.Grants {
			if g.Permission == ntfy.PermRead || g.Permission == ntfy.PermRW {
				add("publisher_account", "warning", pubName, fmt.Sprintf("the publishing account can read topic %q; it should be write-only", g.Topic), false)
			}
		}
	}

	dbUsers, err := store.Many[store.User](ctx, s.Pool, "SELECT "+store.UserColumns+" FROM users u")
	if err != nil {
		return out, err
	}
	grants, err := store.Many[store.Grant](ctx, s.Pool, store.GrantSelect)
	if err != nil {
		return out, err
	}
	// Every topic a user has any grant row for, and whether that row is settled.
	type key struct{ user, topic string }
	grantStatus := map[key]string{}
	grantWant := map[key]string{}
	for i := range grants {
		g := &grants[i]
		grantStatus[key{g.NtfyUsername, g.NtfyTopic}] = g.Status
		grantWant[key{g.NtfyUsername, g.NtfyTopic}] = grantPerm(g)
	}

	managed := map[string]bool{}
	for i := range dbUsers {
		u := &dbUsers[i]
		managed[u.NtfyUsername] = true
		if u.Status != "active" {
			continue // the retry worker owns pending users
		}
		nu, ok := byName[u.NtfyUsername]
		if !ok {
			fix("missing_user", u.NtfyUsername, "the user is recorded as active but missing in ntfy; it is queued to be recreated and needs a password reset", func() error {
				return s.requeueUser(ctx, u.ID)
			})
			continue
		}
		if nu.Role != "user" {
			add("user_role", "critical", u.NtfyUsername, "a managed subscriber has ntfy role "+nu.Role+" and can bypass every restriction", false)
			continue
		}
		have := map[string]string{}
		for _, g := range nu.Grants {
			have[g.Topic] = g.Permission
		}
		for k, status := range grantStatus {
			if k.user != u.NtfyUsername || status != "active" {
				continue
			}
			topic, want := k.topic, grantWant[k]
			if perm, ok := have[topic]; !ok {
				fix("missing_grant", u.NtfyUsername, fmt.Sprintf("access to %q was missing in ntfy", topic), func() error {
					return conn.Client.SetAccess(ctx, conn.Admin, u.NtfyUsername, topic, want)
				})
			} else if perm != want {
				fix("wrong_permission", u.NtfyUsername, fmt.Sprintf("permission on %q was %s instead of %s", topic, perm, want), func() error {
					return conn.Client.SetAccess(ctx, conn.Admin, u.NtfyUsername, topic, want)
				})
			}
		}
		for topic, perm := range have {
			if _, known := grantStatus[key{u.NtfyUsername, topic}]; known {
				continue // active ones were checked above; pending ones belong to the worker
			}
			if perm == ntfy.PermDeny {
				continue // an explicit deny grants nothing
			}
			topic, perm := topic, perm
			fix("extra_grant", u.NtfyUsername, fmt.Sprintf("ntfy had %s access to %q that the manager never granted", perm, topic), func() error {
				return conn.Client.ResetAccess(ctx, conn.Admin, u.NtfyUsername, topic)
			})
		}
	}

	for _, nu := range ntfyUsers {
		if nu.Username == ntfy.Everyone || managed[nu.Username] || nu.Username == pubName || nu.Username == conn.Settings.AdminUsername {
			continue
		}
		if nu.Role == "admin" {
			add("other_admin", "info", nu.Username, "another ntfy admin account exists; admins can read and write every topic", false)
			continue
		}
		var parts []string
		for _, g := range nu.Grants {
			parts = append(parts, g.Topic+" ("+g.Permission+")")
		}
		detail := "an ntfy user the manager does not manage, with no grants"
		if len(parts) > 0 {
			detail = "an ntfy user the manager does not manage, with access to: " + strings.Join(parts, ", ")
		}
		add("unmanaged_user", "info", nu.Username, detail, false)
	}
	return out, nil
}

// requeueUser sends a user that vanished from ntfy back through creation. Its old tokens died with it.
// publicTopics returns, by ntfy name, the permission people without a login should have on each
// topic the manager opened to them. The permission is empty while a change is still waiting
// for ntfy, which the retry worker owns.
func (s *Service) publicTopics(ctx context.Context) (map[string]string, error) {
	rows, err := s.Pool.Query(ctx, `SELECT ntfy_name, public_read, direct_write, public_read_synced AND status <> 'deleting'
		FROM topics WHERE public_read OR direct_write = 'everyone' OR NOT public_read_synced`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var name, direct string
		var read, settled bool
		if err := rows.Scan(&name, &read, &direct, &settled); err != nil {
			return nil, err
		}
		out[name] = ""
		if settled {
			out[name] = anonPerm(read, direct)
		}
	}
	return out, rows.Err()
}

func (s *Service) requeueUser(ctx context.Context, id string) error {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `UPDATE users SET status = 'pending_create', sync_attempts = 1, mgmt_token = NULL, needs_reset = true,
		last_error = 'missing in ntfy; being recreated', updated_at = now() WHERE id = $1`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM user_tokens WHERE user_id = $1", id); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE grants SET status = 'pending_grant', updated_at = now() WHERE user_id = $1 AND status = 'active'", id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Unmanaged lists ntfy users that can be adopted.
func (s *Service) Unmanaged(ctx context.Context) ([]UnmanagedUser, error) {
	conn, err := s.Conn(ctx)
	if err != nil {
		return nil, err
	}
	ntfyUsers, err := conn.Client.ListUsers(ctx, conn.Admin)
	if err != nil {
		return nil, err
	}
	names, err := store.Many[struct {
		N string `db:"ntfy_username"`
	}](ctx, s.Pool, "SELECT ntfy_username FROM users")
	if err != nil {
		return nil, err
	}
	managed := map[string]bool{}
	for _, n := range names {
		managed[n.N] = true
	}
	out := []UnmanagedUser{}
	for _, u := range ntfyUsers {
		if u.Username == ntfy.Everyone || managed[u.Username] || u.Role != "user" ||
			u.Username == conn.Settings.PublisherUsername || u.Username == conn.Settings.AdminUsername {
			continue
		}
		g := u.Grants
		if g == nil {
			g = []ntfy.Grant{}
		}
		out = append(out, UnmanagedUser{Username: u.Username, Role: u.Role, Grants: g})
	}
	return out, nil
}

// Adopt brings an existing ntfy user under management. Its readable topics are imported under
// their current names and narrowed to read-only; write access and wildcard grants are removed,
// because publishing goes through the manager.
func (s *Service) Adopt(ctx context.Context, actor store.Actor, username, name string) (*store.User, []string, error) {
	conn, err := s.Conn(ctx)
	if err != nil {
		return nil, nil, err
	}
	candidates, err := s.Unmanaged(ctx)
	if err != nil {
		return nil, nil, err
	}
	var target *UnmanagedUser
	for i := range candidates {
		if candidates[i].Username == username {
			target = &candidates[i]
		}
	}
	if target == nil {
		return nil, nil, badInput("%q is not an unmanaged ntfy user", username)
	}
	if strings.TrimSpace(name) == "" {
		name = username
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()

	var userID string
	err = s.Pool.QueryRow(ctx, `INSERT INTO users (name, ntfy_username, origin, status, needs_reset)
		VALUES ($1, $2, 'adopted', 'active', false) RETURNING id`, strings.TrimSpace(name), username).Scan(&userID)
	if err != nil {
		return nil, nil, err
	}
	var notes []string
	for _, g := range target.Grants {
		readable := g.Permission == ntfy.PermRead || g.Permission == ntfy.PermRW
		if !readable || !ValidTopicName(g.Topic) {
			if g.Permission != ntfy.PermDeny {
				if err := conn.Client.ResetAccess(ctx, conn.Admin, username, g.Topic); err != nil {
					notes = append(notes, fmt.Sprintf("could not remove %s access to %q: %v (the next reconcile will retry)", g.Permission, g.Topic, err))
					continue
				}
				notes = append(notes, fmt.Sprintf("removed %s access to %q", g.Permission, g.Topic))
			}
			continue
		}
		var topicID string
		err := s.Pool.QueryRow(ctx, `INSERT INTO topics (name, ntfy_name, origin, owner) VALUES ($1, $1, 'imported', $2)
			ON CONFLICT (ntfy_name) DO UPDATE SET updated_at = now() RETURNING id`, g.Topic, actor.Name).Scan(&topicID)
		if err != nil {
			return nil, notes, err
		}
		status := "active"
		if g.Permission == ntfy.PermRW {
			if err := conn.Client.SetAccess(ctx, conn.Admin, username, g.Topic, ntfy.PermRead); err != nil {
				status = "pending_grant"
				notes = append(notes, fmt.Sprintf("could not narrow %q to read-only yet: %v (it will be retried)", g.Topic, err))
			} else {
				notes = append(notes, fmt.Sprintf("narrowed %q from read-write to read-only", g.Topic))
			}
		}
		if _, err := s.Pool.Exec(ctx, "INSERT INTO grants (user_id, topic_id, status) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", userID, topicID, status); err != nil {
			return nil, notes, err
		}
		notes = append(notes, fmt.Sprintf("imported topic %q with read access", g.Topic))
	}
	if notes == nil {
		notes = []string{}
	}
	store.Audit(ctx, s.Pool, actor, "user.adopt", "user", userID, username, store.ResultOK, map[string]any{"changes": notes})
	u, err := s.getUser(ctx, userID)
	return u, notes, err
}
