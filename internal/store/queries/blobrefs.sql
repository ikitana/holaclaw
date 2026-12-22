-- name: LinkMessageBlob :exec
INSERT INTO message_blobs (message_id, blob_id) VALUES (?, ?)
ON CONFLICT (message_id, blob_id) DO NOTHING;

-- name: ListBlobSessions :many
SELECT DISTINCT m.session_id FROM message_blobs mb
JOIN messages m ON m.id = mb.message_id
WHERE mb.blob_id = ? ORDER BY m.session_id;

-- name: ListSessionBlobs :many
SELECT DISTINCT mb.blob_id FROM message_blobs mb
JOIN messages m ON m.id = mb.message_id WHERE m.session_id = ?;

-- name: CountBlobRefs :one
SELECT count(*) FROM message_blobs WHERE blob_id = ?;
