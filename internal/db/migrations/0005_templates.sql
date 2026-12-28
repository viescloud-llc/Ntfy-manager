-- Message templates: a publisher sends a few values and the manager builds the notification.
-- A template is shared by every topic (topic_id NULL) or belongs to one topic.
CREATE TABLE templates (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    -- the name publishers put in ?template=
    name        text NOT NULL,
    description text NOT NULL DEFAULT '',
    topic_id    uuid REFERENCES topics (id) ON DELETE CASCADE,
    -- simple: {{name}} placeholders only; advanced: Go template syntax, as ntfy uses
    syntax      text NOT NULL DEFAULT 'simple' CHECK (syntax IN ('simple', 'advanced')),
    title       text NOT NULL DEFAULT '',
    message     text NOT NULL DEFAULT '',
    priority    text NOT NULL DEFAULT '',
    tags        text NOT NULL DEFAULT '',
    click       text NOT NULL DEFAULT '',
    icon        text NOT NULL DEFAULT '',
    attach      text NOT NULL DEFAULT '',
    actions     text NOT NULL DEFAULT '',
    markdown    boolean NOT NULL DEFAULT false,
    -- [{"name": "...", "required": true, "default": "...", "description": "..."}]
    variables   jsonb NOT NULL DEFAULT '[]'::jsonb,
    -- example input, for the preview in the UI
    sample      jsonb NOT NULL DEFAULT '{}'::jsonb,
    enabled     boolean NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX templates_shared_name_idx ON templates (lower(name)) WHERE topic_id IS NULL;
CREATE UNIQUE INDEX templates_topic_name_idx ON templates (topic_id, lower(name)) WHERE topic_id IS NOT NULL;

ALTER TABLE topics
    -- used when a publisher names no template
    ADD COLUMN default_template_id uuid REFERENCES templates (id) ON DELETE SET NULL,
    -- refuse messages that do not go through one of the manager's templates
    ADD COLUMN require_template    boolean NOT NULL DEFAULT false;
