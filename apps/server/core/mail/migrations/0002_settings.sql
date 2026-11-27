-- The SMTP server set on the instance admin page (one row; none = email off). Ignored while
-- PULSEWARD_SMTP_HOST is set. password is AES-GCM sealed under the outbox key.
CREATE TABLE mail.settings (
    id boolean PRIMARY KEY DEFAULT true CHECK (id),
    host text NOT NULL,
    port integer NOT NULL,
    username text NOT NULL DEFAULT '',
    password bytea,
    from_addr text NOT NULL,
    tls text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
