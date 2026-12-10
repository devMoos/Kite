package store

import "context"

// DeleteSession removes a session, its sub-sessions, and their messages,
// events and checkpoints. Spending (usage) and the audit log are kept, so
// budgets and the record of what was allowed stay whole.
func (s *Store) DeleteSession(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// sub-sessions, any depth
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id IN (
		WITH RECURSIVE sub(id) AS (
			SELECT id FROM sessions WHERE parent_id = ?
			UNION SELECT s.id FROM sessions s JOIN sub ON s.parent_id = sub.id)
		SELECT id FROM sub)`, id); err != nil {
		return err
	}
	return tx.Commit()
}
