-- Who caused an org notification (the principal at send time); NULL for account items and system
-- events. No foreign key: a deleted user still shows as a former member.
ALTER TABLE notifications.items ADD COLUMN actor_id uuid;
