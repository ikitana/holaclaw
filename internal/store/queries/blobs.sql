-- name: InsertBlob :exec
INSERT INTO blobs (id, size, mime, created_at) VALUES (?, ?, ?, ?)
ON CONFLICT (id) DO NOTHING;

-- name: GetBlob :one
SELECT * FROM blobs WHERE id = ?;

-- name: BlobExists :one
SELECT 1 FROM blobs WHERE id = ?;

-- name: DeleteBlob :exec
DELETE FROM blobs WHERE id = ?;
