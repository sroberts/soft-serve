-- Who changed what, through which interface, and when. user_id has no
-- foreign key and username is copied, so entries outlive the user.
CREATE TABLE IF NOT EXISTS audit_log (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id INTEGER,
  username TEXT NOT NULL DEFAULT '',
  gateway_user TEXT NOT NULL DEFAULT '',
  interface TEXT NOT NULL,
  action TEXT NOT NULL,
  target TEXT NOT NULL DEFAULT '',
  detail TEXT NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS audit_log_created_at ON audit_log (created_at);

-- New tokens are read-only by default; the ones already issued keep the
-- full access they were created with.
ALTER TABLE access_tokens ADD COLUMN scope TEXT NOT NULL DEFAULT 'read';
UPDATE access_tokens SET scope = 'write';
