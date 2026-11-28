package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

const wrapupCols = `level, reason, source, limit_window, utilization, resets_at, set_at, cleared_at, cleared_by, last_level, updated_at`

func scanWrapup(row rowScanner) (*tools.Wrapup, error) {
	var w tools.Wrapup
	var util sql.NullFloat64
	var resets, set, cleared sql.NullTime
	var updated time.Time
	if err := row.Scan(&w.Level, &w.Reason, &w.Source, &w.Window, &util, &resets, &set, &cleared, &w.ClearedBy, &w.LastLevel, &updated); err != nil {
		return nil, err
	}
	if util.Valid {
		w.Utilization = &util.Float64
	}
	w.ResetsAt = nullTimePtr(resets)
	w.SetAt = nullTimePtr(set)
	w.ClearedAt = nullTimePtr(cleared)
	updated = updated.UTC()
	w.UpdatedAt = &updated
	return &w, nil
}

func nullTimePtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

// GetWrapup returns the engagement's stored wrap-up state, level none when
// it has never had one.
func (s *Store) GetWrapup(ctx context.Context, explorationID int64) (*tools.Wrapup, error) {
	w, err := scanWrapup(s.QueryRowContext(ctx,
		`SELECT `+wrapupCols+` FROM engagement_wrapup WHERE exploration_id = $1`, explorationID))
	if errors.Is(err, sql.ErrNoRows) {
		return &tools.Wrapup{Level: tools.WrapupNone}, nil
	}
	return w, err
}

// SetWrapup applies sig under the exploration row lock, so concurrent
// sources and manual requests serialize. An automatic signal leaves an
// active manual state alone. A clear keeps the row with last_level set. A
// signal that repeats the active level, window and reason only refreshes
// utilization, resets_at and source, and keeps updated_at, so list_changes
// reports real changes only.
func (s *Store) SetWrapup(ctx context.Context, explorationID int64, sig tools.WrapupSignal) (*tools.Wrapup, error) {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	if err := lockExploration(ctx, tx, explorationID); err != nil {
		return nil, err
	}
	cur, err := scanWrapup(tx.QueryRowContext(ctx,
		`SELECT `+wrapupCols+` FROM engagement_wrapup WHERE exploration_id = $1 FOR UPDATE`, explorationID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		cur = &tools.Wrapup{Level: tools.WrapupNone}
	case err != nil:
		return nil, err
	}

	manual := sig.Window == tools.WindowManual
	switch {
	case cur.Active() && cur.Manual() && !manual:
		return cur, tx.Commit()
	case sig.Level == tools.WrapupNone && !cur.Active():
		return cur, tx.Commit()
	case sig.Level == tools.WrapupNone:
		_, err = tx.ExecContext(ctx,
			`UPDATE engagement_wrapup SET last_level = level, level = 'none', cleared_at = now(), cleared_by = $2, updated_at = now()
			 WHERE exploration_id = $1`, explorationID, sig.Source)
	case cur.Level == sig.Level && cur.Window == sig.Window && cur.Reason == sig.Reason:
		_, err = tx.ExecContext(ctx,
			`UPDATE engagement_wrapup SET source = $2, utilization = $3, resets_at = $4 WHERE exploration_id = $1`,
			explorationID, sig.Source, sig.Utilization, sig.ResetsAt)
	default:
		_, err = tx.ExecContext(ctx,
			`INSERT INTO engagement_wrapup (exploration_id, level, reason, source, limit_window, utilization, resets_at, set_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			 ON CONFLICT (exploration_id) DO UPDATE SET
			   level = EXCLUDED.level, reason = EXCLUDED.reason, source = EXCLUDED.source,
			   limit_window = EXCLUDED.limit_window, utilization = EXCLUDED.utilization, resets_at = EXCLUDED.resets_at,
			   set_at = CASE WHEN engagement_wrapup.level = 'none' THEN now() ELSE engagement_wrapup.set_at END,
			   cleared_at = NULL, cleared_by = '', last_level = '', updated_at = now()`,
			explorationID, sig.Level, sig.Reason, sig.Source, sig.Window, sig.Utilization, sig.ResetsAt)
	}
	if err != nil {
		return nil, err
	}
	w, err := scanWrapup(tx.QueryRowContext(ctx,
		`SELECT `+wrapupCols+` FROM engagement_wrapup WHERE exploration_id = $1`, explorationID))
	if err != nil {
		return nil, err
	}
	return w, tx.Commit()
}
