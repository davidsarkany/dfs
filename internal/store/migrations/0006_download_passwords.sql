-- The Argon2id hash of the Download Password, which an Upload hands on to its File. NULL
-- means that there is none.
ALTER TABLE uploads ADD COLUMN password_hash TEXT;
ALTER TABLE files ADD COLUMN password_hash TEXT;
