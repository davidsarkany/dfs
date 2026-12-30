CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT    NOT NULL UNIQUE COLLATE NOCASE,
    is_admin      INTEGER NOT NULL CHECK (is_admin IN (0, 1)),
    password_hash TEXT    NOT NULL
) STRICT;

-- One row per device a User is signed in on. The cookie holds the token itself,
-- so a leaked database does not let anyone in.
CREATE TABLE sign_ins (
    token_hash   BLOB    PRIMARY KEY,
    user_id      INTEGER NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    last_used_at INTEGER NOT NULL -- Unix seconds
) STRICT, WITHOUT ROWID;

CREATE INDEX sign_ins_user_id ON sign_ins (user_id);
