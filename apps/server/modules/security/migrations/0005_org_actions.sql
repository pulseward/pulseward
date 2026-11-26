-- Org-wide actions: project_id NULL and org_id set. They apply to every project of the org,
-- including projects created later (the policy of a project merges them in).
ALTER TABLE security.actions ALTER COLUMN project_id DROP NOT NULL,
    ADD COLUMN org_id uuid REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    ADD CONSTRAINT actions_scope_check CHECK (num_nonnulls(project_id, org_id) = 1);
CREATE INDEX actions_org_idx ON security.actions (org_id, created_at DESC) WHERE org_id IS NOT NULL;

-- Version of the org-wide part of the policy; a project's served version is its own plus this one.
CREATE TABLE security.org_policies (
    org_id uuid PRIMARY KEY REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    version bigint NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);
