package migrate

import (
	"testing"

	"github.com/henry40408/rdrs/internal/db"
)

// oldSchema holds the CREATE statement of every table and index in a database a
// release up to 0.100 had migrated to version 16, in the order and the form
// sqlite_master stored them (SQLite's own sqlite_* tables left out). The text is
// not the text of those sixteen steps: ALTER TABLE ... ADD COLUMN edited the
// stored statement. It was captured from a database the Rust build made.
var oldSchema = []string{
	`CREATE TABLE _sqlx_migrations (
    version BIGINT PRIMARY KEY,
    description TEXT NOT NULL,
    installed_on TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,
    success BOOLEAN NOT NULL,
    checksum BLOB NOT NULL,
    execution_time BIGINT NOT NULL
)`,
	`CREATE TABLE user (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'user' CHECK (role IN ('admin', 'user')),
    disabled_at TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
)`,
	`CREATE TABLE category (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, name)
)`,
	`CREATE INDEX idx_category_user_id ON category(user_id)`,
	`CREATE TABLE feed (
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
)`,
	`CREATE INDEX idx_feed_category_id ON feed(category_id)`,
	`CREATE INDEX idx_feed_bucket ON feed(bucket)`,
	`CREATE TABLE entry (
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
)`,
	`CREATE INDEX idx_entry_feed_id ON entry(feed_id)`,
	`CREATE INDEX idx_entry_published_at ON entry(published_at)`,
	`CREATE INDEX idx_entry_read_at ON entry(read_at)`,
	`CREATE INDEX idx_entry_starred_at ON entry(starred_at)`,
	`CREATE INDEX idx_entry_sort_ts ON entry(COALESCE(published_at, created_at))`,
	`CREATE INDEX idx_entry_created_at ON entry(created_at)`,
	`CREATE INDEX idx_entry_starred_sort
    ON entry(COALESCE(published_at, created_at)) WHERE starred_at IS NOT NULL`,
	`CREATE INDEX idx_entry_read_sort
    ON entry(COALESCE(published_at, created_at)) WHERE read_at IS NOT NULL`,
	`CREATE INDEX idx_entry_unread_feed
    ON entry(feed_id) WHERE read_at IS NULL`,
	`CREATE INDEX idx_entry_feed_sort
    ON entry(feed_id, COALESCE(published_at, created_at))`,
	`CREATE INDEX idx_entry_unread_sort
    ON entry(COALESCE(published_at, created_at)) WHERE read_at IS NULL`,
	`CREATE TABLE entry_tombstone (
    feed_id    INTEGER NOT NULL REFERENCES feed(id) ON DELETE CASCADE,
    guid       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (feed_id, guid)
) WITHOUT ROWID`,
	`CREATE TABLE entry_summary (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    entry_id INTEGER NOT NULL REFERENCES entry(id) ON DELETE CASCADE,
    status TEXT NOT NULL CHECK (status IN ('pending', 'processing', 'completed', 'failed')),
    summary_text TEXT,
    error_message TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, entry_id)
)`,
	`CREATE INDEX idx_entry_summary_user_entry ON entry_summary(user_id, entry_id)`,
	`CREATE INDEX idx_entry_summary_user_status ON entry_summary(user_id, status)`,
	`CREATE INDEX idx_entry_summary_entry_id ON entry_summary(entry_id)`,
	`CREATE TABLE image (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    entity_type TEXT NOT NULL,
    entity_id INTEGER NOT NULL,
    data BLOB NOT NULL,
    content_type TEXT NOT NULL,
    source_url TEXT,
    fetched_at TEXT NOT NULL DEFAULT (datetime('now')),
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(entity_type, entity_id)
)`,
	`CREATE INDEX idx_image_entity ON image(entity_type, entity_id)`,
	`CREATE TABLE user_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL UNIQUE REFERENCES user(id) ON DELETE CASCADE,
    entries_per_page INTEGER NOT NULL DEFAULT 30,
    save_services TEXT,
    theme TEXT,
    retention_read_days INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    updated_at TEXT NOT NULL DEFAULT (datetime('now'))
, sidebar_sort TEXT NOT NULL DEFAULT 'name', sidebar_hide_read INTEGER NOT NULL DEFAULT 0, offline_keep INTEGER NOT NULL DEFAULT 0, pixel_tracking_enabled_at TEXT, timezone TEXT NOT NULL DEFAULT 'UTC')`,
	`CREATE INDEX idx_user_settings_user_id ON user_settings(user_id)`,
	`CREATE TABLE passkey (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    credential_id BLOB NOT NULL UNIQUE,
    public_key BLOB NOT NULL,
    counter INTEGER NOT NULL DEFAULT 0,
    name TEXT NOT NULL,
    transports TEXT,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    last_used_at TEXT
)`,
	`CREATE INDEX idx_passkey_user_id ON passkey(user_id)`,
	`CREATE INDEX idx_passkey_credential_id ON passkey(credential_id)`,
	`CREATE TABLE webauthn_challenge (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    challenge BLOB NOT NULL UNIQUE,
    user_id INTEGER REFERENCES user(id) ON DELETE CASCADE,
    challenge_type TEXT NOT NULL CHECK (challenge_type IN ('registration', 'authentication')),
    state_data TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL
)`,
	`CREATE INDEX idx_webauthn_challenge_expires_at ON webauthn_challenge(expires_at)`,
	`CREATE TABLE session (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    session_token TEXT NOT NULL UNIQUE,
    original_user_id INTEGER REFERENCES user(id) ON DELETE SET NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL,
    user_agent TEXT NOT NULL,
    ip_address TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
, previous_token TEXT, previous_token_expires_at TEXT, last_authenticated_at TEXT)`,
	`CREATE INDEX idx_session_token ON session(session_token)`,
	`CREATE INDEX idx_session_user_id ON session(user_id)`,
	`CREATE INDEX idx_session_expires_at ON session(expires_at)`,
	`CREATE TABLE api_token (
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
)`,
	`CREATE INDEX idx_api_token_token ON api_token(token)`,
	`CREATE INDEX idx_api_token_user_id ON api_token(user_id)`,
	`CREATE INDEX idx_api_token_expires_at ON api_token(expires_at)`,
	`CREATE INDEX idx_session_previous_token ON session(previous_token)`,
	`CREATE TABLE user_invite (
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
)`,
	`CREATE UNIQUE INDEX idx_user_invite_token_hash ON user_invite(token_hash)`,
	`CREATE INDEX idx_user_invite_user_id ON user_invite(user_id)`,
	`CREATE TABLE entry_open (
    user_id  INTEGER NOT NULL REFERENCES user(id) ON DELETE CASCADE,
    entry_id INTEGER NOT NULL REFERENCES entry(id) ON DELETE CASCADE,
    first_opened_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (user_id, entry_id)
) WITHOUT ROWID`,
	`CREATE INDEX idx_entry_open_entry ON entry_open(entry_id)`,
	`CREATE INDEX idx_entry_feed_read_sort
    ON entry(feed_id, COALESCE(published_at, created_at)) WHERE read_at IS NOT NULL`,
	`CREATE INDEX idx_entry_feed_read_at
    ON entry(feed_id, read_at) WHERE read_at IS NOT NULL`,
	`CREATE INDEX idx_entry_feed_starred_sort
    ON entry(feed_id, COALESCE(published_at, created_at)) WHERE starred_at IS NOT NULL`,
	`CREATE INDEX idx_entry_feed_created_at
    ON entry(feed_id, created_at)`,
	`CREATE INDEX idx_entry_unread_feed_sort
    ON entry(feed_id, COALESCE(published_at, created_at)) WHERE read_at IS NULL`,
}

// oldDescriptions are the records of versions 1 to 16 in the same database.
var oldDescriptions = []string{
	"initial", "add session metadata", "add api token", "add session token rotation",
	"add session last authenticated at", "add user invite", "add sidebar preferences",
	"add entry full content", "add offline keep", "add pixel tracking",
	"add entry feed read index", "add entry feed read at index",
	"add entry feed starred index", "add entry feed created at index",
	"add entry unread feed sort index", "add user timezone",
}

// insertOldRecords writes the rows a release up to 0.100 kept. Their checksums
// and timings are left out: nothing reads them any more.
func insertOldRecords(t *testing.T, database *db.DB) {
	t.Helper()
	for i, description := range oldDescriptions {
		mustExec(t, database, `INSERT INTO _sqlx_migrations (version, description, success, checksum, execution_time)
			VALUES ($1, $2, TRUE, x'', 0)`, i+1, description)
	}
}

// insertRows puts one row into each table of a chain of foreign keys.
func insertRows(t *testing.T, database *db.DB) {
	t.Helper()
	mustExec(t, database, `INSERT INTO "user" (username, password_hash) VALUES ('admin', 'hash')`)
	mustExec(t, database, `INSERT INTO category (user_id, name) VALUES (1, 'news')`)
	mustExec(t, database, `INSERT INTO feed (category_id, url) VALUES (1, 'https://example.com/feed')`)
	mustExec(t, database, `INSERT INTO entry (feed_id, guid) VALUES (1, 'first')`)
}

// openOld returns a database as a release up to 0.100 left it, with some rows.
func openOld(t *testing.T) *db.DB {
	t.Helper()
	database := openEmpty(t)
	for _, statement := range oldSchema {
		mustExec(t, database, statement)
	}
	insertOldRecords(t, database)
	insertRows(t, database)
	return database
}
