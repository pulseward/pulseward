-- security.alerts.manage and tenancy.projects.delete were split off security.settings.manage and
-- tenancy.projects.manage: individual grants of the old permission keep what they allowed.
INSERT INTO tenancy.grants (org_id, user_id, permission, project_id, granted_by, created_at)
SELECT org_id, user_id, CASE permission WHEN 'security.settings.manage' THEN 'security.alerts.manage' ELSE 'tenancy.projects.delete' END,
       project_id, granted_by, created_at
FROM tenancy.grants
WHERE permission IN ('security.settings.manage', 'tenancy.projects.manage')
ON CONFLICT DO NOTHING;
