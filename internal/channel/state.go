package channel

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"holaclaw/internal/channel/channeldb"
)

// SQLState is the StateStore of one channel instance over the shared DB.
type SQLState struct {
	DB      *sql.DB
	Channel string
}

var _ StateStore = SQLState{}

func (s SQLState) Get(ctx context.Context, key string) (string, bool, error) {
	v, err := channeldb.New(s.DB).GetState(ctx, channeldb.GetStateParams{Channel: s.Channel, Key: key})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s SQLState) Set(ctx context.Context, key, value string) error {
	return channeldb.New(s.DB).SetState(ctx, channeldb.SetStateParams{
		Channel: s.Channel, Key: key, Value: value, UpdatedAt: time.Now().UnixMilli(),
	})
}
