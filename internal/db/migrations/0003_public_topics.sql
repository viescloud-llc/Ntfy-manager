-- A topic can be opened to people without a login.
-- public_read:  anyone may subscribe on ntfy without credentials (an "everyone" grant in ntfy).
--               public_read_synced is false while ntfy has not confirmed the wanted state yet.
-- public_write: anyone may publish through the manager without an API key; rules still apply.
ALTER TABLE topics
    ADD COLUMN public_read        boolean NOT NULL DEFAULT false,
    ADD COLUMN public_read_synced boolean NOT NULL DEFAULT true,
    ADD COLUMN public_read_error  text    NOT NULL DEFAULT '',
    ADD COLUMN public_write       boolean NOT NULL DEFAULT false;
