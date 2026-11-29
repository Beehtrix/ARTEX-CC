package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/SREsAreHumanToo/ARTEX-CC/tools"
)

const wrapupCols = `id, limit_window, level, reason, source, by_agent, utilization, resets_at, expires_at, set_at, signaled_at, cleared_at, cleared_by, last_level, suppressed_until, updated_at`

func nullTimePtr(t sql.NullTime) *time.Time {
	if !t.Valid {
		return nil
	}
	v := t.Time.UTC()
	return &v
}

// loadWrapup reads the engagement's rows and the database clock in tx, so
// every expiry is judged against the same now().
func loadWrapup(ctx context.Context, tx *sql.Tx, explorationID int64, lock bool) (*tools.WrapupRows, error) {
	out := &tools.WrapupRows{}
	if err := tx.QueryRowContext(ctx, `SELECT now()`).Scan(&out.Now); err != nil {
		return nil, err
	}
	out.Now = out.Now.UTC()
	q := `SELECT ` + wrapupCols + ` FROM engagement_wrapup WHERE exploration_id = $1 ORDER BY limit_window`
	if lock {
		q += ` FOR UPDATE`
	}
	rows, err := tx.QueryContext(ctx, q, explorationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var r tools.WrapupRow
		var util sql.NullFloat64
		var resets, expires, set, signaled, cleared, suppressed, updated sql.NullTime
		if err := rows.Scan(&r.ID, &r.Window, &r.Level, &r.Reason, &r.Source, &r.ByAgent, &util,
			&resets, &expires, &set, &signaled, &cleared, &r.ClearedBy, &r.LastLevel, &suppressed, &updated); err != nil {
			return nil, err
		}
		if util.Valid {
			r.Utilization = &util.Float64
		}
		r.ResetsAt, r.ExpiresAt, r.SetAt = nullTimePtr(resets), nullTimePtr(expires), nullTimePtr(set)
		r.SignaledAt, r.ClearedAt, r.SuppressedUntil = nullTimePtr(signaled), nullTimePtr(cleared), nullTimePtr(suppressed)
		r.UpdatedAt = nullTimePtr(updated)
		out.Rows = append(out.Rows, r)
	}
	return out, rows.Err()
}

// GetWrapup returns the engagement's wrap-up rows with the database clock.
func (s *Store) GetWrapup(ctx context.Context, explorationID int64) (*tools.WrapupRows, error) {
	tx, err := s.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck
	out, err := loadWrapup(ctx, tx, explorationID, false)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// SetWrapup applies sig with tools.PlanWrapup under the exploration row
// lock, then the wrap-up rows, so concurrent sources and requests
// serialize.
func (s *Store) SetWrapup(ctx context.Context, explorationID int64, sig tools.WrapupSignal) (*tools.WrapupRows, error) {
	tx, err := s.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback() //nolint:errcheck

	if err := lockExploration(ctx, tx, explorationID); err != nil {
		return nil, err
	}
	cur, err := loadWrapup(ctx, tx, explorationID, true)
	if err != nil {
		return nil, err
	}
	writes, err := tools.PlanWrapup(cur.Rows, sig, cur.Now)
	if err != nil {
		return nil, err
	}
	if len(writes) == 0 {
		return cur, tx.Commit()
	}
	for _, r := range writes {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO engagement_wrapup (exploration_id, limit_window, level, reason, source, by_agent, utilization,
			   resets_at, expires_at, set_at, signaled_at, cleared_at, cleared_by, last_level, suppressed_until, updated_at)
			 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, COALESCE($16, now()))
			 ON CONFLICT (exploration_id, limit_window) DO UPDATE SET
			   level = EXCLUDED.level, reason = EXCLUDED.reason, source = EXCLUDED.source, by_agent = EXCLUDED.by_agent,
			   utilization = EXCLUDED.utilization, resets_at = EXCLUDED.resets_at, expires_at = EXCLUDED.expires_at,
			   set_at = EXCLUDED.set_at, signaled_at = EXCLUDED.signaled_at, cleared_at = EXCLUDED.cleared_at,
			   cleared_by = EXCLUDED.cleared_by, last_level = EXCLUDED.last_level,
			   suppressed_until = EXCLUDED.suppressed_until, updated_at = EXCLUDED.updated_at`,
			explorationID, r.Window, r.Level, r.Reason, r.Source, r.ByAgent, r.Utilization,
			r.ResetsAt, r.ExpiresAt, r.SetAt, r.SignaledAt, r.ClearedAt, r.ClearedBy, r.LastLevel, r.SuppressedUntil, r.UpdatedAt,
		); err != nil {
			return nil, err
		}
	}
	out, err := loadWrapup(ctx, tx, explorationID, false)
	if err != nil {
		return nil, err
	}
	return out, tx.Commit()
}
