-- A session can be archived: kept, but out of the way (docs/sessions.md §1).
-- NULL is a session that is not archived, as every session is before this.
ALTER TABLE sessions ADD COLUMN archived_at INTEGER;
