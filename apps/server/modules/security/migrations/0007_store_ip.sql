-- Raw IPs in events: on by default per project; off stores only the keyed hash (and clears the
-- project's stored IPs when switched off). PULSEWARD_SECURITY_STORE_IP=false turns it off instance-wide.
ALTER TABLE security.policies ADD COLUMN store_ip boolean NOT NULL DEFAULT true;
