-- Approvals belong to the people who asked, and grants to the person who
-- answered (docs/security.md §5).

-- The requesters of an approval: the senders of the turn that raised it, one
-- or more (a coalesced turn has several), guests never. Only a requester
-- answers it. Plain ids with no foreign key, like resolved_by: the history
-- outlives the identity.
CREATE TABLE approval_requesters (
  approval_id  TEXT NOT NULL,
  identity_id  TEXT NOT NULL,
  PRIMARY KEY (approval_id, identity_id)
) STRICT;
CREATE INDEX approval_requesters_identity ON approval_requesters(identity_id);

-- user_id is the person a session or always grant covers: the one who
-- answered. Empty for a task grant, which covers its task. A grant made
-- before this migration covers the person who made it, and no longer the
-- others in its session; one nobody is known to have made could never match
-- again, so it goes.
ALTER TABLE grants ADD COLUMN user_id TEXT NOT NULL DEFAULT '';
DELETE FROM grants WHERE scope IN ('session','always') AND created_by = '';
UPDATE grants SET user_id = created_by WHERE scope IN ('session','always');
CREATE INDEX grants_user ON grants(user_id);

-- Deleting an identity deletes its grants, whichever path deletes it.
CREATE TRIGGER identities_ad_grants AFTER DELETE ON identities BEGIN
  DELETE FROM grants WHERE user_id = OLD.id;
END;
