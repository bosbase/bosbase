package mailsvc

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

const (
	domainsTable   = "_mail_domains"
	addressesTable = "_mail_addresses"
	messagesTable  = "_mail_messages"
	queueTable     = "_mail_queue"

	secretEncryptedPrefix = "enc:"
	secretPlainPrefix     = "plain:"

	// DefaultSelector is the DKIM selector of the generated keys.
	DefaultSelector = "bosbase"

	// Folders of a mailbox.
	FolderInbox = "inbox"
	FolderSent  = "sent"
	FolderSpam  = "spam"
	FolderTrash = "trash"
)

// Folders lists the folders of a mailbox.
var Folders = []string{FolderInbox, FolderSent, FolderSpam, FolderTrash}

// ErrNotFound is returned when a record doesn't exist.
var ErrNotFound = errors.New("not found")

// Domain is a mail domain handled by the server.
type Domain struct {
	Id          string `db:"id" json:"id"`
	Domain      string `db:"domain" json:"domain"`
	Selector    string `db:"selector" json:"selector"`
	DKIMPrivate string `db:"dkimPrivate" json:"-"`
	DKIMPublic  string `db:"dkimPublic" json:"dkimPublic"`
	Enabled     bool   `db:"enabled" json:"enabled"`
	Created     string `db:"created" json:"created"`
}

// Address is a mailbox address owned by a BosBase user.
type Address struct {
	Id              string `db:"id" json:"id"`
	Owner           string `db:"owner" json:"owner"`
	OwnerCollection string `db:"ownerCollection" json:"ownerCollection"`
	Address         string `db:"address" json:"address"`
	Name            string `db:"name" json:"name"`
	Created         string `db:"created" json:"created"`
}

// Attachment describes an attachment of a message.
type Attachment struct {
	Index       int    `json:"index"`
	Filename    string `json:"filename"`
	ContentType string `json:"contentType"`
	Size        int    `json:"size"`
	Inline      bool   `json:"inline,omitempty"`
	ContentID   string `json:"contentId,omitempty"`
}

// Message is a received or sent message of a mailbox.
type Message struct {
	Id          string       `json:"id"`
	Owner       string       `json:"owner"`
	Address     string       `json:"address"`
	Folder      string       `json:"folder"`
	Direction   string       `json:"direction"`
	MessageId   string       `json:"messageId"`
	InReplyTo   string       `json:"inReplyTo,omitempty"`
	From        string       `json:"from"`
	FromName    string       `json:"fromName,omitempty"`
	To          []string     `json:"to"`
	Cc          []string     `json:"cc,omitempty"`
	Subject     string       `json:"subject"`
	Snippet     string       `json:"snippet"`
	Text        string       `json:"text,omitempty"`
	HTML        string       `json:"html,omitempty"`
	Attachments []Attachment `json:"attachments"`
	Size        int64        `json:"size"`
	RawPath     string       `json:"-"`
	Read        bool         `json:"read"`
	Starred     bool         `json:"starred"`
	SPF         string       `json:"spf,omitempty"`
	DKIM        string       `json:"dkim,omitempty"`
	DMARC       string       `json:"dmarc,omitempty"`
	Date        string       `json:"date"`
	Created     string       `json:"created"`
}

type messageRow struct {
	Id          string `db:"id"`
	Owner       string `db:"owner"`
	Address     string `db:"address"`
	Folder      string `db:"folder"`
	Direction   string `db:"direction"`
	MessageId   string `db:"messageId"`
	InReplyTo   string `db:"inReplyTo"`
	FromAddr    string `db:"fromAddr"`
	FromName    string `db:"fromName"`
	ToAddrs     string `db:"toAddrs"`
	CcAddrs     string `db:"ccAddrs"`
	Subject     string `db:"subject"`
	Snippet     string `db:"snippet"`
	TextBody    string `db:"textBody"`
	HTMLBody    string `db:"htmlBody"`
	Attachments string `db:"attachments"`
	Size        int64  `db:"size"`
	RawPath     string `db:"rawPath"`
	Read        bool   `db:"read"`
	Starred     bool   `db:"starred"`
	SPF         string `db:"spf"`
	DKIM        string `db:"dkim"`
	DMARC       string `db:"dmarc"`
	Date        string `db:"date"`
	Created     string `db:"created"`
}

const messageColumns = `[[id]], [[owner]], [[address]], [[folder]], [[direction]], [[messageId]], [[inReplyTo]], [[fromAddr]], [[fromName]],
	[[toAddrs]]::text AS [[toAddrs]], [[ccAddrs]]::text AS [[ccAddrs]], [[subject]], [[snippet]], [[textBody]], [[htmlBody]],
	[[attachments]]::text AS [[attachments]], [[size]], [[rawPath]], [[read]], [[starred]], [[spf]], [[dkim]], [[dmarc]],
	[[date]]::text AS [[date]], [[created]]::text AS [[created]]`

func (r *messageRow) message(withBody bool) *Message {
	m := &Message{
		Id: r.Id, Owner: r.Owner, Address: r.Address, Folder: r.Folder, Direction: r.Direction,
		MessageId: r.MessageId, InReplyTo: r.InReplyTo, From: r.FromAddr, FromName: r.FromName,
		Subject: r.Subject, Snippet: r.Snippet, Size: r.Size, RawPath: r.RawPath, Read: r.Read, Starred: r.Starred,
		SPF: r.SPF, DKIM: r.DKIM, DMARC: r.DMARC, Date: r.Date, Created: r.Created,
		To: []string{}, Attachments: []Attachment{},
	}
	_ = json.Unmarshal([]byte(r.ToAddrs), &m.To)
	_ = json.Unmarshal([]byte(r.CcAddrs), &m.Cc)
	_ = json.Unmarshal([]byte(r.Attachments), &m.Attachments)
	if withBody {
		m.Text, m.HTML = r.TextBody, r.HTMLBody
	}
	return m
}

// QueueItem is an outgoing delivery.
type QueueItem struct {
	Id          string `db:"id" json:"id"`
	Owner       string `db:"owner" json:"owner"`
	MessageId   string `db:"messageId" json:"messageId"`
	Sender      string `db:"sender" json:"sender"`
	Recipient   string `db:"recipient" json:"recipient"`
	RawPath     string `db:"rawPath" json:"-"`
	Status      string `db:"status" json:"status"`
	Attempts    int    `db:"attempts" json:"attempts"`
	NextAttempt string `db:"nextAttempt" json:"nextAttempt"`
	LastError   string `db:"lastError" json:"lastError"`
	SentAt      string `db:"sentAt" json:"sentAt"`
	Created     string `db:"created" json:"created"`
	// Age is the number of seconds since the delivery was queued.
	Age int64 `db:"age" json:"-"`
}

const queueColumns = `[[id]], [[owner]], [[messageId]], [[sender]], [[recipient]], [[rawPath]], [[status]], [[attempts]],
	[[nextAttempt]]::text AS [[nextAttempt]], [[lastError]], COALESCE([[sentAt]]::text, '') AS [[sentAt]], [[created]]::text AS [[created]],
	EXTRACT(EPOCH FROM (NOW() - [[created]]))::bigint AS [[age]]`

// Store keeps the mail data in the app database and the raw messages on disk.
type Store struct {
	app core.App
	dir string
}

// NewStore creates the store. dir is the directory of the raw messages (default: <pb_data>/mail).
func NewStore(app core.App, dir string) *Store {
	if dir == "" {
		dir = filepath.Join(app.DataDir(), "mail")
	}
	return &Store{app: app, dir: dir}
}

// Dir returns the directory of the raw messages.
func (s *Store) Dir() string { return s.dir }

func (s *Store) db() dbx.Builder { return s.app.DB() }

// ---- secrets -------------------------------------------------------------------------------------------------

func (s *Store) encrypt(secret string) (string, error) {
	key := core.EncryptionKey(s.app)
	if key == "" {
		return secretPlainPrefix + secret, nil
	}
	enc, err := security.Encrypt([]byte(secret), key)
	if err != nil {
		return "", err
	}
	return secretEncryptedPrefix + enc, nil
}

func (s *Store) decrypt(stored string) (string, error) {
	switch {
	case strings.HasPrefix(stored, secretPlainPrefix):
		return strings.TrimPrefix(stored, secretPlainPrefix), nil
	case strings.HasPrefix(stored, secretEncryptedPrefix):
		key := core.EncryptionKey(s.app)
		if key == "" {
			return "", errors.New("the DKIM key is encrypted but the encryption key is missing or invalid")
		}
		dec, err := security.Decrypt(strings.TrimPrefix(stored, secretEncryptedPrefix), key)
		if err != nil {
			return "", fmt.Errorf("failed to decrypt the DKIM key: %w", err)
		}
		return string(dec), nil
	default:
		return stored, nil
	}
}

// ---- domains -------------------------------------------------------------------------------------------------

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// NormalizeDomain lowercases a domain name and validates it.
func NormalizeDomain(d string) (string, error) {
	d = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(d), ".")))
	if len(d) > 253 || !domainRe.MatchString(d) {
		return "", errors.New("invalid domain name")
	}
	return d, nil
}

// GenerateDKIMKey creates a 2048 bit RSA key: it returns the PKCS#8 private key and the public key
// (base64 DER) published in the DNS record.
func GenerateDKIMKey() (privatePEMBase64, publicBase64 string, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return "", "", err
	}
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(priv), base64.StdEncoding.EncodeToString(pub), nil
}

// CreateDomain registers a domain and generates its DKIM key.
func (s *Store) CreateDomain(domain string) (*Domain, error) {
	domain, err := NormalizeDomain(domain)
	if err != nil {
		return nil, err
	}
	priv, pub, err := GenerateDKIMKey()
	if err != nil {
		return nil, err
	}
	enc, err := s.encrypt(priv)
	if err != nil {
		return nil, err
	}
	d := &Domain{}
	err = s.db().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[domain]], [[selector]], [[dkimPrivate]], [[dkimPublic]])
		VALUES ({:domain}, {:selector}, {:priv}, {:pub})
		RETURNING [[id]], [[domain]], [[selector]], [[dkimPrivate]], [[dkimPublic]], [[enabled]], [[created]]::text AS [[created]]`, domainsTable)).
		Bind(dbx.Params{"domain": domain, "selector": DefaultSelector, "priv": enc, "pub": pub}).One(d)
	if err != nil {
		if strings.Contains(err.Error(), "idx__mail_domains_domain") || strings.Contains(err.Error(), "duplicate key") {
			return nil, errors.New("the domain is already registered")
		}
		return nil, err
	}
	return d, nil
}

// Domains lists the registered domains.
func (s *Store) Domains() ([]*Domain, error) {
	items := []*Domain{}
	err := s.db().NewQuery(fmt.Sprintf(
		"SELECT [[id]], [[domain]], [[selector]], [[dkimPrivate]], [[dkimPublic]], [[enabled]], [[created]]::text AS [[created]] FROM {{%s}} ORDER BY [[domain]]", domainsTable,
	)).All(&items)
	return items, err
}

// FindDomain returns an enabled or disabled domain by name.
func (s *Store) FindDomain(domain string) (*Domain, error) {
	d := &Domain{}
	err := s.db().NewQuery(fmt.Sprintf(
		"SELECT [[id]], [[domain]], [[selector]], [[dkimPrivate]], [[dkimPublic]], [[enabled]], [[created]]::text AS [[created]] FROM {{%s}} WHERE [[domain]] = {:d}", domainsTable,
	)).Bind(dbx.Params{"d": strings.ToLower(domain)}).One(d)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return d, err
}

// DeleteDomain removes a domain and its addresses (the messages are kept).
func (s *Store) DeleteDomain(domain string) error {
	d, err := s.FindDomain(domain)
	if err != nil {
		return err
	}
	if _, err := s.db().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[address]] LIKE {:like}", addressesTable)).
		Bind(dbx.Params{"like": "%@" + d.Domain}).Execute(); err != nil {
		return err
	}
	_, err = s.db().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[id]] = {:id}", domainsTable)).Bind(dbx.Params{"id": d.Id}).Execute()
	return err
}

// SetDomainEnabled enables or disables a domain.
func (s *Store) SetDomainEnabled(domain string, enabled bool) error {
	res, err := s.db().NewQuery(fmt.Sprintf("UPDATE {{%s}} SET [[enabled]] = {:e} WHERE [[domain]] = {:d}", domainsTable)).
		Bind(dbx.Params{"e": enabled, "d": strings.ToLower(domain)}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// PrivateKey returns the decrypted DKIM private key (base64 PKCS#8) of the domain.
func (s *Store) PrivateKey(d *Domain) (string, error) { return s.decrypt(d.DKIMPrivate) }

// ---- addresses -----------------------------------------------------------------------------------------------

var localPartRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9._+-]{0,62}[a-z0-9])?$`)

// NormalizeAddress validates a mailbox address and returns it in lowercase.
func NormalizeAddress(a string) (local, domain, full string, err error) {
	a = strings.ToLower(strings.TrimSpace(a))
	at := strings.LastIndex(a, "@")
	if at <= 0 {
		return "", "", "", errors.New("invalid address")
	}
	local, domain = a[:at], a[at+1:]
	if !localPartRe.MatchString(local) || strings.Contains(local, "..") {
		return "", "", "", errors.New("invalid local part: use letters, digits and . _ + - (max 64 characters)")
	}
	if domain, err = NormalizeDomain(domain); err != nil {
		return "", "", "", err
	}
	return local, domain, local + "@" + domain, nil
}

// ReservedMatcher decides which address names a regular user can't take. The names are compared after removing the
// dots, underscores and hyphens, the "+tag" and the trailing digits, so "adm.in", "Admin_2" and "admin+x" are all the
// name "admin". An entry is a name (exact), "word*" (starts with), "*word" (ends with) or "*word*" (contains).
type ReservedMatcher struct {
	exact, prefix, suffix, contains []string
}

func foldName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.Index(s, "+"); i > 0 {
		s = s[:i]
	}
	return strings.NewReplacer(".", "", "_", "", "-", "").Replace(s)
}

// NewReservedMatcher builds the matcher of a list of entries (the table _mail_reserved).
func NewReservedMatcher(entries []string) *ReservedMatcher {
	m := &ReservedMatcher{}
	for _, e := range entries {
		e = strings.ToLower(strings.TrimSpace(e))
		if i := strings.LastIndex(e, "@"); i >= 0 { // "admin@bosbase.com" works too
			e = e[:i]
		}
		pre, suf := strings.HasSuffix(e, "*"), strings.HasPrefix(e, "*")
		w := foldName(strings.Trim(e, "*"))
		switch {
		case w == "":
		case pre && suf:
			m.contains = append(m.contains, w)
		case pre:
			m.prefix = append(m.prefix, w)
		case suf:
			m.suffix = append(m.suffix, w)
		default:
			m.exact = append(m.exact, w)
		}
	}
	return m
}

// Reserved reports whether the local part of the address is on the list.
func (m *ReservedMatcher) Reserved(address string) bool {
	if !strings.Contains(address, "@") {
		address += "@example.com" // a bare name
	}
	local, _, _, err := NormalizeAddress(address)
	if err != nil {
		return false
	}
	f := foldName(local)
	for _, name := range []string{f, strings.TrimRight(f, "0123456789")} {
		if name == "" {
			continue
		}
		for _, w := range m.exact {
			if name == w {
				return true
			}
		}
		for _, w := range m.prefix {
			if strings.HasPrefix(name, w) {
				return true
			}
		}
		for _, w := range m.suffix {
			if strings.HasSuffix(name, w) {
				return true
			}
		}
		for _, w := range m.contains {
			if strings.Contains(name, w) {
				return true
			}
		}
	}
	return false
}

// ReservedName is an entry of the exclusion list: an address name regular users can't take.
type ReservedName struct {
	Id      string `db:"id" json:"id"`
	Pattern string `db:"pattern" json:"pattern"`
	Note    string `db:"note" json:"note"`
	Created string `db:"created" json:"created"`
}

const reservedTable = "_mail_reserved"

// ReservedNames lists the exclusion list.
func (s *Store) ReservedNames() ([]*ReservedName, error) {
	items := []*ReservedName{}
	err := s.db().NewQuery(fmt.Sprintf("SELECT [[id]], [[pattern]], [[note]], [[created]]::text AS [[created]] FROM {{%s}} ORDER BY [[pattern]]", reservedTable)).All(&items)
	return items, err
}

// AddReservedName adds an entry (a name, "word*", "*word" or "*word*"; an address such as admin@example.com gives
// its name). An entry that is already there is not added twice.
func (s *Store) AddReservedName(pattern, note string) (*ReservedName, error) {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if i := strings.LastIndex(pattern, "@"); i >= 0 {
		pattern = pattern[:i]
	}
	if len(pattern) > 64 || foldName(strings.Trim(pattern, "*")) == "" {
		return nil, errors.New("the pattern is a name, word*, *word or *word* (letters and digits, max 64 characters)")
	}
	if !regexp.MustCompile(`^\*?[a-z0-9][a-z0-9._+-]*\*?$`).MatchString(pattern) {
		return nil, errors.New("the pattern is a name, word*, *word or *word* (letters and digits, max 64 characters)")
	}
	if len(note) > 200 {
		return nil, errors.New("the note is too long (max 200 characters)")
	}
	r := &ReservedName{}
	err := s.db().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[pattern]], [[note]]) VALUES ({:p}, {:n})
		ON CONFLICT ([[pattern]]) DO UPDATE SET [[note]] = EXCLUDED.[[note]]
		RETURNING [[id]], [[pattern]], [[note]], [[created]]::text AS [[created]]`, reservedTable)).
		Bind(dbx.Params{"p": pattern, "n": strings.TrimSpace(note)}).One(r)
	return r, err
}

// DeleteReservedName removes an entry.
func (s *Store) DeleteReservedName(id string) error {
	res, err := s.db().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[id]] = {:i}", reservedTable)).Bind(dbx.Params{"i": id}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// IsReserved reports whether a regular user can't take the address name (see ReservedMatcher). The list is read
// from the table and cached for a few seconds (other nodes of a cluster see a change after that).
func (s *Service) IsReserved(address string) bool {
	s.reservedMu.Lock()
	if s.reserved == nil || time.Since(s.reservedAt) > 10*time.Second {
		if items, err := s.Store.ReservedNames(); err == nil {
			list := make([]string, len(items))
			for i, it := range items {
				list[i] = it.Pattern
			}
			s.reserved, s.reservedAt = NewReservedMatcher(list), time.Now()
		}
	}
	m := s.reserved
	s.reservedMu.Unlock()
	return m != nil && m.Reserved(address)
}

// ReloadReserved makes the next check read the list again (after a change on this node).
func (s *Service) ReloadReserved() {
	s.reservedMu.Lock()
	s.reserved = nil
	s.reservedMu.Unlock()
}

// CreateAddress creates a mailbox address for an owner. maxPerOwner <= 0 disables the limit. The address is unique
// on the server (case-insensitive) and the limit holds under concurrent requests.
func (s *Store) CreateAddress(owner, ownerCollection, address, name string, maxPerOwner int) (*Address, error) {
	_, domain, full, err := NormalizeAddress(address)
	if err != nil {
		return nil, err
	}
	d, err := s.FindDomain(domain)
	if err != nil || !d.Enabled {
		return nil, errors.New("the domain " + domain + " is not served by this server")
	}
	a := &Address{}
	err = s.app.RunInTransaction(func(tx core.App) error {
		if maxPerOwner > 0 {
			// one creation at a time per owner: two parallel requests can't both pass the limit
			if _, err := tx.DB().NewQuery(`SELECT pg_advisory_xact_lock(hashtext({:k}))`).Bind(dbx.Params{"k": "mailaddr:" + owner}).Execute(); err != nil {
				return err
			}
			var n int
			if err := tx.DB().NewQuery(fmt.Sprintf("SELECT COUNT(*) FROM {{%s}} WHERE [[owner]] = {:o}", addressesTable)).
				Bind(dbx.Params{"o": owner}).Row(&n); err != nil {
				return err
			}
			if n >= maxPerOwner {
				if maxPerOwner == 1 {
					return errors.New("you can have only one address")
				}
				return fmt.Errorf("you can have at most %d addresses", maxPerOwner)
			}
		}
		return tx.DB().NewQuery(fmt.Sprintf(`
			INSERT INTO {{%s}} ([[owner]], [[ownerCollection]], [[address]], [[name]])
			VALUES ({:owner}, {:coll}, {:address}, {:name})
			RETURNING [[id]], [[owner]], [[ownerCollection]], [[address]], [[name]], [[created]]::text AS [[created]]`, addressesTable)).
			Bind(dbx.Params{"owner": owner, "coll": ownerCollection, "address": full, "name": strings.TrimSpace(name)}).One(a)
	})
	if err != nil {
		if strings.Contains(err.Error(), "idx__mail_addresses_address") || strings.Contains(err.Error(), "duplicate key") {
			return nil, errors.New("the address is already taken")
		}
		return nil, err
	}
	return a, nil
}

// CountAddresses returns the number of addresses of an owner.
func (s *Store) CountAddresses(owner string) int {
	var n int
	_ = s.db().NewQuery(fmt.Sprintf("SELECT COUNT(*) FROM {{%s}} WHERE [[owner]] = {:o}", addressesTable)).Bind(dbx.Params{"o": owner}).Row(&n)
	return n
}

const addressColumns = `[[id]], [[owner]], [[ownerCollection]], [[address]], [[name]], [[created]]::text AS [[created]]`

// Addresses lists the addresses of an owner (all=true: every address).
func (s *Store) Addresses(owner string, all bool) ([]*Address, error) {
	items := []*Address{}
	where, params := "[[owner]] = {:o}", dbx.Params{"o": owner}
	if all {
		where, params = "TRUE", dbx.Params{}
	}
	err := s.db().NewQuery(fmt.Sprintf("SELECT %s FROM {{%s}} WHERE %s ORDER BY [[address]]", addressColumns, addressesTable, where)).Bind(params).All(&items)
	return items, err
}

// FindAddress returns an address by its full value (case-insensitive).
func (s *Store) FindAddress(address string) (*Address, error) {
	a := &Address{}
	err := s.db().NewQuery(fmt.Sprintf("SELECT %s FROM {{%s}} WHERE [[address]] = {:a}", addressColumns, addressesTable)).
		Bind(dbx.Params{"a": strings.ToLower(strings.TrimSpace(address))}).One(a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// FindAddressById returns an address by id.
func (s *Store) FindAddressById(id string) (*Address, error) {
	a := &Address{}
	err := s.db().NewQuery(fmt.Sprintf("SELECT %s FROM {{%s}} WHERE [[id]] = {:id}", addressColumns, addressesTable)).Bind(dbx.Params{"id": id}).One(a)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// DeleteAddress removes an address (its messages are kept).
func (s *Store) DeleteAddress(id string) error {
	_, err := s.db().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[id]] = {:id}", addressesTable)).Bind(dbx.Params{"id": id}).Execute()
	return err
}

// DeleteOwner removes the addresses and the messages of a deleted BosBase user.
func (s *Store) DeleteOwner(owner string) error {
	if owner == "" {
		return nil
	}
	paths := []string{}
	_ = s.db().NewQuery(fmt.Sprintf("SELECT DISTINCT [[rawPath]] FROM {{%s}} WHERE [[owner]] = {:o}", messagesTable)).Bind(dbx.Params{"o": owner}).Column(&paths)
	for _, t := range []string{messagesTable, addressesTable} {
		if _, err := s.db().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[owner]] = {:o}", t)).Bind(dbx.Params{"o": owner}).Execute(); err != nil {
			return err
		}
	}
	// the files are removed once nothing refers to them anymore (a message can be shared with other mailboxes)
	for _, p := range paths {
		s.removeRaw(p)
	}
	return nil
}

// ---- raw messages --------------------------------------------------------------------------------------------

// writeRaw stores a raw message and returns its path relative to the mail directory.
func (s *Store) writeRaw(data []byte) (string, error) {
	now := time.Now().UTC()
	rel := filepath.Join(now.Format("2006/01"), security.RandomString(24)+".eml")
	full := filepath.Join(s.dir, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return "", err
	}
	if err := os.WriteFile(full, data, 0o640); err != nil {
		return "", err
	}
	return rel, nil
}

func (s *Store) readRaw(rel string) ([]byte, error) {
	if rel == "" || strings.Contains(rel, "..") {
		return nil, ErrNotFound
	}
	b, err := os.ReadFile(filepath.Join(s.dir, rel))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

// removeRaw deletes a raw file when no message or queue item refers to it anymore.
func (s *Store) removeRaw(rel string) {
	if rel == "" || strings.Contains(rel, "..") {
		return
	}
	var n int
	_ = s.db().NewQuery(fmt.Sprintf(
		"SELECT (SELECT COUNT(*) FROM {{%s}} WHERE [[rawPath]] = {:p}) + (SELECT COUNT(*) FROM {{%s}} WHERE [[rawPath]] = {:p})", messagesTable, queueTable,
	)).Bind(dbx.Params{"p": rel}).Row(&n)
	if n == 0 {
		_ = os.Remove(filepath.Join(s.dir, rel))
	}
}

// ---- messages ------------------------------------------------------------------------------------------------

// MessageInput is a message to store in a mailbox.
type MessageInput struct {
	Owner, Address, Folder, Direction string
	Parsed                            *Parsed
	RawPath                           string
	Size                              int64
	Read                              bool
	SPF, DKIM, DMARC                  string
}

// InsertMessage stores a message in a mailbox.
func (s *Store) InsertMessage(in *MessageInput) (*Message, error) {
	p := in.Parsed
	toJSON, _ := json.Marshal(nonNil(p.To))
	ccJSON, _ := json.Marshal(nonNil(p.Cc))
	attJSON, _ := json.Marshal(p.Attachments())
	date := p.Date
	if date.IsZero() {
		date = time.Now().UTC()
	}
	row := &messageRow{}
	err := s.db().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[owner]], [[address]], [[folder]], [[direction]], [[messageId]], [[inReplyTo]], [[fromAddr]], [[fromName]], [[toAddrs]], [[ccAddrs]],
			[[subject]], [[snippet]], [[textBody]], [[htmlBody]], [[attachments]], [[size]], [[rawPath]], [[read]], [[spf]], [[dkim]], [[dmarc]], [[date]])
		VALUES ({:owner}, {:address}, {:folder}, {:direction}, {:messageId}, {:inReplyTo}, {:fromAddr}, {:fromName}, {:to}::jsonb, {:cc}::jsonb,
			{:subject}, {:snippet}, {:text}, {:html}, {:att}::jsonb, {:size}, {:raw}, {:read}, {:spf}, {:dkim}, {:dmarc}, {:date})
		RETURNING %s`, messagesTable, messageColumns)).Bind(dbx.Params{
		"owner": in.Owner, "address": in.Address, "folder": in.Folder, "direction": in.Direction,
		"messageId": p.MessageID, "inReplyTo": p.InReplyTo, "fromAddr": p.From, "fromName": p.FromName,
		"to": string(toJSON), "cc": string(ccJSON), "subject": p.Subject, "snippet": p.Snippet(),
		"text": truncate(p.Text, maxStoredText), "html": truncate(p.HTML, maxStoredHTML), "att": string(attJSON),
		"size": in.Size, "raw": in.RawPath, "read": in.Read, "spf": in.SPF, "dkim": in.DKIM, "dmarc": in.DMARC, "date": date,
	}).One(row)
	if err != nil {
		return nil, err
	}
	return row.message(true), nil
}

const (
	maxStoredText = 1 << 20
	maxStoredHTML = 2 << 20
)

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "")
}

// ListFilter selects messages.
type ListFilter struct {
	Owner      string
	All        bool // every owner (superusers)
	Address    string
	Folder     string
	UnreadOnly bool
	Starred    bool
	Query      string
	Limit      int
	Offset     int
}

// ListMessages returns the messages matching the filter (newest first, without the bodies) and the total.
func (s *Store) ListMessages(f ListFilter) ([]*Message, int, error) {
	where := []string{}
	params := dbx.Params{}
	if !f.All {
		where = append(where, "[[owner]] = {:owner}")
		params["owner"] = f.Owner
	}
	if f.Address != "" {
		where = append(where, "[[address]] = {:address}")
		params["address"] = strings.ToLower(f.Address)
	}
	if f.Folder != "" {
		where = append(where, "[[folder]] = {:folder}")
		params["folder"] = f.Folder
	}
	if f.UnreadOnly {
		where = append(where, "[[read]] = FALSE")
	}
	if f.Starred {
		where = append(where, "[[starred]] = TRUE")
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		where = append(where, `([[subject]] ILIKE {:q} OR [[fromAddr]] ILIKE {:q} OR [[fromName]] ILIKE {:q} OR [[textBody]] ILIKE {:q} OR [[toAddrs]]::text ILIKE {:q})`)
		params["q"] = "%" + escapeLike(q) + "%"
	}
	cond := "TRUE"
	if len(where) > 0 {
		cond = strings.Join(where, " AND ")
	}

	var total int
	if err := s.db().NewQuery(fmt.Sprintf("SELECT COUNT(*) FROM {{%s}} WHERE %s", messagesTable, cond)).Bind(params).Row(&total); err != nil {
		return nil, 0, err
	}
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 30
	}
	params["limit"], params["offset"] = f.Limit, f.Offset
	rows := []*messageRow{}
	if err := s.db().NewQuery(fmt.Sprintf("SELECT %s FROM {{%s}} WHERE %s ORDER BY [[date]] DESC, [[created]] DESC LIMIT {:limit} OFFSET {:offset}",
		messageColumns, messagesTable, cond)).Bind(params).All(&rows); err != nil {
		return nil, 0, err
	}
	items := make([]*Message, len(rows))
	for i, r := range rows {
		items[i] = r.message(false)
	}
	return items, total, nil
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// FindMessage returns a message with its bodies.
func (s *Store) FindMessage(id string) (*Message, error) {
	row := &messageRow{}
	err := s.db().NewQuery(fmt.Sprintf("SELECT %s FROM {{%s}} WHERE [[id]] = {:id}", messageColumns, messagesTable)).Bind(dbx.Params{"id": id}).One(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return row.message(true), nil
}

// UpdateMessage changes the flags or the folder of a message.
func (s *Store) UpdateMessage(id string, read, starred *bool, folder string) error {
	sets, params := []string{}, dbx.Params{"id": id}
	if read != nil {
		sets, params["read"] = append(sets, "[[read]] = {:read}"), *read
	}
	if starred != nil {
		sets, params["starred"] = append(sets, "[[starred]] = {:starred}"), *starred
	}
	if folder != "" {
		sets, params["folder"] = append(sets, "[[folder]] = {:folder}"), folder
	}
	if len(sets) == 0 {
		return nil
	}
	_, err := s.db().NewQuery(fmt.Sprintf("UPDATE {{%s}} SET %s WHERE [[id]] = {:id}", messagesTable, strings.Join(sets, ", "))).Bind(params).Execute()
	return err
}

// DeleteMessage permanently deletes a message.
func (s *Store) DeleteMessage(m *Message) error {
	if _, err := s.db().NewQuery(fmt.Sprintf("DELETE FROM {{%s}} WHERE [[id]] = {:id}", messagesTable)).Bind(dbx.Params{"id": m.Id}).Execute(); err != nil {
		return err
	}
	s.removeRaw(m.RawPath)
	return nil
}

// SentLastHour counts the messages an owner sent during the last hour.
func (s *Store) SentLastHour(owner string) (int, error) {
	var n int
	err := s.db().NewQuery(fmt.Sprintf(
		"SELECT COUNT(*) FROM {{%s}} WHERE [[owner]] = {:o} AND [[direction]] = 'out' AND [[created]] > NOW() - INTERVAL '1 hour'", messagesTable,
	)).Bind(dbx.Params{"o": owner}).Row(&n)
	return n, err
}

// ---- queue ---------------------------------------------------------------------------------------------------

// Enqueue adds an outgoing delivery.
func (s *Store) Enqueue(owner, messageId, sender, recipient, rawPath string) error {
	_, err := s.db().NewQuery(fmt.Sprintf(`
		INSERT INTO {{%s}} ([[owner]], [[messageId]], [[sender]], [[recipient]], [[rawPath]]) VALUES ({:o}, {:m}, {:s}, {:r}, {:p})`, queueTable)).
		Bind(dbx.Params{"o": owner, "m": messageId, "s": sender, "r": recipient, "p": rawPath}).Execute()
	return err
}

// QueueItems lists the deliveries of an owner (all=true: every owner).
func (s *Store) QueueItems(owner string, all bool, limit int) ([]*QueueItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	items := []*QueueItem{}
	where, params := "[[owner]] = {:o}", dbx.Params{"o": owner, "limit": limit}
	if all {
		where = "TRUE"
	}
	err := s.db().NewQuery(fmt.Sprintf("SELECT %s FROM {{%s}} WHERE %s ORDER BY [[created]] DESC LIMIT {:limit}", queueColumns, queueTable, where)).
		Bind(params).All(&items)
	return items, err
}

// ReadRaw returns the raw message stored at a relative path.
func (s *Store) ReadRaw(rel string) ([]byte, error) { return s.readRaw(rel) }
