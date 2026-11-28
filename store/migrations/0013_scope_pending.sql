-- An agent's scope entry that would widen an already restricted scope is
-- stored pending: listed for the operator to approve, but not enforced.
-- With the agent scope auto-approve opt-in, it is enforced at once and
-- marked auto_approved instead. Existing entries stay enforced.
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS pending BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE company_scope ADD COLUMN IF NOT EXISTS pending BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS auto_approved BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE company_scope ADD COLUMN IF NOT EXISTS auto_approved BOOLEAN NOT NULL DEFAULT false;
-- updated_at lets list_changes report approvals as well as new entries.
ALTER TABLE task_scope ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ;
UPDATE task_scope SET updated_at = created_at WHERE updated_at IS NULL;
ALTER TABLE task_scope ALTER COLUMN updated_at SET DEFAULT now(), ALTER COLUMN updated_at SET NOT NULL;
ALTER TABLE company_scope ADD COLUMN IF NOT EXISTS updated_at TIMESTAMPTZ;
UPDATE company_scope SET updated_at = created_at WHERE updated_at IS NULL;
ALTER TABLE company_scope ALTER COLUMN updated_at SET DEFAULT now(), ALTER COLUMN updated_at SET NOT NULL;
