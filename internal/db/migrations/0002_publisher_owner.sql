-- A publisher key can belong to a user. An owned key may publish to the topics its owner can
-- read ('inherit') or only to the topics listed for it ('explicit').
ALTER TABLE publishers
    ADD COLUMN owner_user_id uuid REFERENCES users (id) ON DELETE CASCADE,
    ADD COLUMN topic_access  text NOT NULL DEFAULT 'explicit' CHECK (topic_access IN ('inherit', 'explicit')),
    ADD CONSTRAINT publishers_inherit_needs_owner CHECK (topic_access = 'explicit' OR owner_user_id IS NOT NULL);
CREATE INDEX publishers_owner_idx ON publishers (owner_user_id) WHERE owner_user_id IS NOT NULL;
