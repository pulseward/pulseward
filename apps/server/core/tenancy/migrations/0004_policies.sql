-- Sign-in methods the org allows ("password", provider IDs such as "google"); empty = any.
ALTER TABLE tenancy.organizations ADD COLUMN allowed_sign_in text[] NOT NULL DEFAULT '{}';
-- Email domains invitations may go to; empty = any.
ALTER TABLE tenancy.organizations ADD COLUMN allowed_email_domains text[] NOT NULL DEFAULT '{}';
