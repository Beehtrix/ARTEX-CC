-- One wrap-up row per engagement, shared by every server process on the
-- database. A clear keeps the row at level 'none' with what was cleared in
-- last_level, so graph_overview can still show the last wrap-up.
CREATE TABLE IF NOT EXISTS engagement_wrapup (
    exploration_id BIGINT PRIMARY KEY REFERENCES explorations(id) ON DELETE CASCADE,
    level          TEXT NOT NULL DEFAULT 'none' CHECK (level IN ('none','soft','hard')),
    reason         TEXT NOT NULL DEFAULT '',
    source         TEXT NOT NULL DEFAULT '',
    limit_window   TEXT NOT NULL DEFAULT 'manual' CHECK (limit_window IN ('five_hour','seven_day','spend','budget','manual')),
    utilization    DOUBLE PRECISION,
    resets_at      TIMESTAMPTZ,
    set_at         TIMESTAMPTZ,
    cleared_at     TIMESTAMPTZ,
    cleared_by     TEXT NOT NULL DEFAULT '',
    last_level     TEXT NOT NULL DEFAULT '' CHECK (last_level IN ('','soft','hard')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
