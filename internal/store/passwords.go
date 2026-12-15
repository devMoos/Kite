package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// Accounts that sign in to the dashboard with an email and a password. An
// account is a row in api_keys named user:<email> made by PasswordOwner (its
// own token is thrown away), so sessions, usage, role and blocking work as
// for every other key. This table holds only what checks the password.
const schemaPasswords = `
CREATE TABLE IF NOT EXISTS passwords (
  key_id TEXT PRIMARY KEY,
  email TEXT NOT NULL UNIQUE,
  salt BLOB NOT NULL,
  hash BLOB NOT NULL,
  iterations INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
`

// PasswordOwner is the created_by of an account that signs in with a password.
const PasswordOwner = "password"

// MinPasswordLen is the shortest password an account may have.
const MinPasswordLen = 10

const passwordIterations = 600_000

func passwordHash(password string, salt []byte, iterations int) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, salt, iterations, 32)
}

// NormalEmail is the form an account's email is stored and compared in.
func NormalEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// SetPassword gives the account of keyID a password, replacing an older one.
func (s *Store) SetPassword(ctx context.Context, keyID, email, password string) error {
	email = NormalEmail(email)
	if email == "" || !strings.Contains(email, "@") {
		return errors.New("an account needs an email address")
	}
	if len(password) < MinPasswordLen {
		return errors.New("the password needs at least 10 characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	hash, err := passwordHash(password, salt, passwordIterations)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO passwords(key_id,email,salt,hash,iterations,updated_at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(key_id) DO UPDATE SET email=excluded.email, salt=excluded.salt, hash=excluded.hash, iterations=excluded.iterations, updated_at=excluded.updated_at`,
		keyID, email, salt, hash, passwordIterations, time.Now().UnixMilli())
	return err
}

// dummySalt makes a sign-in with an unknown email cost what a known one costs.
var dummySalt = []byte("kite-no-such-acc")

// CheckPassword returns the key ID of the account when the password is right.
func (s *Store) CheckPassword(ctx context.Context, email, password string) (string, bool) {
	var keyID string
	var salt, hash []byte
	var iterations int
	err := s.db.QueryRowContext(ctx, `SELECT key_id,salt,hash,iterations FROM passwords WHERE email=?`, NormalEmail(email)).Scan(&keyID, &salt, &hash, &iterations)
	if err != nil {
		_, _ = passwordHash(password, dummySalt, passwordIterations)
		return "", false
	}
	got, err := passwordHash(password, salt, iterations)
	if err != nil || subtle.ConstantTimeCompare(got, hash) != 1 {
		return "", false
	}
	return keyID, true
}

// PasswordKey returns the key ID of the account with this email ("" if none).
func (s *Store) PasswordKey(ctx context.Context, email string) (string, error) {
	var keyID string
	err := s.db.QueryRowContext(ctx, `SELECT key_id FROM passwords WHERE email=?`, NormalEmail(email)).Scan(&keyID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return keyID, err
}

// DeletePassword removes the password of an account.
func (s *Store) DeletePassword(ctx context.Context, keyID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM passwords WHERE key_id=?`, keyID)
	return err
}

// CountPasswords is the number of accounts that can sign in with a password.
func (s *Store) CountPasswords(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM passwords p JOIN api_keys k ON k.id=p.key_id WHERE k.revoked=0`).Scan(&n)
	return n, err
}
