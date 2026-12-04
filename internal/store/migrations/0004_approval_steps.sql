-- A step approval asks for one step of a running call (docs/security.md §5).
-- kind gains 'step', and a step names its parent call (call_id) and its
-- kind from the tool's closed set (step_kind). SQLite cannot change a CHECK,
-- so the table is rebuilt; nothing has a foreign key to it.
CREATE TABLE approvals_new (
  id           TEXT PRIMARY KEY,
  kind         TEXT NOT NULL CHECK (kind IN ('tool','access','step')),
  status       TEXT NOT NULL CHECK (status IN ('pending','approved','denied','expired')),
  trace_id     TEXT NOT NULL DEFAULT '',
  session_id   TEXT NOT NULL DEFAULT '',
  agent        TEXT NOT NULL DEFAULT '',
  tool         TEXT NOT NULL DEFAULT '',
  call_id      TEXT NOT NULL DEFAULT '',
  step_kind    TEXT NOT NULL DEFAULT '',
  summary      TEXT NOT NULL DEFAULT '',
  args         TEXT NOT NULL DEFAULT '',
  choice       TEXT NOT NULL DEFAULT '',
  resolved_by  TEXT NOT NULL DEFAULT '',
  created_at   INTEGER NOT NULL,
  expires_at   INTEGER NOT NULL,
  resolved_at  INTEGER,
  guard_score  REAL,
  guard_label  TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO approvals_new (id, kind, status, trace_id, session_id, agent, tool, summary, args,
  choice, resolved_by, created_at, expires_at, resolved_at, guard_score, guard_label)
SELECT id, kind, status, trace_id, session_id, agent, tool, summary, args,
  choice, resolved_by, created_at, expires_at, resolved_at, guard_score, guard_label
FROM approvals;
DROP TABLE approvals;
ALTER TABLE approvals_new RENAME TO approvals;
CREATE INDEX approvals_pending ON approvals(status, expires_at);
