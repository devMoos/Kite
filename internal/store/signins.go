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
	return s.SaveSigninFrom(ctx, token, keyID, owner, expires, "", "")
}

// SaveSigninFrom is SaveSignin with what the account's owner needs to tell
// their sign-ins apart: the device (a browser and a system) and the address.
func (s *Store) SaveSigninFrom(ctx context.Context, token, keyID, owner string, expires time.Time, device, ip string) error {
	now := time.Now().UnixMilli()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM signins WHERE expires<?`, now)
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO signins(token_hash,key_id,owner,expires,created_at,device,ip) VALUES(?,?,?,?,?,?,?)`,
		signinHash(token), keyID, owner, expires.UnixMilli(), now, device, ip)
	return err
}

// SigninInfo is one sign-in of an account, as its owner sees it. ID names it
// without being enough to use it.
type SigninInfo struct {
	ID      string    `json:"id"`
	Device  string    `json:"device,omitempty"`
	IP      string    `json:"ip,omitempty"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
	Current bool      `json:"current"`
}

// signinID is the public name of a sign-in: the start of its token's hash.
func signinID(hash string) string { return hash[:16] }

// ListSignins returns the sign-ins of an account that have not ended, newest
// first; the one with the token current is marked.
func (s *Store) ListSignins(ctx context.Context, keyID, current string) ([]SigninInfo, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT token_hash,device,ip,created_at,expires FROM signins WHERE key_id=? AND expires>? ORDER BY created_at DESC`, keyID, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cur := signinHash(current)
	var out []SigninInfo
	for rows.Next() {
		var hash string
		var created, expires int64
		var si SigninInfo
		if err := rows.Scan(&hash, &si.Device, &si.IP, &created, &expires); err != nil {
			return nil, err
		}
		si.ID, si.Current, si.Expires = signinID(hash), hash == cur, time.UnixMilli(expires)
		if created > 0 {
			si.Created = time.UnixMilli(created)
		}
		out = append(out, si)
	}
	return out, rows.Err()
}

// CountSignins is how many sign-ins each account has open, and when the
// newest of them began.
func (s *Store) CountSignins(ctx context.Context) (map[string]int, map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key_id,COUNT(*),MAX(created_at) FROM signins WHERE expires>? GROUP BY key_id`, time.Now().UnixMilli())
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	count, newest := map[string]int{}, map[string]time.Time{}
	for rows.Next() {
		var id string
		var n int
		var at int64
		if err := rows.Scan(&id, &n, &at); err != nil {
			return nil, nil, err
		}
		count[id] = n
		if at > 0 {
			newest[id] = time.UnixMilli(at)
		}
	}
	return count, newest, rows.Err()
}

// DeleteSigninByID ends the sign-in of an account that ListSignins named id.
func (s *Store) DeleteSigninByID(ctx context.Context, keyID, id string) (bool, error) {
	if len(id) != 16 {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM signins WHERE key_id=? AND substr(token_hash,1,16)=?`, keyID, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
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
