-- 013: how each calendar sends its invitation, update, cancellation and RSVP emails.
--
--   auto   = the calendar's own SMTP server while it works, else the mail relay (accounts linked
--            to the host mail system), else the server-wide SMTP server (SMTP_HOST). The default:
--            existing calendars keep sending exactly as before.
--   smtp   = only the calendar's own SMTP server (calendar_smtp)
--   relay  = only the mail relay
--   system = only the server-wide SMTP server

ALTER TABLE calendars ADD COLUMN IF NOT EXISTS mail_delivery VARCHAR(16) NOT NULL DEFAULT 'auto';

DO $caldev$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conname = 'calendars_mail_delivery_check' AND conrelid = 'calendars'::regclass) THEN
        ALTER TABLE calendars ADD CONSTRAINT calendars_mail_delivery_check
            CHECK (mail_delivery IN ('auto', 'smtp', 'relay', 'system'));
    END IF;
END
$caldev$;
