package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"
)

// Sign-ins to the dashboard that outlive a restart of the server. Only the
// SHA-256 of a token is kept, so reading the database gives nobody a
// sign-in.
const schemaSignins = `
CREATE TABLE IF NOT EXISTS signins (
  token_hash TEXT PRIMARY KEY,
  key_id TEXT NOT NULL,
  owner TEXT NOT NULL,
  expires INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS signins_key ON signins(key_id);
`

func signinHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SaveSignin records a sign-in token of the account keyID until expires, and
// forgets the sign-ins that have ended.
func (s *Store) SaveSignin(ctx context.Context, token, keyID, owner string, expires time.Time) error {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM signins WHERE expires<?`, time.Now().UnixMilli())
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO signins(token_hash,key_id,owner,expires) VALUES(?,?,?,?)`,
		signinHash(token), keyID, owner, expires.UnixMilli())
	return err
}

// Signin returns the account and the way of signing in behind a token that
// has not ended.
func (s *Store) Signin(ctx context.Context, token string) (keyID, owner string, ok bool) {
	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT key_id,owner,expires FROM signins WHERE token_hash=?`, signinHash(token)).Scan(&keyID, &owner, &expires)
	if err != nil || time.Now().UnixMilli() > expires {
		return "", "", false
	}
	return keyID, owner, true
}

// DeleteSignin ends one sign-in.
func (s *Store) DeleteSignin(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM signins WHERE token_hash=?`, signinHash(token))
	return err
}

// DeleteSignins ends every sign-in of an account except the one with the
// token keep ("" ends them all).
func (s *Store) DeleteSignins(ctx context.Context, keyID, keep string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM signins WHERE key_id=? AND token_hash<>?`, keyID, signinHash(keep))
	return err
}
