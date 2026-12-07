-- Bitmap of per-account flags; bits are types.User*Flag.
ALTER TABLE users ADD COLUMN flags INTEGER NOT NULL DEFAULT 0;
