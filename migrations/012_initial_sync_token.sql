-- 012: keep each calendar's creation sync token valid.
--
-- A client that syncs a calendar before any change is logged gets the calendar's creation token.
-- That token is not in sync_changes, so after the first change it matched nothing and the client
-- got DAV:valid-sync-token (a full resync). calendars.initial_sync_token keeps the creation token,
-- and GetSyncChanges treats it as "from the beginning" (every logged change of the calendar).
--
-- Calendars with no logged change still carry their creation token: it is copied over. For older
-- calendars that already have changes the creation token is gone, so theirs stays empty.
--
-- Idempotent.

ALTER TABLE calendars ADD COLUMN IF NOT EXISTS initial_sync_token VARCHAR(256) NOT NULL DEFAULT '';

UPDATE calendars c
SET initial_sync_token = c.sync_token
WHERE c.initial_sync_token = ''
  AND c.sync_token <> ''
  AND NOT EXISTS (SELECT 1 FROM sync_changes sc WHERE sc.calendar_id = c.id);
