-- name: ReturnDaily :exec
UPDATE usage_daily SET n = n - 1 WHERE agent = ? AND key = ? AND day = ? AND n > 0;
