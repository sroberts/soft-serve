CREATE TABLE IF NOT EXISTS pull_requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  repo_id INTEGER NOT NULL,
  number INTEGER NOT NULL,
  title TEXT NOT NULL,
  description TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  base_branch TEXT NOT NULL,
  head_branch TEXT NOT NULL,
  head_sha TEXT NOT NULL DEFAULT '',
  base_sha TEXT NOT NULL DEFAULT '',
  merge_sha TEXT NOT NULL DEFAULT '',
  merge_method TEXT NOT NULL DEFAULT '',
  creator_id INTEGER,
  merged_by_id INTEGER,
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  merged_at DATETIME,
  closed_at DATETIME,
  UNIQUE (repo_id, number),
  CONSTRAINT repo_id_fk
  FOREIGN KEY(repo_id) REFERENCES repos(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE,
  CONSTRAINT creator_id_fk
  FOREIGN KEY(creator_id) REFERENCES users(id)
  ON DELETE SET NULL
  ON UPDATE CASCADE,
  CONSTRAINT merged_by_id_fk
  FOREIGN KEY(merged_by_id) REFERENCES users(id)
  ON DELETE SET NULL
  ON UPDATE CASCADE
);

CREATE INDEX IF NOT EXISTS pull_requests_repo_status ON pull_requests (repo_id, status);
CREATE INDEX IF NOT EXISTS pull_requests_head ON pull_requests (repo_id, head_branch);
CREATE INDEX IF NOT EXISTS pull_requests_base ON pull_requests (repo_id, base_branch);

CREATE TABLE IF NOT EXISTS pull_reviews (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  pull_id INTEGER NOT NULL,
  reviewer_id INTEGER,
  state TEXT NOT NULL,
  body TEXT NOT NULL DEFAULT '',
  commit_sha TEXT NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT pull_id_fk
  FOREIGN KEY(pull_id) REFERENCES pull_requests(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE,
  CONSTRAINT reviewer_id_fk
  FOREIGN KEY(reviewer_id) REFERENCES users(id)
  ON DELETE SET NULL
  ON UPDATE CASCADE
);

CREATE INDEX IF NOT EXISTS pull_reviews_pull ON pull_reviews (pull_id);

CREATE TABLE IF NOT EXISTS pull_comments (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  pull_id INTEGER NOT NULL,
  author_id INTEGER,
  body TEXT NOT NULL,
  path TEXT NOT NULL DEFAULT '',
  line INTEGER NOT NULL DEFAULT 0,
  commit_sha TEXT NOT NULL DEFAULT '',
  line_text TEXT NOT NULL DEFAULT '',
  outdated BOOLEAN NOT NULL DEFAULT FALSE,
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT pull_id_fk
  FOREIGN KEY(pull_id) REFERENCES pull_requests(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE,
  CONSTRAINT author_id_fk
  FOREIGN KEY(author_id) REFERENCES users(id)
  ON DELETE SET NULL
  ON UPDATE CASCADE
);

CREATE INDEX IF NOT EXISTS pull_comments_pull ON pull_comments (pull_id);

CREATE TABLE IF NOT EXISTS pull_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  pull_id INTEGER NOT NULL,
  actor_id INTEGER,
  kind TEXT NOT NULL,
  from_value TEXT NOT NULL DEFAULT '',
  to_value TEXT NOT NULL DEFAULT '',
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT pull_id_fk
  FOREIGN KEY(pull_id) REFERENCES pull_requests(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE,
  CONSTRAINT actor_id_fk
  FOREIGN KEY(actor_id) REFERENCES users(id)
  ON DELETE SET NULL
  ON UPDATE CASCADE
);

CREATE INDEX IF NOT EXISTS pull_events_pull ON pull_events (pull_id);

CREATE TABLE IF NOT EXISTS pull_issues (
  pull_id INTEGER NOT NULL,
  issue_id INTEGER NOT NULL,
  closes BOOLEAN NOT NULL DEFAULT FALSE,
  PRIMARY KEY (pull_id, issue_id),
  CONSTRAINT pull_id_fk
  FOREIGN KEY(pull_id) REFERENCES pull_requests(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE,
  CONSTRAINT issue_id_fk
  FOREIGN KEY(issue_id) REFERENCES issues(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE
);

CREATE INDEX IF NOT EXISTS pull_issues_issue ON pull_issues (issue_id);

CREATE TABLE IF NOT EXISTS pull_settings (
  repo_id INTEGER PRIMARY KEY,
  required_approvals INTEGER NOT NULL DEFAULT 0,
  updated_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  CONSTRAINT repo_id_fk
  FOREIGN KEY(repo_id) REFERENCES repos(id)
  ON DELETE CASCADE
  ON UPDATE CASCADE
);
