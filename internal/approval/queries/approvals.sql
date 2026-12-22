-- name: InsertApproval :exec
INSERT INTO approvals (id, kind, status, trace_id, session_id, agent, tool, call_id, step_kind, summary, args,
  guard_score, guard_label, choice, resolved_by, created_at, expires_at, resolved_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', ?, ?, NULL);

-- name: InsertApprovalRequester :exec
INSERT INTO approval_requesters (approval_id, identity_id) VALUES (?, ?);

-- name: CloseApproval :execrows
UPDATE approvals SET status = ?, resolved_by = ?, resolved_at = ?
WHERE id = ? AND status = 'pending';

-- name: ResolveApproval :execrows
UPDATE approvals SET status = sqlc.arg(status), choice = sqlc.arg(choice),
  resolved_by = sqlc.arg(resolved_by), resolved_at = sqlc.arg(resolved_at)
WHERE approvals.id = sqlc.arg(id) AND approvals.status = 'pending'
  AND EXISTS (SELECT 1 FROM approval_requesters r
    WHERE r.approval_id = approvals.id AND r.identity_id = sqlc.arg(resolved_by));

-- name: ExpirePendingApprovals :execrows
UPDATE approvals SET status = 'expired', resolved_by = 'system:restart', resolved_at = ?
WHERE status = 'pending';

-- Every read adds the requesters, comma-separated: ids are ULIDs.

-- name: GetApproval :one
SELECT sqlc.embed(approvals), CAST(COALESCE((SELECT group_concat(r.identity_id, ',')
  FROM approval_requesters r WHERE r.approval_id = approvals.id), '') AS TEXT) AS requesters
FROM approvals WHERE approvals.id = ?;

-- The lists are newest first, and max_rows < 0 keeps every row. A list or a
-- count by requester is its own statement where the optional form would scan
-- the table instead of looking the requester's approvals up.

-- name: ListPendingApprovals :many
SELECT sqlc.embed(approvals), CAST(COALESCE((SELECT group_concat(r.identity_id, ',')
  FROM approval_requesters r WHERE r.approval_id = approvals.id), '') AS TEXT) AS requesters
FROM approvals
WHERE approvals.status = 'pending'
  AND (approvals.id IN
    (SELECT q.approval_id FROM approval_requesters q WHERE q.identity_id = sqlc.narg(requester))
    OR sqlc.narg(requester) IS NULL)
ORDER BY approvals.created_at DESC, approvals.id DESC LIMIT sqlc.arg(max_rows);

-- name: ListResolvedApprovals :many
SELECT sqlc.embed(approvals), CAST(COALESCE((SELECT group_concat(r.identity_id, ',')
  FROM approval_requesters r WHERE r.approval_id = approvals.id), '') AS TEXT) AS requesters
FROM approvals
WHERE approvals.status != 'pending'
ORDER BY approvals.created_at DESC, approvals.id DESC LIMIT sqlc.arg(max_rows);

-- name: ListResolvedApprovalsByRequester :many
SELECT sqlc.embed(approvals), CAST(COALESCE((SELECT group_concat(r.identity_id, ',')
  FROM approval_requesters r WHERE r.approval_id = approvals.id), '') AS TEXT) AS requesters
FROM approvals
WHERE approvals.status != 'pending'
  AND approvals.id IN (SELECT q.approval_id FROM approval_requesters q WHERE q.identity_id = sqlc.arg(requester))
ORDER BY approvals.created_at DESC, approvals.id DESC LIMIT sqlc.arg(max_rows);

-- name: ListAllApprovals :many
SELECT sqlc.embed(approvals), CAST(COALESCE((SELECT group_concat(r.identity_id, ',')
  FROM approval_requesters r WHERE r.approval_id = approvals.id), '') AS TEXT) AS requesters
FROM approvals
ORDER BY approvals.created_at DESC, approvals.id DESC LIMIT sqlc.arg(max_rows);

-- name: ListAllApprovalsByRequester :many
SELECT sqlc.embed(approvals), CAST(COALESCE((SELECT group_concat(r.identity_id, ',')
  FROM approval_requesters r WHERE r.approval_id = approvals.id), '') AS TEXT) AS requesters
FROM approvals
WHERE approvals.id IN (SELECT q.approval_id FROM approval_requesters q WHERE q.identity_id = sqlc.arg(requester))
ORDER BY approvals.created_at DESC, approvals.id DESC LIMIT sqlc.arg(max_rows);

-- name: CountPendingApprovals :one
SELECT COUNT(*) FROM approvals
WHERE status = 'pending'
  AND (id IN
    (SELECT q.approval_id FROM approval_requesters q WHERE q.identity_id = sqlc.narg(requester))
    OR sqlc.narg(requester) IS NULL);

-- name: CountResolvedApprovals :one
SELECT COUNT(*) FROM approvals WHERE status != 'pending';

-- name: CountResolvedApprovalsByRequester :one
SELECT COUNT(*) FROM approvals
WHERE status != 'pending'
  AND id IN (SELECT q.approval_id FROM approval_requesters q WHERE q.identity_id = sqlc.arg(requester));

-- name: CountAllApprovals :one
SELECT COUNT(*) FROM approvals;

-- name: CountAllApprovalsByRequester :one
SELECT COUNT(*) FROM approvals
WHERE id IN (SELECT q.approval_id FROM approval_requesters q WHERE q.identity_id = sqlc.arg(requester));
