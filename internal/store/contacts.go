package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/enjoys-in/cal-dev/internal/models"
	"github.com/enjoys-in/cal-dev/internal/vcard"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Contacts (migration 016): address books and the vCards in them, for CardDAV and JMAP
// Contacts. tenant_id == user_id == the account id, as for calendars. Every contact write is
// logged by a trigger in contact_changes, which renews the address book's ctag and sync token.

// ErrContactUIDExists: another contact in the address book already has this UID.
var ErrContactUIDExists = errors.New("store: a contact with this UID already exists in the address book")

// DefaultAddressBookName is the name of the address book every account gets.
const DefaultAddressBookName = "Contacts"

const addressBookColumns = `id, tenant_id, user_id, name, description, sort_order, ctag, sync_token,
	initial_sync_token, is_default, created_at, updated_at`

func scanAddressBook(row interface{ Scan(...any) error }) (*models.AddressBook, error) {
	var b models.AddressBook
	err := row.Scan(&b.ID, &b.TenantID, &b.UserID, &b.Name, &b.Description, &b.SortOrder, &b.CTag,
		&b.SyncToken, &b.InitialSyncToken, &b.IsDefault, &b.CreatedAt, &b.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &b, nil
}

// newSyncToken is a fresh address-book sync token: the public URL's /sync/ prefix (which the
// change-log trigger keeps) plus random hex.
func (s *Store) newSyncToken() string {
	return models.SyncTokenPrefix(s.publicURL) + newCTag()
}

// newCTag is a random hex ctag.
func newCTag() string {
	sum := sha256.Sum256([]byte(uuid.NewString()))
	return hex.EncodeToString(sum[:])
}

// CreateAddressBook adds an address book. ID, CTag and the sync tokens are set when empty.
func (s *Store) CreateAddressBook(ctx context.Context, b *models.AddressBook) error {
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	if b.SyncToken == "" {
		b.SyncToken = s.newSyncToken()
	}
	if b.CTag == "" {
		b.CTag = newCTag()
	}
	b.InitialSyncToken = b.SyncToken
	return s.db.QueryRowContext(ctx, `
		INSERT INTO address_books (id, tenant_id, user_id, name, description, sort_order, ctag, sync_token,
			initial_sync_token, is_default)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		RETURNING created_at, updated_at`,
		b.ID, b.TenantID, b.UserID, b.Name, b.Description, b.SortOrder, b.CTag, b.SyncToken,
		b.InitialSyncToken, b.IsDefault).Scan(&b.CreatedAt, &b.UpdatedAt)
}

// GetAddressBook returns an address book of the tenant, nil when there is none.
func (s *Store) GetAddressBook(ctx context.Context, tenantID int, id string) (*models.AddressBook, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil
	}
	b, err := scanAddressBook(s.db.QueryRowContext(ctx,
		`SELECT `+addressBookColumns+` FROM address_books WHERE tenant_id = $1 AND id = $2`, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return b, err
}

// GetAddressBooksByUser lists a user's address books, default first.
func (s *Store) GetAddressBooksByUser(ctx context.Context, tenantID, userID int) ([]*models.AddressBook, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+addressBookColumns+` FROM address_books
		WHERE tenant_id = $1 AND user_id = $2 ORDER BY is_default DESC, sort_order, created_at`, tenantID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*models.AddressBook{}
	for rows.Next() {
		b, err := scanAddressBook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// EnsureDefaultAddressBook returns the user's default address book, creating "Contacts" when the
// user has no address book yet. A user who has address books but none marked default gets the
// first one.
func (s *Store) EnsureDefaultAddressBook(ctx context.Context, tenantID, userID int) (*models.AddressBook, error) {
	books, err := s.GetAddressBooksByUser(ctx, tenantID, userID)
	if err != nil {
		return nil, err
	}
	if len(books) > 0 {
		return books[0], nil
	}
	// Serialise per user so two first requests do not both create one.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(6003, $1)`, userID); err != nil {
		return nil, err
	}
	b, err := scanAddressBook(tx.QueryRowContext(ctx, `SELECT `+addressBookColumns+` FROM address_books
		WHERE tenant_id = $1 AND user_id = $2 ORDER BY is_default DESC, sort_order, created_at LIMIT 1`, tenantID, userID))
	if err == nil {
		return b, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	b = &models.AddressBook{ID: uuid.NewString(), TenantID: tenantID, UserID: userID, Name: DefaultAddressBookName,
		IsDefault: true, SyncToken: s.newSyncToken(), CTag: newCTag()}
	b.InitialSyncToken = b.SyncToken
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO address_books (id, tenant_id, user_id, name, description, sort_order, ctag, sync_token,
			initial_sync_token, is_default)
		VALUES ($1, $2, $3, $4, '', 0, $5, $6, $6, TRUE)
		RETURNING created_at, updated_at`,
		b.ID, tenantID, userID, b.Name, b.CTag, b.SyncToken).Scan(&b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	if s.starter.Enabled() {
		if err := s.addStarterContact(ctx, tx, b); err != nil {
			return nil, err
		}
		// the contact's change-log trigger renewed both
		if err := tx.QueryRowContext(ctx, `SELECT ctag, sync_token FROM address_books WHERE id = $1`, b.ID).
			Scan(&b.CTag, &b.SyncToken); err != nil {
			return nil, err
		}
	}
	return b, tx.Commit()
}

// SetStarterContact sets the contact every new default address book starts with
// (DEFAULT_CONTACT_*; the zero value: none). Call it once at startup, before serving.
func (s *Store) SetStarterContact(c vcard.Starter) { s.starter = c }

// addStarterContact puts the starter contact in a new default address book, in its transaction.
func (s *Store) addStarterContact(ctx context.Context, tx *sql.Tx, b *models.AddressBook) error {
	id := uuid.NewString()
	raw, err := vcard.StarterCard(s.starter, "urn:uuid:"+id)
	if err != nil {
		return err
	}
	_, info, err := vcard.Parse(raw)
	if err != nil {
		return fmt.Errorf("starter contact: %w", err)
	}
	if info.Emails == nil {
		info.Emails = []string{}
	}
	if info.Phones == nil {
		info.Phones = []string{}
	}
	_, err = tx.ExecContext(ctx, `
		INSERT INTO contacts (id, tenant_id, user_id, address_book_id, uid, resource_name, full_name, organization,
			emails, phones, etag, raw_vcard, size_bytes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		id, b.TenantID, b.UserID, b.ID, info.UID, id, info.FullName, info.Organization,
		pq.Array(info.Emails), pq.Array(info.Phones), ContactETag(string(raw)), string(raw), len(raw))
	return err
}

// UpdateAddressBook saves name, description, sort order and the default flag. Making one address
// book the default clears the flag on the user's others.
func (s *Store) UpdateAddressBook(ctx context.Context, b *models.AddressBook) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if b.IsDefault {
		if _, err := tx.ExecContext(ctx, `UPDATE address_books SET is_default = FALSE
			WHERE tenant_id = $1 AND user_id = $2 AND id <> $3 AND is_default`, b.TenantID, b.UserID, b.ID); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE address_books SET name = $3, description = $4, sort_order = $5, is_default = $6
		WHERE tenant_id = $1 AND id = $2`, b.TenantID, b.ID, b.Name, b.Description, b.SortOrder, b.IsDefault)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

// DeleteAddressBook deletes an address book and its contacts. False when there was none.
func (s *Store) DeleteAddressBook(ctx context.Context, tenantID int, id string) (bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM address_books WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ----- contacts ----------------------------------------------------------------------------

const contactColumns = `id, tenant_id, user_id, address_book_id, uid, resource_name, full_name, organization,
	emails, phones, etag, raw_vcard, size_bytes, created_at, updated_at`

func scanContact(row interface{ Scan(...any) error }) (*models.Contact, error) {
	var c models.Contact
	err := row.Scan(&c.ID, &c.TenantID, &c.UserID, &c.AddressBookID, &c.UID, &c.ResourceName, &c.FullName,
		&c.Organization, pq.Array(&c.Emails), pq.Array(&c.Phones), &c.ETag, &c.RawVCard, &c.SizeBytes,
		&c.CreatedAt, &c.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if c.Emails == nil {
		c.Emails = []string{}
	}
	if c.Phones == nil {
		c.Phones = []string{}
	}
	return &c, nil
}

// ContactETag is the ETag of a stored card: a quoted SHA-256 of its bytes.
func ContactETag(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// PutContact creates or replaces the contact named c.ResourceName in c.AddressBookID. ETag and
// SizeBytes are computed from RawVCard; ID is kept for an existing contact (created = false) and
// set for a new one. ErrContactUIDExists when another resource in the book has c.UID.
func (s *Store) PutContact(ctx context.Context, c *models.Contact) (created bool, err error) {
	c.ETag = ContactETag(c.RawVCard)
	c.SizeBytes = len(c.RawVCard)
	if c.Emails == nil {
		c.Emails = []string{}
	}
	if c.Phones == nil {
		c.Phones = []string{}
	}
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	var inserted bool
	err = s.db.QueryRowContext(ctx, `
		INSERT INTO contacts (id, tenant_id, user_id, address_book_id, uid, resource_name, full_name, organization,
			emails, phones, etag, raw_vcard, size_bytes)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
		ON CONFLICT ON CONSTRAINT caldev_contacts_resource_key DO UPDATE SET
			uid = EXCLUDED.uid, full_name = EXCLUDED.full_name, organization = EXCLUDED.organization,
			emails = EXCLUDED.emails, phones = EXCLUDED.phones, etag = EXCLUDED.etag,
			raw_vcard = EXCLUDED.raw_vcard, size_bytes = EXCLUDED.size_bytes
		RETURNING id, (xmax = 0), created_at, updated_at`,
		c.ID, c.TenantID, c.UserID, c.AddressBookID, c.UID, c.ResourceName, c.FullName, c.Organization,
		pq.Array(c.Emails), pq.Array(c.Phones), c.ETag, c.RawVCard, c.SizeBytes).
		Scan(&c.ID, &inserted, &c.CreatedAt, &c.UpdatedAt)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" && pqErr.Constraint == "caldev_contacts_uid_key" {
		return false, ErrContactUIDExists
	}
	return inserted, err
}

// GetContact returns the contact stored under resourceName in an address book, nil when none.
func (s *Store) GetContact(ctx context.Context, tenantID int, bookID, resourceName string) (*models.Contact, error) {
	if _, err := uuid.Parse(bookID); err != nil {
		return nil, nil
	}
	c, err := scanContact(s.db.QueryRowContext(ctx, `SELECT `+contactColumns+` FROM contacts
		WHERE tenant_id = $1 AND address_book_id = $2 AND resource_name = $3`, tenantID, bookID, resourceName))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// GetContactByUID returns the contact with this UID in an address book, nil when none.
func (s *Store) GetContactByUID(ctx context.Context, tenantID int, bookID, uid string) (*models.Contact, error) {
	if _, err := uuid.Parse(bookID); err != nil {
		return nil, nil
	}
	c, err := scanContact(s.db.QueryRowContext(ctx, `SELECT `+contactColumns+` FROM contacts
		WHERE tenant_id = $1 AND address_book_id = $2 AND uid = $3`, tenantID, bookID, uid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// GetContactByID returns a contact of the tenant by id, nil when none.
func (s *Store) GetContactByID(ctx context.Context, tenantID int, id string) (*models.Contact, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil
	}
	c, err := scanContact(s.db.QueryRowContext(ctx, `SELECT `+contactColumns+` FROM contacts
		WHERE tenant_id = $1 AND id = $2`, tenantID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return c, err
}

// GetContactsByIDs returns the tenant's contacts with these ids (unknown and malformed ids are
// left out), in no particular order.
func (s *Store) GetContactsByIDs(ctx context.Context, tenantID int, ids []string) ([]*models.Contact, error) {
	valid := make([]string, 0, len(ids))
	for _, id := range ids {
		if _, err := uuid.Parse(id); err == nil {
			valid = append(valid, id)
		}
	}
	if len(valid) == 0 {
		return []*models.Contact{}, nil
	}
	return s.queryContactRows(ctx, `SELECT `+contactColumns+` FROM contacts
		WHERE tenant_id = $1 AND id = ANY($2::uuid[])`, tenantID, pq.Array(valid))
}

// ListContacts returns every contact of an address book, by display name.
func (s *Store) ListContacts(ctx context.Context, tenantID int, bookID string) ([]*models.Contact, error) {
	if _, err := uuid.Parse(bookID); err != nil {
		return []*models.Contact{}, nil
	}
	return s.queryContactRows(ctx, `SELECT `+contactColumns+` FROM contacts
		WHERE tenant_id = $1 AND address_book_id = $2 ORDER BY lower(full_name), uid`, tenantID, bookID)
}

func (s *Store) queryContactRows(ctx context.Context, q string, args ...any) ([]*models.Contact, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*models.Contact{}
	for rows.Next() {
		c, err := scanContact(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteContact deletes the contact stored under resourceName. False when there was none.
func (s *Store) DeleteContact(ctx context.Context, tenantID int, bookID, resourceName string) (bool, error) {
	if _, err := uuid.Parse(bookID); err != nil {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM contacts WHERE tenant_id = $1 AND address_book_id = $2 AND resource_name = $3`,
		tenantID, bookID, resourceName)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// DeleteContactByID deletes a contact of the tenant. False when there was none.
func (s *Store) DeleteContactByID(ctx context.Context, tenantID int, id string) (bool, error) {
	if _, err := uuid.Parse(id); err != nil {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM contacts WHERE tenant_id = $1 AND id = $2`, tenantID, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// MoveContact moves a contact to another address book of the same tenant, keeping its id.
// ErrContactUIDExists when the target already has its UID or resource name.
func (s *Store) MoveContact(ctx context.Context, tenantID int, id, newBookID string) error {
	if _, err := uuid.Parse(id); err != nil {
		return sql.ErrNoRows
	}
	if b, err := s.GetAddressBook(ctx, tenantID, newBookID); err != nil {
		return err
	} else if b == nil {
		return sql.ErrNoRows
	}
	res, err := s.db.ExecContext(ctx, `UPDATE contacts SET address_book_id = $3 WHERE tenant_id = $1 AND id = $2`,
		tenantID, id, newBookID)
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		return ErrContactUIDExists
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ContactQuery filters a user's contacts. Empty fields do not filter.
type ContactQuery struct {
	TenantID      int
	UserID        int
	AddressBookID string // only this address book
	Text          string // part of the name, organization, an email or a phone number (case-insensitive)
	Email         string // exactly this email (case-insensitive)
	Limit         int    // default 100, at most 1000
	Offset        int
}

// QueryContacts returns the matching contacts by display name, and how many match in all.
func (s *Store) QueryContacts(ctx context.Context, q ContactQuery) ([]*models.Contact, int, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 100
	}
	if q.Offset < 0 {
		q.Offset = 0
	}
	where := []string{"tenant_id = $1", "user_id = $2"}
	args := []any{q.TenantID, q.UserID}
	if q.AddressBookID != "" {
		if _, err := uuid.Parse(q.AddressBookID); err != nil {
			return []*models.Contact{}, 0, nil
		}
		args = append(args, q.AddressBookID)
		where = append(where, fmt.Sprintf("address_book_id = $%d", len(args)))
	}
	if t := strings.ToLower(strings.TrimSpace(q.Text)); t != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(t) + "%"
		args = append(args, like)
		n := len(args)
		where = append(where, fmt.Sprintf(`(lower(full_name) LIKE $%d ESCAPE '\' OR lower(organization) LIKE $%d ESCAPE '\'
			OR EXISTS (SELECT 1 FROM unnest(emails) e WHERE e LIKE $%d ESCAPE '\')
			OR EXISTS (SELECT 1 FROM unnest(phones) p WHERE lower(p) LIKE $%d ESCAPE '\'))`, n, n, n, n))
	}
	if e := strings.ToLower(strings.TrimSpace(q.Email)); e != "" {
		args = append(args, e)
		where = append(where, fmt.Sprintf("emails @> ARRAY[$%d]::text[]", len(args)))
	}
	cond := strings.Join(where, " AND ")
	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM contacts WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, q.Limit, q.Offset)
	list, err := s.queryContactRows(ctx, `SELECT `+contactColumns+` FROM contacts WHERE `+cond+
		fmt.Sprintf(` ORDER BY lower(full_name), uid LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	return list, total, err
}

// ----- sync --------------------------------------------------------------------------------

// GetContactSyncChanges returns an address book's changes after syncToken, oldest first. An
// empty token, the book's creation token or its current token with nothing logged mean from the
// beginning. sql.ErrNoRows for a token the book never had (RFC 6578 valid-sync-token).
func (s *Store) GetContactSyncChanges(ctx context.Context, tenantID int, bookID, syncToken string) ([]*models.ContactChange, error) {
	if _, err := uuid.Parse(bookID); err != nil {
		return nil, sql.ErrNoRows
	}
	// The change rows of a deleted address book are kept (for JMAP), so its tokens must be refused
	// here rather than found in the log.
	var exists bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM address_books WHERE tenant_id = $1 AND id = $2)`,
		tenantID, bookID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, sql.ErrNoRows
	}
	var since sql.NullInt64
	since.Valid = syncToken == ""
	if syncToken != "" {
		err := s.db.QueryRowContext(ctx, `SELECT COALESCE(
			(SELECT id FROM contact_changes WHERE tenant_id = $1 AND address_book_id = $2 AND sync_token = $3 LIMIT 1),
			(SELECT 0 FROM address_books WHERE tenant_id = $1 AND id = $2
				AND (sync_token = $3 OR initial_sync_token = $3)))`,
			tenantID, bookID, syncToken).Scan(&since)
		if err != nil {
			return nil, err
		}
	}
	if !since.Valid {
		return nil, sql.ErrNoRows
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, address_book_id, COALESCE(contact_id::text, ''), contact_uid,
			resource_name, change_type, sync_token, changed_at
		FROM contact_changes WHERE tenant_id = $1 AND address_book_id = $2 AND id > $3 ORDER BY id`,
		tenantID, bookID, since.Int64)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*models.ContactChange{}
	for rows.Next() {
		var ch models.ContactChange
		if err := rows.Scan(&ch.ID, &ch.AddressBookID, &ch.ContactID, &ch.ContactUID, &ch.ResourceName,
			&ch.ChangeType, &ch.SyncToken, &ch.ChangedAt); err != nil {
			return nil, err
		}
		out = append(out, &ch)
	}
	return out, rows.Err()
}

// ContactChanges is the JMAP ContactCard/changes answer: contact ids by what happened to them.
type ContactChanges struct {
	Created, Updated, Destroyed []string
	NewState                    string
	HasMore                     bool
}

// GetContactState is the JMAP ContactCard state: the newest contact change id ("0" when none).
func (s *Store) GetContactState(ctx context.Context, tenantID int) (string, error) {
	var maxID sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MAX(id) FROM contact_changes WHERE tenant_id = $1`, tenantID).Scan(&maxID); err != nil {
		return "", err
	}
	if !maxID.Valid {
		return "0", nil
	}
	return strconv.FormatInt(maxID.Int64, 10), nil
}

// GetContactChangesSince folds the contact changes after sinceState (a GetContactState value)
// into created / updated / destroyed ids. maxChanges > 0 stops after that many log entries
// (HasMore; NewState is then the last entry read). An unparsable state is an error.
func (s *Store) GetContactChangesSince(ctx context.Context, tenantID int, sinceState string, maxChanges int) (*ContactChanges, error) {
	since, err := strconv.ParseInt(sinceState, 10, 64)
	if err != nil || since < 0 {
		return nil, fmt.Errorf("invalid state: %s", sinceState)
	}
	q := `SELECT id, COALESCE(contact_id::text, ''), change_type FROM contact_changes
		WHERE tenant_id = $1 AND id > $2 ORDER BY id`
	args := []any{tenantID, since}
	if maxChanges > 0 {
		q += ` LIMIT $3`
		args = append(args, maxChanges+1)
	}
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	created, updated, destroyed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var order []string
	seen := map[string]bool{}
	last, n := since, 0
	out := &ContactChanges{}
	for rows.Next() {
		var id int64
		var cid, typ string
		if err := rows.Scan(&id, &cid, &typ); err != nil {
			return nil, err
		}
		if maxChanges > 0 && n == maxChanges {
			out.HasMore = true
			break
		}
		n++
		last = id
		if cid == "" {
			continue
		}
		if !seen[cid] {
			seen[cid] = true
			order = append(order, cid)
		}
		switch typ {
		case "created":
			if destroyed[cid] { // deleted then created again under the same id: a move
				delete(destroyed, cid)
				updated[cid] = true
				continue
			}
			created[cid] = true
		case "modified":
			if !created[cid] {
				updated[cid] = true
			}
		case "deleted":
			if created[cid] { // created and deleted since: the client never saw it
				delete(created, cid)
				continue
			}
			delete(updated, cid)
			destroyed[cid] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out.Created, out.Updated, out.Destroyed = []string{}, []string{}, []string{}
	for _, id := range order {
		switch {
		case created[id]:
			out.Created = append(out.Created, id)
		case updated[id]:
			out.Updated = append(out.Updated, id)
		case destroyed[id]:
			out.Destroyed = append(out.Destroyed, id)
		}
	}
	out.NewState = strconv.FormatInt(last, 10)
	return out, nil
}
