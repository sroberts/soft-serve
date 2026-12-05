ALTER TABLE access_tokens DROP COLUMN scope;
DROP INDEX IF EXISTS audit_log_created_at;
DROP TABLE IF EXISTS audit_log;
