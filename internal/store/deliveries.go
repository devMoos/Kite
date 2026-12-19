package store

import (
	"context"
	"time"
)

const schemaDeliveries = `
CREATE TABLE IF NOT EXISTS hook_deliveries (
  key TEXT PRIMARY KEY,
  at INTEGER NOT NULL
);
`

// FirstDelivery reports whether a webhook delivery named key was not seen
// within ttl, and records it. Deliveries older than ttl are forgotten.
func (s *Store) FirstDelivery(ctx context.Context, key string, now time.Time, ttl time.Duration) (bool, error) {
	cut := now.Add(-ttl).UnixMilli()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM hook_deliveries WHERE at < ?`, cut); err != nil {
		return false, err
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO hook_deliveries(key, at) VALUES(?, ?) ON CONFLICT(key) DO NOTHING`, key, now.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
