package manager

import (
	"context"
	"log"
	"time"

	"ntfy-manager/internal/store"
)

// Run retries pending changes, reconciles on schedule and prunes old data until ctx ends.
func (s *Service) Run(ctx context.Context) {
	retry := time.NewTicker(30 * time.Second)
	defer retry.Stop()
	minute := time.NewTicker(time.Minute)
	defer minute.Stop()
	var lastPrune time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
			s.RunPending(ctx)
		case <-s.kick:
			s.RunPending(ctx)
		case <-minute.C:
			s.maybeReconcile(ctx)
			if time.Since(lastPrune) > time.Hour {
				lastPrune = time.Now()
				s.prune(ctx)
			}
		}
	}
}

// RunPending applies every change that is recorded but not yet confirmed by ntfy.
func (s *Service) RunPending(ctx context.Context) {
	var pending int
	err := s.Pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM users WHERE status <> 'active')
		+ (SELECT count(*) FROM grants WHERE status <> 'active')
		+ (SELECT count(*) FROM topics WHERE status = 'deleting' OR NOT public_read_synced)`).Scan(&pending)
	if err != nil || pending == 0 {
		return
	}
	conn, err := s.Conn(ctx)
	if err != nil {
		return
	}
	s.ntfyMu.Lock()
	defer s.ntfyMu.Unlock()

	users, err := store.Many[store.User](ctx, s.Pool, "SELECT "+store.UserColumns+" FROM users u WHERE u.status = 'pending_create' ORDER BY u.created_at")
	if err != nil {
		log.Printf("worker: %v", err)
		return
	}
	for i := range users {
		u := &users[i]
		if _, err := s.provisionUser(ctx, conn, u, false); err != nil {
			s.noteUserError(ctx, u.ID, err)
			continue
		}
		store.Audit(ctx, s.Pool, store.System, "user.create", "user", u.ID, u.NtfyUsername, store.ResultOK,
			map[string]any{"retry": true, "note": "password must be reset before use"})
	}

	grants, err := store.Many[store.Grant](ctx, s.Pool, store.GrantSelect+" WHERE g.status <> 'active' AND u.status <> 'pending_delete' ORDER BY g.updated_at")
	if err != nil {
		log.Printf("worker: %v", err)
		return
	}
	for i := range grants {
		g := &grants[i]
		action := "grant.create"
		if g.Status == "pending_revoke" {
			action = "grant.revoke"
		}
		if err := s.applyGrant(ctx, conn, g); err == nil {
			store.Audit(ctx, s.Pool, store.System, action, "topic", g.TopicID, g.TopicName, store.ResultOK,
				map[string]any{"retry": true, "user": g.NtfyUsername, "topic": g.NtfyTopic})
		}
	}

	users, err = store.Many[store.User](ctx, s.Pool, "SELECT "+store.UserColumns+" FROM users u WHERE u.status = 'pending_delete'")
	if err != nil {
		log.Printf("worker: %v", err)
		return
	}
	for i := range users {
		u := &users[i]
		if err := s.finishDeleteUser(ctx, conn, u); err != nil {
			s.noteUserError(ctx, u.ID, err)
			continue
		}
		store.Audit(ctx, s.Pool, store.System, "user.delete", "user", u.ID, u.NtfyUsername, store.ResultOK, map[string]any{"retry": true})
	}

	unsynced, err := store.Many[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE NOT t.public_read_synced AND t.status <> 'deleting'")
	if err != nil {
		log.Printf("worker: %v", err)
		return
	}
	for i := range unsynced {
		t := &unsynced[i]
		if err := s.applyPublicRead(ctx, conn, t); err == nil {
			store.Audit(ctx, s.Pool, store.System, "topic.public_read", "topic", t.ID, t.Name, store.ResultOK,
				map[string]any{"retry": true, "public_read": t.PublicRead, "ntfy_name": t.NtfyName})
		}
	}

	topics, err := store.Many[store.Topic](ctx, s.Pool, "SELECT "+store.TopicColumns+" FROM topics t WHERE t.status = 'deleting'")
	if err != nil {
		log.Printf("worker: %v", err)
		return
	}
	for _, t := range topics {
		if err := s.finishDeleteTopic(ctx, t.ID); err == nil {
			store.Audit(ctx, s.Pool, store.System, "topic.delete", "topic", t.ID, t.Name, store.ResultOK, map[string]any{"retry": true, "ntfy_name": t.NtfyName})
		}
	}
}

func (s *Service) maybeReconcile(ctx context.Context) {
	g, err := s.General(ctx)
	if err != nil || g.ReconcileIntervalMinutes <= 0 {
		return
	}
	if _, err := s.Conn(ctx); err != nil {
		return
	}
	var last *time.Time
	if err := s.Pool.QueryRow(ctx, "SELECT max(started_at) FROM reconcile_runs").Scan(&last); err != nil {
		return
	}
	if last != nil && time.Since(*last) < time.Duration(g.ReconcileIntervalMinutes)*time.Minute {
		return
	}
	if _, err := s.Reconcile(ctx, "schedule"); err != nil {
		log.Printf("reconcile: %v", err)
	}
}

// prune removes expired sessions, old reconcile runs, and audit entries past the retention period.
func (s *Service) prune(ctx context.Context) {
	_, _ = s.Pool.Exec(ctx, "DELETE FROM sessions WHERE expires_at < now()")
	_, _ = s.Pool.Exec(ctx, "DELETE FROM reconcile_runs WHERE id NOT IN (SELECT id FROM reconcile_runs ORDER BY id DESC LIMIT 200)")
	g, err := s.General(ctx)
	if err != nil || g.AuditRetentionDays <= 0 {
		return
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return
	}
	defer tx.Rollback(ctx)
	// The append-only trigger lets deletes through only inside a transaction that sets this flag.
	if _, err := tx.Exec(ctx, "SET LOCAL ntfymgr.audit_prune = 'on'"); err != nil {
		return
	}
	if _, err := tx.Exec(ctx, "DELETE FROM audit_log WHERE ts < now() - make_interval(days => $1)", g.AuditRetentionDays); err != nil {
		log.Printf("audit retention: %v", err)
		return
	}
	_ = tx.Commit(ctx)
}
