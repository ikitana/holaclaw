package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"holaclaw/internal/store/storedb"
)

var _ ConnectorStore = (*SQLite)(nil)

// PutConnector inserts or replaces the whole cache row. Empty JSON fields are
// stored as an empty object (auth metadata) or array (tools, scopes).
func (s *SQLite) PutConnector(ctx context.Context, c Connector) error {
	if c.ID == "" {
		return errors.New("store: put connector: empty id")
	}
	meta, tools := jsonOr(c.AuthMeta, "{}"), jsonOr(c.Tools, "[]")
	scopes := c.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	scopesJSON, err := json.Marshal(scopes)
	if err != nil {
		return fmt.Errorf("store: put connector: %w", err)
	}
	var cimd int64
	if c.CIMDRefused {
		cimd = 1
	}
	err = s.write(func(q *storedb.Queries) error {
		return q.PutConnector(ctx, storedb.PutConnectorParams{
			ID:            c.ID,
			State:         string(c.State),
			Detail:        c.Detail,
			ServerName:    c.ServerName,
			ServerVersion: c.ServerVersion,
			SessionID:     c.SessionID,
			ClientID:      c.ClientID,
			CimdRefused:   cimd,
			AuthMeta:      meta,
			Tools:         tools,
			Scopes:        string(scopesJSON),
			LastCheck:     nullTime(c.LastCheck),
			Failures:      int64(c.Failures),
			TokenExpiry:   nullTime(c.TokenExpiry),
			UpdatedAt:     ms(c.UpdatedAt),
		})
	})
	if err != nil {
		return fmt.Errorf("store: put connector: %w", err)
	}
	return nil
}

func (s *SQLite) GetConnector(ctx context.Context, id string) (Connector, error) {
	r, err := s.q().GetConnector(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Connector{}, ErrNotFound
	}
	if err != nil {
		return Connector{}, fmt.Errorf("store: get connector: %w", err)
	}
	c, err := fromConnectorRow(r)
	if err != nil {
		return Connector{}, fmt.Errorf("store: get connector: %w", err)
	}
	return c, nil
}

func (s *SQLite) ListConnectors(ctx context.Context) ([]Connector, error) {
	rows, err := s.q().ListConnectors(ctx)
	if err != nil {
		return nil, fmt.Errorf("store: list connectors: %w", err)
	}
	var out []Connector
	for _, r := range rows {
		c, err := fromConnectorRow(r)
		if err != nil {
			return nil, fmt.Errorf("store: list connectors: %w", err)
		}
		out = append(out, c)
	}
	return out, nil
}

// DeleteConnector removes the row; a missing row is ErrNotFound.
func (s *SQLite) DeleteConnector(ctx context.Context, id string) error {
	n, err := s.writeRows(func(q *storedb.Queries) (int64, error) { return q.DeleteConnector(ctx, id) })
	if err != nil {
		return fmt.Errorf("store: delete connector: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// fromConnectorRow maps a generated row to a Connector.
func fromConnectorRow(r storedb.Connector) (Connector, error) {
	c := Connector{
		ID:            r.ID,
		State:         ConnectorState(r.State),
		Detail:        r.Detail,
		ServerName:    r.ServerName,
		ServerVersion: r.ServerVersion,
		SessionID:     r.SessionID,
		ClientID:      r.ClientID,
		CIMDRefused:   r.CimdRefused == 1,
		AuthMeta:      json.RawMessage(r.AuthMeta),
		Tools:         json.RawMessage(r.Tools),
		LastCheck:     timePtr(r.LastCheck),
		Failures:      int(r.Failures),
		TokenExpiry:   timePtr(r.TokenExpiry),
		UpdatedAt:     fromMS(r.UpdatedAt),
	}
	if err := json.Unmarshal([]byte(r.Scopes), &c.Scopes); err != nil {
		return Connector{}, fmt.Errorf("decode scopes: %w", err)
	}
	return c, nil
}

// jsonOr returns raw as stored text, or def when it is empty.
func jsonOr(raw json.RawMessage, def string) string {
	if len(raw) == 0 {
		return def
	}
	return string(raw)
}
