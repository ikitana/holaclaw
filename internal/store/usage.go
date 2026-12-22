package store

import (
	"context"
	"time"

	"holaclaw/internal/store/storedb"
)

const usageDay = "2006-01-02"

// TakeDaily counts one use of key for agent on the UTC day of at, unless that
// would exceed limit. It reports whether the use was counted. The check and
// the increment are one statement, so concurrent callers never overshoot.
func (s *SQLite) TakeDaily(ctx context.Context, agent, key string, at time.Time, limit int) (bool, error) {
	if limit < 1 {
		return false, nil
	}
	res, err := s.exec(ctx, takeDailySQL, agent, key, at.UTC().Format(usageDay), limit)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ReturnDaily gives back one use taken with TakeDaily, for an operation that
// failed before it cost anything.
func (s *SQLite) ReturnDaily(ctx context.Context, agent, key string, at time.Time) error {
	return s.write(func(q *storedb.Queries) error {
		return q.ReturnDaily(ctx, storedb.ReturnDailyParams{Agent: agent, Key: key, Day: at.UTC().Format(usageDay)})
	})
}
