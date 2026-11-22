-- How the session signed in ("password", "oauth:<provider>"); orgs may restrict it. '' = unknown
-- (sessions from before this migration): they fail any org restriction until the next sign-in.
ALTER TABLE auth.sessions ADD COLUMN method text NOT NULL DEFAULT '';
