package store

import (
	"context"
	"time"
)

const schemaUnlocks = `
CREATE TABLE IF NOT EXISTS account_unlocks (
  email TEXT PRIMARY KEY,
  at INTEGER NOT NULL
);
`

// RequestUnlock asks a running server to forget the wrong passwords counted
// against an account (kite users unlock): the counts live in the server's
// memory, so the request goes through the database.
func (s *Store) RequestUnlock(ctx context.Context, email string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO account_unlocks(email, at) VALUES(?, ?) ON CONFLICT(email) DO UPDATE SET at=excluded.at`, NormalEmail(email), time.Now().UnixMilli())
	return err
}

// TakeUnlock reports whether an unlock was asked for the account, and
// clears the request.
func (s *Store) TakeUnlock(ctx context.Context, email string) bool {
	res, err := s.db.ExecContext(ctx, `DELETE FROM account_unlocks WHERE email=?`, NormalEmail(email))
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}
