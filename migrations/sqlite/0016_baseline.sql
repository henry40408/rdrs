-- The whole schema of version 16, for an empty database. The statements repeat what
-- sixteen separate migrations left in sqlite_master, in the same order, so old and
-- new databases look alike. Releases up to 0.100 recorded them in _sqlx_migrations.

CREATE TABLE IF NOT EXISTS _sqlx_migrations (
    version BIGINT PRIMARY KEY,
    description TEXT NOT NULL,
    installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    success BOOLEAN NOT NULL,
    checksum BLOB NOT NULL,
    execution_time BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS user (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin', 'user')),
    disabled_at TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE IF NOT EXISTS category (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, name)
);

CREATE INDEX IF NOT EXISTS idx_category_user_id ON category(user_id);

CREATE TABLE IF NOT EXISTS feed (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    category_id INTEGER NOT NULL REFERENCES category(id) ON DELETE CASCADE,
    url TEXT NOT NULL,
    title TEXT,
    description TEXT,
    site_url TEXT,
    feed_updated_at TEXT,
    fetched_at TEXT,
    fetch_error TEXT,
    etag TEXT,
    last_modified TEXT,
    custom_user_agent TEXT,
    http2_disabled INTEGER NOT NULL DEFAULT 0,
    custom_referrer TEXT,
    bucket INTEGER,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(category_id, url)
);

CREATE INDEX IF NOT EXISTS idx_feed_category_id ON feed(category_id);

CREATE INDEX IF NOT EXISTS idx_feed_bucket ON feed(bucket);

-- full_content: the extracted article as raw HTML, like content. It is sanitised per
-- render, because that signs image-proxy URLs with RDRS_SECRET. NULL means never
-- fetched. Search deliberately leaves it out.
CREATE TABLE IF NOT EXISTS entry (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    feed_id INTEGER NOT NULL REFERENCES feed(id) ON DELETE CASCADE,
    guid TEXT NOT NULL,
    title TEXT,
    link TEXT,
    content TEXT,
    summary TEXT,
    author TEXT,
    published_at TEXT,
    read_at TEXT,
    starred_at TEXT,
    content_text TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')), full_content TEXT,
    UNIQUE(feed_id, guid)
);

CREATE INDEX IF NOT EXISTS idx_entry_feed_id ON entry(feed_id);

CREATE INDEX IF NOT EXISTS idx_entry_published_at ON entry(published_at);

CREATE INDEX IF NOT EXISTS idx_entry_read_at ON entry(read_at);

CREATE INDEX IF NOT EXISTS idx_entry_starred_at ON entry(starred_at);

CREATE INDEX IF NOT EXISTS idx_entry_sort_ts ON entry(COALESCE(published_at, created_at));

CREATE INDEX IF NOT EXISTS idx_entry_created_at ON entry(created_at);

CREATE INDEX IF NOT EXISTS idx_entry_starred_sort
    ON entry(COALESCE(published_at, created_at)) WHERE starred_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_entry_read_sort
    ON entry(COALESCE(published_at, created_at)) WHERE read_at IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_entry_unread_feed
    ON entry(feed_id) WHERE read_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_entry_feed_sort
    ON entry(feed_id, COALESCE(published_at, created_at));

CREATE INDEX IF NOT EXISTS idx_entry_unread_sort
    ON entry(COALESCE(published_at, created_at)) WHERE read_at IS NULL;

CREATE TABLE IF NOT EXISTS entry_tombstone (
    feed_id    INTEGER NOT NULL REFERENCES feed(id) ON DELETE CASCADE,
    guid       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (feed_id, guid)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS entry_summary (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    entry_id INTEGER NOT NULL REFERENCES entry(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('pending', 'processing', 'completed', 'failed')),
    summary_text TEXT,
    error_message TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, entry_id)
);

CREATE INDEX IF NOT EXISTS idx_entry_summary_user_entry ON entry_summary(user_id, entry_id);

CREATE INDEX IF NOT EXISTS idx_entry_summary_user_status ON entry_summary(user_id, status);

CREATE INDEX IF NOT EXISTS idx_entry_summary_entry_id ON entry_summary(entry_id);

CREATE TABLE IF NOT EXISTS image (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    entity_type TEXT NOT NULL,
    entity_id INTEGER NOT NULL,
    data BLOB NOT NULL,
    content_type TEXT NOT NULL,
    source_url TEXT,
    fetched_at TEXT NOT NULL DEFAULT (datetime('now')),
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(entity_type, entity_id)
);

CREATE INDEX IF NOT EXISTS idx_image_entity ON image(entity_type, entity_id);

-- sidebar_sort: 'name' or 'unread', text so that a third order needs no migration.
-- offline_keep: 0 turns offline reading off, any other value caps the unread entries
-- a client caches. Per user, because it is consent, not a browser setting.
-- pixel_tracking_enabled_at: a time rather than a flag, because open rates are
-- measured from it; set only when tracking goes from off to on.
-- timezone: where the statistics page cuts days. Stored instants stay UTC.
CREATE TABLE IF NOT EXISTS user_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL UNIQUE REFERENCES user(id) ON DELETE CASCADE,
    entries_per_page INTEGER NOT NULL DEFAULT 30,
    save_services TEXT,
    theme TEXT,
    retention_read_days INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
, sidebar_sort TEXT NOT NULL DEFAULT 'name', sidebar_hide_read INTEGER NOT NULL DEFAULT 0, offline_keep INTEGER NOT NULL DEFAULT 0, pixel_tracking_enabled_at TEXT, timezone TEXT NOT NULL DEFAULT 'UTC');

CREATE INDEX IF NOT EXISTS idx_user_settings_user_id ON user_settings(user_id);

CREATE TABLE IF NOT EXISTS passkey (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    credential_id BLOB NOT NULL UNIQUE,
    public_key BLOB NOT NULL,
    counter INTEGER NOT NULL DEFAULT 0,
    name TEXT NOT NULL,
    transports TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    last_used_at TEXT
);

CREATE INDEX IF NOT EXISTS idx_passkey_user_id ON passkey(user_id);

CREATE INDEX IF NOT EXISTS idx_passkey_credential_id ON passkey(credential_id);

CREATE TABLE IF NOT EXISTS webauthn_challenge (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    challenge BLOB NOT NULL UNIQUE,
    user_id INTEGER REFERENCES user(id) ON DELETE CASCADE,
    challenge_type TEXT NOT NULL CHECK (challenge_type IN ('registration', 'authentication')),
    state_data TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_webauthn_challenge_expires_at ON webauthn_challenge(expires_at);

-- previous_token: a rotated token stays valid for a short interval, since requests
-- already in flight still carry the old cookie.
-- last_authenticated_at: when the session last proved its credentials; sensitive
-- operations require a recent value.
CREATE TABLE IF NOT EXISTS session (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    session_token TEXT NOT NULL UNIQUE,
    original_user_id INTEGER REFERENCES user(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    ip_address TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
, previous_token TEXT, previous_token_expires_at TEXT, last_authenticated_at TEXT);

CREATE INDEX IF NOT EXISTS idx_session_token ON session(session_token);

CREATE INDEX IF NOT EXISTS idx_session_user_id ON session(user_id);

CREATE INDEX IF NOT EXISTS idx_session_expires_at ON session(expires_at);

-- GReader ClientLogin credentials live apart from web sessions: their own row, their
-- own expiry, revocable on their own.
CREATE TABLE IF NOT EXISTS api_token (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    token TEXT NOT NULL UNIQUE,
    kind TEXT NOT NULL DEFAULT 'greader',
    label TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    ip_address TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_api_token_token ON api_token(token);

CREATE INDEX IF NOT EXISTS idx_api_token_user_id ON api_token(user_id);

CREATE INDEX IF NOT EXISTS idx_api_token_expires_at ON api_token(expires_at);

CREATE INDEX IF NOT EXISTS idx_session_previous_token ON session(previous_token);

-- One-time links for new accounts and password resets. During a reset the current
-- password keeps working while the link is outstanding.
CREATE TABLE IF NOT EXISTS user_invite (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    -- The token is stored as an HMAC under RDRS_SECRET (secret::DOMAIN_INVITE),
    -- never in the clear: this string is worth an account takeover, and a
    -- database copy on its own must not be enough to mint a working link.
    token_hash TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL,
    -- Set once, atomically, by the redemption that spends it. NULL means live.
    consumed_at TEXT
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_user_invite_token_hash ON user_invite(token_hash);

CREATE INDEX IF NOT EXISTS idx_user_invite_user_id ON user_invite(user_id);

-- Entries a client actually rendered, which read_at cannot tell. One row per reader
-- and entry, with no history of repeat opens, on purpose.
CREATE TABLE IF NOT EXISTS entry_open (
    user_id  INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    entry_id INTEGER NOT NULL REFERENCES entry(id) ON DELETE CASCADE,
    first_opened_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (user_id, entry_id)
) WITHOUT ROWID;

-- Serves the cascade from entry. user_id needs none: it leads the primary key.
CREATE INDEX IF NOT EXISTS idx_entry_open_entry ON entry_open(entry_id);

-- The indexes from here on keep the statistics page and the reading pane off the
-- entry rows: entry is by far the widest table.
-- Read count per period: the join needs feed_id first.
CREATE INDEX IF NOT EXISTS idx_entry_feed_read_sort
    ON entry(feed_id, COALESCE(published_at, created_at)) WHERE read_at IS NOT NULL;

-- Daily read chart: feed_id for the join, read_at for the range, whatever the
-- planner statistics say.
CREATE INDEX IF NOT EXISTS idx_entry_feed_read_at
    ON entry(feed_id, read_at) WHERE read_at IS NOT NULL;

-- Starred count. The query must filter with feed_id IN (SELECT ...), or SQLite
-- picks idx_entry_starred_sort.
CREATE INDEX IF NOT EXISTS idx_entry_feed_starred_sort
    ON entry(feed_id, COALESCE(published_at, created_at)) WHERE starred_at IS NOT NULL;

-- Open rates range on created_at itself, not on the coalesced sort time.
CREATE INDEX IF NOT EXISTS idx_entry_feed_created_at
    ON entry(feed_id, created_at);

-- Position count in the reading pane: needs the sort time and feed_id together.
CREATE INDEX IF NOT EXISTS idx_entry_unread_feed_sort
    ON entry(feed_id, COALESCE(published_at, created_at)) WHERE read_at IS NULL;

-- The row makes releases 0.59.0 to 0.100.2, which read this table, refuse the
-- database. It also shows where a database that lost its schema version comes from.
INSERT INTO _sqlx_migrations (version, description, success, checksum, execution_time)
VALUES (99999999999999, 'rdrs no longer records migrations here', TRUE, x'', 0)
ON CONFLICT (version) DO NOTHING;
