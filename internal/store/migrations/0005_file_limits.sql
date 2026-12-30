-- The File Limits that an Upload will have as a File. NULL means that there is none,
-- also in files.
ALTER TABLE uploads ADD COLUMN expiry_days INTEGER CHECK (expiry_days > 0);
ALTER TABLE uploads ADD COLUMN max_downloads INTEGER CHECK (max_downloads > 0);

-- All times are Unix seconds.
ALTER TABLE files ADD COLUMN expires_at INTEGER;
ALTER TABLE files ADD COLUMN max_downloads INTEGER CHECK (max_downloads > 0);
ALTER TABLE files ADD COLUMN downloads INTEGER NOT NULL DEFAULT 0;
ALTER TABLE files ADD COLUMN last_download_at INTEGER;
-- Since when it has been an Expired File, unless that is only because expires_at has
-- passed: nothing happens at that moment that could be recorded.
ALTER TABLE files ADD COLUMN expired_at INTEGER;

-- One row for each Download Window. The Recipient is a keyed hash that is different
-- for each File, see internal/server/recipients.go. So the database says neither who it
-- was nor which File it is about. Windows that have ended are deleted, see
-- ForgetRecipients.
CREATE TABLE download_windows (
    recipient  BLOB    PRIMARY KEY CHECK (length(recipient) = 32),
    started_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;

CREATE INDEX download_windows_started_at ON download_windows (started_at);
