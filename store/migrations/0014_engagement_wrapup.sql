-- Wrap-up state, one row per engagement and window, shared by every server
-- process on the database. The effective state is the highest level among
-- the active rows. A clear keeps the row at level 'none' with what was
-- cleared in last_level, so graph_overview can still show the last wrap-up.
CREATE TABLE IF NOT EXISTS engagement_wrapup (
    id               BIGSERIAL UNIQUE,
    exploration_id   BIGINT NOT NULL REFERENCES explorations(id) ON DELETE CASCADE,
    limit_window     TEXT NOT NULL CHECK (limit_window IN ('five_hour','seven_day','spend','budget','manual')),
    level            TEXT NOT NULL DEFAULT 'none' CHECK (level IN ('none','soft','hard')),
    reason           TEXT NOT NULL DEFAULT '',
    source           TEXT NOT NULL DEFAULT '',
    by_agent         BOOLEAN NOT NULL DEFAULT false,
    utilization      DOUBLE PRECISION CHECK (utilization BETWEEN 0 AND 1),
    resets_at        TIMESTAMPTZ,
    expires_at       TIMESTAMPTZ,
    set_at           TIMESTAMPTZ,
    signaled_at      TIMESTAMPTZ,
    cleared_at       TIMESTAMPTZ,
    cleared_by       TEXT NOT NULL DEFAULT '',
    last_level       TEXT NOT NULL DEFAULT '' CHECK (last_level IN ('','soft','hard')),
    suppressed_until TIMESTAMPTZ,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (exploration_id, limit_window)
);
