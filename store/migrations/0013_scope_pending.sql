-- An agent's scope entry that would widen an already restricted scope is
-- stored pending: listed for the operator to approve, but not enforced.
-- Existing entries stay enforced.
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS pending BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE company_scope ADD COLUMN IF NOT EXISTS pending BOOLEAN NOT NULL DEFAULT false;
