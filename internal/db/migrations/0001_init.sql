CREATE TABLE admins (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    username      text NOT NULL UNIQUE,
    password_hash text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz
);

CREATE TABLE sessions (
    token_hash bytea PRIMARY KEY,
    admin_id   uuid NOT NULL REFERENCES admins (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    ip         text NOT NULL DEFAULT ''
);

-- value holds plain settings; secret holds an APP_SECRET-encrypted JSON blob.
CREATE TABLE settings (
    key        text PRIMARY KEY,
    value      jsonb NOT NULL DEFAULT '{}'::jsonb,
    secret     bytea,
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE users (
    id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text NOT NULL,
    ntfy_username text NOT NULL UNIQUE,
    note          text NOT NULL DEFAULT '',
    origin        text NOT NULL DEFAULT 'managed' CHECK (origin IN ('managed', 'adopted')),
    status        text NOT NULL DEFAULT 'pending_create'
                  CHECK (status IN ('pending_create', 'active', 'pending_delete')),
    -- true when the user exists in ntfy but nobody has seen its current password
    needs_reset   boolean NOT NULL DEFAULT false,
    -- encrypted ntfy access token the manager uses to act as this user
    mgmt_token    bytea,
    sync_attempts integer NOT NULL DEFAULT 0,
    last_error    text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE user_tokens (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    label      text NOT NULL,
    token_hash bytea NOT NULL,
    hint       text NOT NULL,
    expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX user_tokens_user_idx ON user_tokens (user_id);

CREATE TABLE topics (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name            text NOT NULL,
    ntfy_name       text NOT NULL UNIQUE,
    description     text NOT NULL DEFAULT '',
    owner           text NOT NULL DEFAULT '',
    origin          text NOT NULL DEFAULT 'generated' CHECK (origin IN ('generated', 'imported')),
    status          text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'deleting')),
    -- use the display name as the notification title when the publisher sends none
    default_title   boolean NOT NULL DEFAULT true,
    -- how the sender is shown to subscribers; NULL inherits from the next level up
    sender          jsonb,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE grants (
    user_id       uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    topic_id      uuid NOT NULL REFERENCES topics (id) ON DELETE CASCADE,
    status        text NOT NULL DEFAULT 'pending_grant'
                  CHECK (status IN ('pending_grant', 'active', 'pending_revoke')),
    sync_attempts integer NOT NULL DEFAULT 0,
    last_error    text NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (user_id, topic_id)
);
CREATE INDEX grants_topic_idx ON grants (topic_id);

CREATE TABLE publishers (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name            text NOT NULL UNIQUE,
    description     text NOT NULL DEFAULT '',
    key_id          text NOT NULL UNIQUE,
    key_hash        bytea NOT NULL,
    status          text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    all_topics      boolean NOT NULL DEFAULT false,
    expires_at      timestamptz,
    -- how the sender is shown to subscribers; NULL inherits from the next level up
    sender          jsonb,
    last_used_at    timestamptz,
    last_used_ip    text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE publish_permissions (
    publisher_id    uuid NOT NULL REFERENCES publishers (id) ON DELETE CASCADE,
    topic_id        uuid NOT NULL REFERENCES topics (id) ON DELETE CASCADE,
    -- how the sender is shown to subscribers; NULL inherits from the next level up
    sender          jsonb,
    created_at      timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (publisher_id, topic_id)
);
CREATE INDEX publish_permissions_topic_idx ON publish_permissions (topic_id);

CREATE TABLE rules (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name         text NOT NULL,
    type         text NOT NULL,
    config       jsonb NOT NULL DEFAULT '{}'::jsonb,
    topic_id     uuid REFERENCES topics (id) ON DELETE CASCADE,
    publisher_id uuid REFERENCES publishers (id) ON DELETE CASCADE,
    enabled      boolean NOT NULL DEFAULT true,
    position     integer NOT NULL DEFAULT 100,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE audit_log (
    id          bigserial PRIMARY KEY,
    ts          timestamptz NOT NULL DEFAULT now(),
    actor_type  text NOT NULL,              -- admin | publisher | system | anonymous
    actor_id    text NOT NULL DEFAULT '',
    actor_name  text NOT NULL DEFAULT '',
    action      text NOT NULL,              -- e.g. publish, user.create, grant.revoke
    target_type text NOT NULL DEFAULT '',
    target_id   text NOT NULL DEFAULT '',
    target_name text NOT NULL DEFAULT '',
    result      text NOT NULL,              -- ok | pending | rejected | error
    ip          text NOT NULL DEFAULT '',
    detail      jsonb NOT NULL DEFAULT '{}'::jsonb
);
CREATE INDEX audit_log_ts_idx ON audit_log (ts DESC);
CREATE INDEX audit_log_publish_actor_idx ON audit_log (actor_id, ts) WHERE action = 'publish';
CREATE INDEX audit_log_publish_target_idx ON audit_log (target_id, ts) WHERE action = 'publish';

-- The audit log is append-only. Rows cannot be changed, and can only be removed
-- by the retention job, which sets ntfymgr.audit_prune for its own transaction.
CREATE FUNCTION audit_log_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('ntfymgr.audit_prune', true) = 'on' THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'audit_log is append-only';
END;
$$;
CREATE TRIGGER audit_log_append_only BEFORE UPDATE OR DELETE ON audit_log
    FOR EACH ROW EXECUTE FUNCTION audit_log_guard();

CREATE TABLE reconcile_runs (
    id          bigserial PRIMARY KEY,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    trigger     text NOT NULL,              -- schedule | manual
    mode        text NOT NULL,              -- repair | report
    ok          boolean NOT NULL DEFAULT false,
    error       text NOT NULL DEFAULT '',
    repaired    integer NOT NULL DEFAULT 0,
    reported    integer NOT NULL DEFAULT 0,
    findings    jsonb NOT NULL DEFAULT '[]'::jsonb
);
