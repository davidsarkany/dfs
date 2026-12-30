-- What a window has started. If it gets no answer, it repeats the same attempt.
-- That must not bring back an Upload that has been discarded meanwhile, so a row
-- stays when its Upload is gone, but only for a limited time, see ForgetAttempts.
CREATE TABLE upload_attempts (
    owner_id   INTEGER NOT NULL REFERENCES users (id),
    attempt    TEXT    NOT NULL, -- chosen by the window, random
    upload_id  TEXT    NOT NULL,
    started_at INTEGER NOT NULL, -- Unix seconds
    PRIMARY KEY (owner_id, attempt)
) STRICT, WITHOUT ROWID;
