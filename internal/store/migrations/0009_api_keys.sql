-- The credentials of scripts. Only the User who has created a key ever sees it, once: a
-- leaked database does not let anyone in.
CREATE TABLE api_keys (
    -- Never used again: somebody could revoke a key that they still see in an old list.
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    key_hash     BLOB    NOT NULL UNIQUE CHECK (length(key_hash) = 32),
    created_at   INTEGER NOT NULL, -- Unix seconds
    last_used_at INTEGER           -- not recorded with every use, see keyUseInterval
) STRICT;

CREATE INDEX api_keys_user_id ON api_keys (user_id);

-- The same table as before, but modified_at can be NULL. Then the Upload is a single
-- request: it reserves its size like any other, but nobody can see or continue it, and it is
-- removed as soon as that request is over. Two NULLs are not the same, so the same file can
-- arrive several times at once.
CREATE TABLE new_uploads (
    id            TEXT    PRIMARY KEY,
    owner_id      INTEGER NOT NULL REFERENCES users (id),
    name          TEXT    NOT NULL,
    size          INTEGER NOT NULL CHECK (size >= 0),
    modified_at   INTEGER, -- of the file on the User's computer, in Unix milliseconds
    claim         TEXT    NOT NULL,
    received      INTEGER NOT NULL DEFAULT 0 CHECK (received BETWEEN 0 AND size),
    hash_state    BLOB    NOT NULL,
    last_chunk_at INTEGER NOT NULL,
    expiry_days   INTEGER CHECK (expiry_days > 0),
    max_downloads INTEGER CHECK (max_downloads > 0),
    password_hash TEXT,
    UNIQUE (owner_id, name, size, modified_at)
) STRICT, WITHOUT ROWID;

INSERT INTO new_uploads
SELECT id, owner_id, name, size, modified_at, claim, received, hash_state, last_chunk_at, expiry_days, max_downloads, password_hash
FROM uploads;
DROP TABLE uploads;
ALTER TABLE new_uploads RENAME TO uploads;

CREATE INDEX uploads_last_chunk_at ON uploads (last_chunk_at);
