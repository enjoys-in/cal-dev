-- 016: contacts. Address books and vCards for CardDAV (RFC 6352) and JMAP Contacts (RFC 9610).
-- CalDev keeps its own contacts in every mode. Same design as calendars: a trigger logs every
-- contact write in contact_changes and renews the address book's ctag and sync token.

-- Address books (CardDAV collections, JMAP AddressBook) (016)
CREATE TABLE IF NOT EXISTS address_books (
    id                 UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    tenant_id          INTEGER NOT NULL, -- references mail_accounts(id)
    user_id            INTEGER NOT NULL, -- references mail_accounts(id)
    name               VARCHAR(512) NOT NULL,
    description        TEXT NOT NULL DEFAULT '',
    sort_order         INT NOT NULL DEFAULT 0,
    ctag               VARCHAR(128) NOT NULL DEFAULT '',
    sync_token         VARCHAR(256) NOT NULL DEFAULT '',
    initial_sync_token VARCHAR(256) NOT NULL DEFAULT '', -- creation token, valid as "from the beginning"
    is_default         BOOLEAN NOT NULL DEFAULT FALSE,
    created_at         TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_caldev_address_books_user ON address_books(tenant_id, user_id);

-- Contacts: one vCard each (016). resource_name is the CardDAV file name ("<name>.vcf"), which
-- clients choose and need not equal the UID.
CREATE TABLE IF NOT EXISTS contacts (
    id              UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    tenant_id       INTEGER NOT NULL, -- references mail_accounts(id)
    user_id         INTEGER NOT NULL, -- references mail_accounts(id)
    address_book_id UUID NOT NULL REFERENCES address_books(id) ON DELETE CASCADE,
    uid             VARCHAR(512) NOT NULL,
    resource_name   VARCHAR(512) NOT NULL,
    full_name       VARCHAR(1024) NOT NULL DEFAULT '',
    organization    VARCHAR(1024) NOT NULL DEFAULT '',
    emails          TEXT[] NOT NULL DEFAULT '{}', -- lower case, for search and invitations
    phones          TEXT[] NOT NULL DEFAULT '{}',
    etag            VARCHAR(128) NOT NULL,
    raw_vcard       TEXT NOT NULL,
    size_bytes      INT NOT NULL DEFAULT 0,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT caldev_contacts_uid_key UNIQUE (address_book_id, uid),
    CONSTRAINT caldev_contacts_resource_key UNIQUE (address_book_id, resource_name)
);
CREATE INDEX IF NOT EXISTS idx_caldev_contacts_user ON contacts(tenant_id, user_id);
CREATE INDEX IF NOT EXISTS idx_caldev_contacts_emails ON contacts USING GIN (emails);

-- Contact change log: CardDAV sync-collection and JMAP ContactCard/changes (016)
CREATE TABLE IF NOT EXISTS contact_changes (
    id              BIGSERIAL PRIMARY KEY,
    tenant_id       INTEGER NOT NULL, -- references mail_accounts(id)
    -- no foreign key: the rows of a deleted address book's contacts must outlive it, so JMAP
    -- ContactCard/changes still reports those contacts destroyed
    address_book_id UUID NOT NULL,
    contact_id      UUID,
    contact_uid     VARCHAR(512) NOT NULL,
    resource_name   VARCHAR(512) NOT NULL,
    change_type     VARCHAR(16) NOT NULL, -- 'created', 'modified', 'deleted'
    sync_token      VARCHAR(256) NOT NULL,
    changed_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_caldev_contact_changes_book ON contact_changes(address_book_id, id);
CREATE INDEX IF NOT EXISTS idx_caldev_contact_changes_tenant ON contact_changes(tenant_id, id);

-- Contacts (016): every contact write logs a change and gives its address book a new ctag and
-- sync token, like events do for calendars. The per-tenant advisory lock (key 6005) orders a
-- tenant's change ids by commit, so the JMAP ContactCard state can be MAX(id).
CREATE OR REPLACE FUNCTION caldev_log_contact_change(
    p_tenant INTEGER, p_book UUID, p_uid TEXT, p_resource TEXT, p_contact UUID, p_change TEXT)
RETURNS void AS $$
DECLARE
    tok TEXT;
BEGIN
    UPDATE address_books
    SET ctag = encode(digest(uuid_generate_v4()::text, 'sha256'), 'hex'),
        sync_token = COALESCE(substring(sync_token from '^(.*/)'), 'http://cal.example.com/sync/')
                     || encode(digest(NOW()::text || uuid_generate_v4()::text, 'sha256'), 'hex')
    WHERE id = p_book
    RETURNING sync_token INTO tok;

    IF NOT FOUND THEN
        -- The address book itself is being deleted (cascade): nothing is left to sync over
        -- CardDAV, but JMAP ContactCard/changes (per tenant) must still see the contact go.
        tok := '';
    END IF;

    INSERT INTO contact_changes (tenant_id, address_book_id, contact_id, contact_uid, resource_name, change_type, sync_token)
    VALUES (p_tenant, p_book, p_contact, p_uid, p_resource, p_change, tok);
END;
$$ LANGUAGE plpgsql SET search_path = caldev, public;

CREATE OR REPLACE FUNCTION caldev_contacts_change()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(6005, COALESCE(NEW.tenant_id, OLD.tenant_id));

    IF TG_OP = 'INSERT' THEN
        PERFORM caldev_log_contact_change(NEW.tenant_id, NEW.address_book_id, NEW.uid, NEW.resource_name, NEW.id, 'created');
    ELSIF TG_OP = 'DELETE' THEN
        PERFORM caldev_log_contact_change(OLD.tenant_id, OLD.address_book_id, OLD.uid, OLD.resource_name, OLD.id, 'deleted');
    ELSIF OLD.address_book_id IS DISTINCT FROM NEW.address_book_id THEN
        PERFORM caldev_log_contact_change(OLD.tenant_id, OLD.address_book_id, OLD.uid, OLD.resource_name, OLD.id, 'deleted');
        PERFORM caldev_log_contact_change(NEW.tenant_id, NEW.address_book_id, NEW.uid, NEW.resource_name, NEW.id, 'created');
    ELSE
        PERFORM caldev_log_contact_change(NEW.tenant_id, NEW.address_book_id, NEW.uid, NEW.resource_name, NEW.id, 'modified');
    END IF;

    PERFORM pg_notify('caldev_changes', json_build_object('k', 'contact', 'u', COALESCE(NEW.user_id, OLD.user_id),
        't', COALESCE(NEW.tenant_id, OLD.tenant_id))::text);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql SET search_path = caldev, public;

-- JMAP "AddressBook" state: bumped when address book metadata changes, and realtime NOTIFY.
CREATE OR REPLACE FUNCTION caldev_address_book_state()
RETURNS TRIGGER AS $$
DECLARE
    t INTEGER;
    u INTEGER;
BEGIN
    IF TG_OP = 'DELETE' THEN
        t := OLD.tenant_id; u := OLD.user_id;
    ELSE
        t := NEW.tenant_id; u := NEW.user_id;
    END IF;

    INSERT INTO jmap_states (id, tenant_id, user_id, entity_type, state, updated_at)
    VALUES (uuid_generate_v4(), t, u, 'AddressBook',
            encode(digest(NOW()::text || uuid_generate_v4()::text, 'sha256'), 'hex'), NOW())
    ON CONFLICT (tenant_id, user_id, entity_type)
    DO UPDATE SET state = EXCLUDED.state, updated_at = NOW();

    PERFORM pg_notify('caldev_changes', json_build_object('k', 'address_book', 'u', u, 't', t)::text);
    RETURN NULL;
END;
$$ LANGUAGE plpgsql SET search_path = caldev, public;

-- Contacts (016)
CREATE OR REPLACE TRIGGER trg_caldev_address_books_updated_at BEFORE UPDATE ON address_books
    FOR EACH ROW EXECUTE FUNCTION caldev_update_updated_at_column();

CREATE OR REPLACE TRIGGER trg_caldev_contacts_updated_at BEFORE UPDATE ON contacts
    FOR EACH ROW EXECUTE FUNCTION caldev_update_updated_at_column();

CREATE OR REPLACE TRIGGER trg_caldev_contacts_change AFTER INSERT OR UPDATE OR DELETE ON contacts
    FOR EACH ROW EXECUTE FUNCTION caldev_contacts_change();

CREATE OR REPLACE TRIGGER trg_caldev_address_books_state_ins AFTER INSERT ON address_books
    FOR EACH ROW EXECUTE FUNCTION caldev_address_book_state();

CREATE OR REPLACE TRIGGER trg_caldev_address_books_state_upd AFTER UPDATE OF name, description, sort_order, is_default
    ON address_books FOR EACH ROW EXECUTE FUNCTION caldev_address_book_state();

CREATE OR REPLACE TRIGGER trg_caldev_address_books_state_del AFTER DELETE ON address_books
    FOR EACH ROW EXECUTE FUNCTION caldev_address_book_state();
