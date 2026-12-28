-- Direct publishing to ntfy, bypassing the manager, for cases that need it.
-- grants.can_write:     this user may publish to this topic on ntfy itself (read-write in ntfy).
-- topics.direct_write:  'off'      nobody extra;
--                       'users'    every user with access to the topic may publish on ntfy;
--                       'everyone' anyone, with or without a login, may publish on ntfy.
ALTER TABLE grants ADD COLUMN can_write boolean NOT NULL DEFAULT false;
ALTER TABLE topics ADD COLUMN direct_write text NOT NULL DEFAULT 'off' CHECK (direct_write IN ('off', 'users', 'everyone'));
