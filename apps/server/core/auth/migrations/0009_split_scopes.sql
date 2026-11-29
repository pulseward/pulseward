-- security.alerts.manage and tenancy.projects.delete were split off security.settings.manage and
-- tenancy.projects.manage: tokens naming the old permission as a scope keep what it allowed
-- (patterns such as security.* cover the new keys already).
UPDATE auth.api_tokens SET scopes = array_append(scopes, 'security.alerts.manage')
WHERE 'security.settings.manage' = ANY (scopes) AND NOT 'security.alerts.manage' = ANY (scopes);
UPDATE auth.api_tokens SET scopes = array_append(scopes, 'tenancy.projects.delete')
WHERE 'tenancy.projects.manage' = ANY (scopes) AND NOT 'tenancy.projects.delete' = ANY (scopes);
