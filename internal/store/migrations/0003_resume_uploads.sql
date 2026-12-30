-- Uploads started before this migration have no hash state, so they cannot be
-- continued. Their content is removed like that of deleted Files.
INSERT INTO removals (upload_id) SELECT id FROM uploads;
DROP TABLE uploads;

CREATE TABLE uploads (
    id            TEXT    PRIMARY KEY,
    owner_id      INTEGER NOT NULL REFERENCES users (id),
    name          TEXT    NOT NULL,
    size          INTEGER NOT NULL CHECK (size >= 0),
    modified_at   INTEGER NOT NULL, -- of the file on the User's computer, in Unix milliseconds
    -- Whoever started or continued the Upload last knows this value. Only they
    -- may send chunks.
    claim         TEXT    NOT NULL,
    -- How much of the content is safely on disk. Anything after it is not valid.
    received      INTEGER NOT NULL DEFAULT 0 CHECK (received BETWEEN 0 AND size),
    -- The SHA-256 computation over exactly the received content. It always
    -- changes together with it.
    hash_state    BLOB    NOT NULL,
    last_chunk_at INTEGER NOT NULL, -- Unix seconds; at first, the start of the Upload
    -- This is how a file is recognised when its User chooses it again.
    UNIQUE (owner_id, name, size, modified_at)
) STRICT, WITHOUT ROWID;

CREATE INDEX uploads_last_chunk_at ON uploads (last_chunk_at);

-- NULL for Files uploaded before this migration.
ALTER TABLE files ADD COLUMN sha256 BLOB CHECK (length(sha256) = 32);
