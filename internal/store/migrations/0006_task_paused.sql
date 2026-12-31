-- A recurring task can be paused and resumed (docs/tasks.md §6): status gains
-- 'paused'. SQLite cannot change a CHECK, so the table is rebuilt; nothing
-- has a foreign key to it.
CREATE TABLE tasks_new (
  id             TEXT PRIMARY KEY,
  agent          TEXT NOT NULL,
  name           TEXT NOT NULL DEFAULT '',
  prompt         TEXT NOT NULL,
  schedule_kind  TEXT NOT NULL CHECK (schedule_kind IN ('cron','at','now')),
  cron           TEXT NOT NULL DEFAULT '',
  at             INTEGER,                    -- unix ms, schedule_kind = 'at'
  delivery_kind  TEXT NOT NULL CHECK (delivery_kind IN ('session','channel','store')),
  delivery       TEXT NOT NULL DEFAULT '{}', -- JSON: origin session id and its trusted origin
  missed         TEXT NOT NULL DEFAULT 'skip' CHECK (missed IN ('skip','run_once')),
  max_steps      INTEGER NOT NULL DEFAULT 0,
  status         TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','paused','done','failed','cancelled')),
  next_run       INTEGER,                    -- unix ms; NULL when nothing is scheduled
  last_run       INTEGER,
  last_trace_id  TEXT NOT NULL DEFAULT '',
  parent_trace   TEXT NOT NULL DEFAULT '',   -- trace that created the task (task.create)
  created_by     TEXT NOT NULL DEFAULT '',
  created_at     INTEGER NOT NULL
) STRICT;
INSERT INTO tasks_new (id, agent, name, prompt, schedule_kind, cron, at, delivery_kind, delivery,
  missed, max_steps, status, next_run, last_run, last_trace_id, parent_trace, created_by, created_at)
SELECT id, agent, name, prompt, schedule_kind, cron, at, delivery_kind, delivery,
  missed, max_steps, status, next_run, last_run, last_trace_id, parent_trace, created_by, created_at
FROM tasks;
DROP TABLE tasks;
ALTER TABLE tasks_new RENAME TO tasks;
CREATE INDEX tasks_due ON tasks(status, next_run);
