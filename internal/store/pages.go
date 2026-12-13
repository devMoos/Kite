package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// ListSessionsPage is ListSessions one page at a time: before is the cursor a
// previous page returned ("" for the first), and next is the cursor for the
// page after this one ("" when this was the last). The order is newest
// change first; a session that changes between two calls can appear again on
// a later page, never go missing.
func (s *Store) ListSessionsPage(ctx context.Context, limit int, apiKeyID, before string) (page []*Session, next string, err error) {
	if limit <= 0 {
		limit = 20
	}
	q := `SELECT ` + sessionCols + ` FROM sessions s WHERE COALESCE(s.parent_id,'') = ''`
	args := []any{}
	if apiKeyID != "" {
		// a key sees its own sessions and those nobody owns (started from the CLI)
		q += ` AND s.api_key_id IN (SELECT id FROM key_scope WHERE viewer = ?)`
		args = append(args, apiKeyID)
	}
	if before != "" {
		ts, id, ok := strings.Cut(before, ".")
		ms, perr := strconv.ParseInt(ts, 10, 64)
		if !ok || perr != nil || id == "" {
			return nil, "", fmt.Errorf("%w: cursor %q", ErrBadCursor, before)
		}
		q += ` AND (s.updated_at < ? OR (s.updated_at = ? AND s.id < ?))`
		args = append(args, ms, ms, id)
	}
	q += ` ORDER BY s.updated_at DESC, s.id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, "", err
		}
		page = append(page, sess)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	if len(page) > limit {
		page = page[:limit]
		last := page[limit-1]
		next = fmt.Sprintf("%d.%s", last.UpdatedAt.UnixMilli(), last.ID)
	}
	return page, next, nil
}

// ListAuditVisiblePage is ListAuditVisible one page at a time, newest first:
// before is the id the previous page ended at (0 for the first), next the one
// to pass for the following page (0 when this was the last).
func (s *Store) ListAuditVisiblePage(ctx context.Context, apiKeyID string, limit int, before int64) (page []AuditRecord, next int64, err error) {
	return s.ListAuditPageWith(ctx, apiKeyID, false, limit, before)
}

// ListAuditPageWith is ListAuditVisiblePage which, when accounts is set, also
// returns the records that belong to no session: sign-ins and sign-outs.
func (s *Store) ListAuditPageWith(ctx context.Context, apiKeyID string, accounts bool, limit int, before int64) (page []AuditRecord, next int64, err error) {
	if limit <= 0 {
		limit = 100
	}
	where, args := ` WHERE (session_id IN (`+visibleSessions+`)`, []any{apiKeyID}
	if accounts {
		where += ` OR session_id = ''`
	}
	where += `)`
	if before > 0 {
		where += ` AND id < ?`
		args = append(args, before)
	}
	page, err = s.listAudit(ctx, where, args, limit+1)
	if err != nil {
		return nil, 0, err
	}
	if len(page) > limit {
		page = page[:limit]
		next = page[limit-1].ID
	}
	return page, next, nil
}
