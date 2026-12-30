-- The content of an Upload, and of the File it becomes, is stored under the
-- Upload's ID. A File's own ID is only for links: it can be short, and it may
-- differ from another one only in upper and lower case.
CREATE TABLE uploads (
    id       TEXT    PRIMARY KEY,
    owner_id INTEGER NOT NULL REFERENCES users (id),
    name     TEXT    NOT NULL,
    size     INTEGER NOT NULL CHECK (size >= 0),
    -- How much of the content is safely on disk. Anything after it is not valid.
    received INTEGER NOT NULL DEFAULT 0 CHECK (received BETWEEN 0 AND size)
) STRICT, WITHOUT ROWID;

CREATE INDEX uploads_owner_id ON uploads (owner_id);

-- Every ID that a File has or ever had. An old link must never lead to another
-- File, so an ID stays here when its File is deleted, but nothing else does.
CREATE TABLE used_ids (
    id TEXT PRIMARY KEY
) STRICT, WITHOUT ROWID;

CREATE TABLE files (
    id          TEXT    PRIMARY KEY REFERENCES used_ids (id),
    upload_id   TEXT    NOT NULL UNIQUE,
    owner_id    INTEGER NOT NULL REFERENCES users (id),
    name        TEXT    NOT NULL,
    size        INTEGER NOT NULL,
    uploaded_at INTEGER NOT NULL -- Unix seconds
) STRICT;

CREATE INDEX files_owner_id ON files (owner_id);

-- Content that still has to be removed from the disk, because its File has been
-- deleted.
CREATE TABLE removals (
    upload_id TEXT PRIMARY KEY
) STRICT, WITHOUT ROWID;
