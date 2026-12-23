-- 011: sync tokens keep the calendar's own prefix.
--
-- The change-log trigger used to give every new sync token the placeholder prefix
-- http://cal.example.com/sync/. New calendars now get "<CALDEV_PUBLIC_URL>/sync/<uuid>" from the
-- server, and the trigger keeps whatever prefix (everything up to the last '/') the calendar's
-- current token has. Calendars created before this keep the placeholder prefix, so tokens clients
-- already hold stay valid (tokens are matched exactly). A calendar without a token falls back to
-- the placeholder prefix, as before.
--
-- Idempotent.

CREATE OR REPLACE FUNCTION caldev_log_event_change(
    p_tenant INTEGER, p_calendar UUID, p_uid TEXT, p_recurrence_id TEXT, p_event_id UUID, p_change TEXT)
RETURNS void AS $$
DECLARE
    tok TEXT;
BEGIN
    UPDATE calendars
    SET ctag = encode(digest(uuid_generate_v4()::text, 'sha256'), 'hex'),
        sync_token = COALESCE(substring(sync_token from '^(.*/)'), 'http://cal.example.com/sync/')
                     || encode(digest(NOW()::text || uuid_generate_v4()::text, 'sha256'), 'hex')
    WHERE id = p_calendar
    RETURNING sync_token INTO tok;

    IF NOT FOUND THEN
        RETURN; -- the calendar itself is being deleted (cascade): there is nothing left to sync
    END IF;

    INSERT INTO sync_changes (tenant_id, calendar_id, event_uid, recurrence_id, event_id, change_type, sync_token)
    VALUES (p_tenant, p_calendar, p_uid, COALESCE(p_recurrence_id, ''), p_event_id, p_change, tok);
END;
$$ LANGUAGE plpgsql;
