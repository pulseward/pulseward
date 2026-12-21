-- Who may see a published status page (access.go): everyone with the link, visitors who know its
-- password, or signed-in users who may see Uptime in the page's project. password_hash (argon2id) is
-- set only for access 'password'. org_id lets the members check run without the request naming the org.
ALTER TABLE uptime.status_pages
    ADD COLUMN access text NOT NULL DEFAULT 'public' CHECK (access IN ('public', 'password', 'members')),
    ADD COLUMN password_hash text NOT NULL DEFAULT '',
    ADD COLUMN org_id uuid REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    ADD CONSTRAINT status_pages_password_check CHECK ((access = 'password') = (password_hash <> ''));
UPDATE uptime.status_pages s SET org_id = p.org_id FROM tenancy.projects p WHERE p.id = s.project_id;
ALTER TABLE uptime.status_pages ALTER COLUMN org_id SET NOT NULL;
