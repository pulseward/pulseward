CREATE SCHEMA tenancy;

CREATE TABLE tenancy.organizations (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    slug text NOT NULL UNIQUE,
    name text NOT NULL,
    require_two_factor boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE tenancy.projects (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    slug text NOT NULL,
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (org_id, slug),
    UNIQUE (id, org_id) -- target of the grants FK: a project grant stays inside its org
);

CREATE TABLE tenancy.environments (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    slug text NOT NULL,
    name text NOT NULL,
    position int NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (project_id, slug)
);

CREATE TABLE tenancy.memberships (
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    role text NOT NULL CHECK (role IN ('viewer', 'member', 'admin', 'owner')),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, user_id)
);
CREATE INDEX memberships_user_idx ON tenancy.memberships (user_id);

-- Individually granted permissions on top of the role. project_id NULL = org-wide.
CREATE TABLE tenancy.grants (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL,
    user_id uuid NOT NULL,
    permission text NOT NULL,
    project_id uuid,
    granted_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (org_id, user_id) REFERENCES tenancy.memberships (org_id, user_id) ON DELETE CASCADE,
    FOREIGN KEY (project_id, org_id) REFERENCES tenancy.projects (id, org_id) ON DELETE CASCADE,
    UNIQUE NULLS NOT DISTINCT (org_id, user_id, permission, project_id)
);

CREATE TABLE tenancy.invitations (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    email text NOT NULL,
    role text NOT NULL CHECK (role IN ('viewer', 'member', 'admin', 'owner')),
    token_hash bytea NOT NULL UNIQUE, -- SHA-256 of the token
    invited_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL DEFAULT now() + interval '7 days',
    accepted_at timestamptz
);
CREATE INDEX invitations_org_idx ON tenancy.invitations (org_id);

CREATE TABLE tenancy.api_keys (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    name text NOT NULL,
    prefix text NOT NULL, -- first characters, for display only
    key_hash bytea NOT NULL UNIQUE, -- SHA-256 of the key
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at timestamptz
);
CREATE INDEX api_keys_project_idx ON tenancy.api_keys (project_id);
