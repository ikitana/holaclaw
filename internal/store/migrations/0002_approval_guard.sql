-- The guard's verdict on an approval's call, as data (docs/security.md §5):
-- guard_score is NULL when the guard gave none, guard_label is the verdict's
-- label without its "guard: " prefix.
ALTER TABLE approvals ADD COLUMN guard_score REAL;
ALTER TABLE approvals ADD COLUMN guard_label TEXT NOT NULL DEFAULT '';
