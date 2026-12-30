-- The User Limits. NULL means that there is none. They are kept for Admins, but do not
-- apply to them.
ALTER TABLE users ADD COLUMN max_storage INTEGER CHECK (max_storage > 0);     -- in bytes
ALTER TABLE users ADD COLUMN max_file_size INTEGER CHECK (max_file_size > 0); -- in bytes
ALTER TABLE users ADD COLUMN max_expiry_days INTEGER CHECK (max_expiry_days > 0);
