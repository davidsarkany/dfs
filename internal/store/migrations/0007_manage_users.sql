-- A Disabled User cannot sign in, but their Files remain available.
ALTER TABLE users ADD COLUMN is_disabled INTEGER NOT NULL DEFAULT 0 CHECK (is_disabled IN (0, 1));

-- One row with the largest ID that a deleted User had, or 0. Pages that are still open
-- somewhere know Users by their ID, so it must never be given to somebody else.
CREATE TABLE last_deleted_user (
    id INTEGER NOT NULL
) STRICT;

INSERT INTO last_deleted_user VALUES (0);
