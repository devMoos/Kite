package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"
)

// Links that let someone set a password without being signed in: an
// invitation makes an account, a reset gives an existing one a new
// password. A link works once and until it expires. Only the SHA-256 of its
// token is kept, as for sign-ins, so reading the database gives nobody a
// link.
const schemaInvites = `
CREATE TABLE IF NOT EXISTS invites (
  id TEXT PRIMARY KEY,
  token_hash TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL,
  email TEXT NOT NULL DEFAULT '',
  role TEXT NOT NULL DEFAULT '',
  tenant TEXT NOT NULL DEFAULT '',
  key_id TEXT NOT NULL DEFAULT '',
  created_by TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL,
  expires INTEGER NOT NULL,
  used_at INTEGER NOT NULL DEFAULT 0
);
`

const (
	// InviteAccount is a link that makes an account.
	InviteAccount = "invite"
	// InviteReset is a link that gives the account KeyID a new password.
	InviteReset = "reset"
)

// Invite is one such link. The token itself is known only to whoever made it.
type Invite struct {
	ID string `json:"id"`
	// Kind is InviteAccount or InviteReset.
	Kind string `json:"kind"`
	// Email is whom an invitation is for ("" lets the invited person say),
	// or the account a reset is for.
	Email  string `json:"email,omitempty"`
	Role   string `json:"role,omitempty"`
	Tenant string `json:"tenant,omitempty"`
	// KeyID is the account of a reset.
	KeyID     string    `json:"-"`
	CreatedBy string    `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Expires   time.Time `json:"expires_at"`
}

// ErrInviteGone is what a link that was used, withdrawn or has expired gets.
var ErrInviteGone = errors.New("this link is not valid any more")

// CreateInvite stores the link and returns its token, which is shown once.
func (s *Store) CreateInvite(ctx context.Context, in Invite) (*Invite, string, error) {
	if in.Kind != InviteAccount && in.Kind != InviteReset {
		return nil, "", errors.New("a link is an invite or a reset")
	}
	if !ValidRole(in.Role) {
		return nil, "", errors.New("the role is admin, operator or viewer")
	}
	if !ValidTenant(in.Tenant) {
		return nil, "", errors.New("the tenant name is not valid")
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", err
	}
	token := "kinv_" + hex.EncodeToString(raw)
	in.ID, in.Email, in.CreatedAt = NewID("inv"), NormalEmail(in.Email), time.Now()
	now := in.CreatedAt.UnixMilli()
	// what has run out, and what was used a month ago, is forgotten
	_, _ = s.db.ExecContext(ctx, `DELETE FROM invites WHERE expires<? OR (used_at>0 AND used_at<?)`, now, now-int64(30*24*time.Hour/time.Millisecond))
	if in.Kind == InviteReset {
		// one reset link per account: a new one replaces the old
		_, _ = s.db.ExecContext(ctx, `DELETE FROM invites WHERE kind=? AND key_id=? AND used_at=0`, InviteReset, in.KeyID)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO invites(id,token_hash,kind,email,role,tenant,key_id,created_by,created_at,expires) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		in.ID, signinHash(token), in.Kind, in.Email, in.Role, in.Tenant, in.KeyID, in.CreatedBy, now, in.Expires.UnixMilli())
	if err != nil {
		return nil, "", err
	}
	return &in, token, nil
}

const inviteColumns = `id,kind,email,role,tenant,key_id,created_by,created_at,expires`

func scanInvite(row interface{ Scan(...any) error }) (*Invite, error) {
	var in Invite
	var created, expires int64
	if err := row.Scan(&in.ID, &in.Kind, &in.Email, &in.Role, &in.Tenant, &in.KeyID, &in.CreatedBy, &created, &expires); err != nil {
		return nil, err
	}
	in.CreatedAt, in.Expires = time.UnixMilli(created), time.UnixMilli(expires)
	return &in, nil
}

// InviteByToken returns the link behind a token while it can still be used.
func (s *Store) InviteByToken(ctx context.Context, token string) (*Invite, error) {
	in, err := scanInvite(s.db.QueryRowContext(ctx, `SELECT `+inviteColumns+` FROM invites WHERE token_hash=? AND used_at=0 AND expires>?`,
		signinHash(token), time.Now().UnixMilli()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInviteGone
	}
	return in, err
}

// ClaimInvite marks the link used. Of several requests with the same token
// exactly one gets true.
func (s *Store) ClaimInvite(ctx context.Context, token string) (bool, error) {
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `UPDATE invites SET used_at=? WHERE token_hash=? AND used_at=0 AND expires>?`, now, signinHash(token), now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}

// ReleaseInvite makes a claimed link usable again, for when what it was
// claimed for did not happen.
func (s *Store) ReleaseInvite(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE invites SET used_at=0 WHERE token_hash=?`, signinHash(token))
	return err
}

// ListInvites returns the links that can still be used, newest first.
func (s *Store) ListInvites(ctx context.Context) ([]Invite, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+inviteColumns+` FROM invites WHERE used_at=0 AND expires>? ORDER BY created_at DESC`, time.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invite
	for rows.Next() {
		in, err := scanInvite(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *in)
	}
	return out, rows.Err()
}

// DeleteInvite withdraws a link by its ID.
func (s *Store) DeleteInvite(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteInvitesOf withdraws the reset links of an account.
func (s *Store) DeleteInvitesOf(ctx context.Context, keyID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM invites WHERE key_id=? AND key_id<>''`, keyID)
	return err
}
