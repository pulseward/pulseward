CREATE SCHEMA auth;

-- Other modules may reference auth.users(id); they read profiles through kernel.Directory.
CREATE TABLE auth.users (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    email text NOT NULL,
    name text NOT NULL,
    avatar_url text,
    instance_admin boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX users_email_key ON auth.users (lower(email));
