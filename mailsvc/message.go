package mailsvc

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	netmail "net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"

	_ "github.com/emersion/go-message/charset" // decode the legacy charsets of the received messages
)

const maxPartBytes = 30 << 20

// Parsed is the readable content of a message.
type Parsed struct {
	MessageID  string
	InReplyTo  string
	References string
	From       string
	FromName   string
	To         []string
	Cc         []string
	Subject    string
	Date       time.Time
	Text       string
	HTML       string

	attachments []attachmentData
}

type attachmentData struct {
	info Attachment
}

// Attachments lists the attachments of the message.
func (p *Parsed) Attachments() []Attachment {
	out := make([]Attachment, len(p.attachments))
	for i, a := range p.attachments {
		out[i] = a.info
	}
	return out
}

// Snippet returns a short plain text preview of the message.
func (p *Parsed) Snippet() string {
	s := p.Text
	if strings.TrimSpace(s) == "" {
		s = stripTags(p.HTML)
	}
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = strings.ToValidUTF8(s[:200], "") + "…"
	}
	return s
}

func stripTags(h string) string {
	var b strings.Builder
	in := false
	for _, r := range h {
		switch {
		case r == '<':
			in = true
		case r == '>':
			in = false
			b.WriteRune(' ')
		case !in:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func addrList(list []*mail.Address) []string {
	out := make([]string, 0, len(list))
	for _, a := range list {
		if a != nil && a.Address != "" {
			out = append(out, strings.ToLower(a.Address))
		}
	}
	return out
}

// Parse reads a raw message. It never fails on malformed content: the readable parts are returned.
func Parse(raw []byte) (*Parsed, error) {
	p := &Parsed{}
	mr, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
		return parseFallback(raw)
	}
	if mr == nil {
		return parseFallback(raw)
	}
	defer mr.Close()

	h := mr.Header
	if from, err := h.AddressList("From"); err == nil && len(from) > 0 {
		p.From, p.FromName = strings.ToLower(from[0].Address), from[0].Name
	}
	if to, err := h.AddressList("To"); err == nil {
		p.To = addrList(to)
	}
	if cc, err := h.AddressList("Cc"); err == nil {
		p.Cc = addrList(cc)
	}
	if subj, err := h.Subject(); err == nil {
		p.Subject = subj
	} else {
		p.Subject = h.Get("Subject")
	}
	if d, err := h.Date(); err == nil {
		p.Date = d.UTC()
	}
	if id, err := h.MessageID(); err == nil {
		p.MessageID = id
	}
	p.InReplyTo = strings.Trim(strings.TrimSpace(h.Get("In-Reply-To")), "<>")
	p.References = strings.TrimSpace(h.Get("References"))

	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil && !message.IsUnknownCharset(err) && !message.IsUnknownEncoding(err) {
			break
		}
		if part == nil {
			break
		}
		data, _ := io.ReadAll(io.LimitReader(part.Body, maxPartBytes))

		switch ph := part.Header.(type) {
		case *mail.InlineHeader:
			ct, _, _ := ph.ContentType()
			ct = strings.ToLower(ct)
			switch {
			case ct == "text/plain" || ct == "":
				if p.Text == "" {
					p.Text = toUTF8(data)
				}
			case ct == "text/html":
				if p.HTML == "" {
					p.HTML = toUTF8(data)
				}
			default:
				p.addAttachment(ph.Header.Get("Content-Id"), "", ct, len(data), true)
			}
		case *mail.AttachmentHeader:
			name, _ := ph.Filename()
			ct, _, _ := ph.ContentType()
			p.addAttachment(strings.Trim(ph.Get("Content-Id"), "<>"), name, strings.ToLower(ct), len(data), false)
		}
	}
	p.sanitize()
	return p, nil
}

func (p *Parsed) addAttachment(contentID, name, ct string, size int, inline bool) {
	if name == "" {
		name = fmt.Sprintf("attachment-%d", len(p.attachments)+1)
	}
	p.attachments = append(p.attachments, attachmentData{info: Attachment{
		Index: len(p.attachments), Filename: name, ContentType: ct, Size: size, Inline: inline, ContentID: strings.Trim(contentID, "<>"),
	}})
}

// cleanText makes a value of a received message storable: PostgreSQL accepts neither invalid UTF-8 nor NUL.
func cleanText(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

func (p *Parsed) sanitize() {
	for _, v := range []*string{&p.MessageID, &p.InReplyTo, &p.References, &p.From, &p.FromName, &p.Subject, &p.Text, &p.HTML} {
		*v = cleanText(*v)
	}
	for _, list := range [][]string{p.To, p.Cc} {
		for i := range list {
			list[i] = cleanText(list[i])
		}
	}
	for i := range p.attachments {
		info := &p.attachments[i].info
		info.Filename, info.ContentType, info.ContentID = cleanText(info.Filename), cleanText(info.ContentType), cleanText(info.ContentID)
	}
}

func toUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return strings.ToValidUTF8(string(b), "�")
}

func parseFallback(raw []byte) (*Parsed, error) {
	m, err := netmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	p := &Parsed{Subject: m.Header.Get("Subject"), MessageID: strings.Trim(m.Header.Get("Message-Id"), "<> ")}
	if a, err := netmail.ParseAddress(m.Header.Get("From")); err == nil {
		p.From, p.FromName = strings.ToLower(a.Address), a.Name
	}
	if l, err := netmail.ParseAddressList(m.Header.Get("To")); err == nil {
		for _, a := range l {
			p.To = append(p.To, strings.ToLower(a.Address))
		}
	}
	if d, err := m.Header.Date(); err == nil {
		p.Date = d.UTC()
	}
	body, _ := io.ReadAll(io.LimitReader(m.Body, maxPartBytes))
	p.Text = toUTF8(body)
	p.sanitize()
	return p, nil
}

// ExtractAttachment returns an attachment of a raw message by its index.
func ExtractAttachment(raw []byte, index int) (*Attachment, []byte, error) {
	mr, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		return nil, nil, err
	}
	if mr == nil {
		return nil, nil, ErrNotFound
	}
	defer mr.Close()
	n := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil && !message.IsUnknownCharset(err) {
			break
		}
		if part == nil {
			break
		}
		var name, ct string
		isAtt := false
		switch ph := part.Header.(type) {
		case *mail.InlineHeader:
			ct, _, _ = ph.ContentType()
			if c := strings.ToLower(ct); c == "text/plain" || c == "text/html" || c == "" {
				continue
			}
			isAtt = true
		case *mail.AttachmentHeader:
			name, _ = ph.Filename()
			ct, _, _ = ph.ContentType()
			isAtt = true
		}
		if !isAtt {
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(part.Body, maxPartBytes))
		if n == index {
			if name == "" {
				name = fmt.Sprintf("attachment-%d", index+1)
			}
			return &Attachment{Index: index, Filename: name, ContentType: strings.ToLower(ct), Size: len(data)}, data, nil
		}
		n++
	}
	return nil, nil, ErrNotFound
}

// ---- composing -----------------------------------------------------------------------------------------------

// OutAttachment is a file to attach to an outgoing message.
type OutAttachment struct {
	Filename    string
	ContentType string
	Data        []byte
	Inline      bool
	ContentID   string
}

// Compose describes an outgoing message.
type Compose struct {
	From        netmail.Address
	To, Cc      []netmail.Address
	Subject     string
	Text, HTML  string
	InReplyTo   string
	References  string
	Headers     map[string]string
	Attachments []OutAttachment
	Date        time.Time
	// Domain is used to build the Message-ID.
	Domain string
}

// NewMessageID returns a unique Message-ID (without the angle brackets).
func NewMessageID(domain string) string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	if domain == "" {
		domain = "localhost"
	}
	return hex.EncodeToString(b) + "@" + domain
}

// Build renders the message (RFC 5322) and returns it with its Message-ID.
func (c *Compose) Build() ([]byte, string, error) {
	if c.From.Address == "" {
		return nil, "", errors.New("the sender is required")
	}
	var buf bytes.Buffer
	var h mail.Header
	date := c.Date
	if date.IsZero() {
		date = time.Now()
	}
	h.SetDate(date)
	h.SetAddressList("From", []*mail.Address{{Name: c.From.Name, Address: c.From.Address}})
	toList := func(l []netmail.Address) []*mail.Address {
		out := make([]*mail.Address, len(l))
		for i, a := range l {
			out[i] = &mail.Address{Name: a.Name, Address: a.Address}
		}
		return out
	}
	if len(c.To) > 0 {
		h.SetAddressList("To", toList(c.To))
	}
	if len(c.Cc) > 0 {
		h.SetAddressList("Cc", toList(c.Cc))
	}
	h.SetSubject(c.Subject)
	domain := c.Domain
	if domain == "" {
		if at := strings.LastIndex(c.From.Address, "@"); at >= 0 {
			domain = c.From.Address[at+1:]
		}
	}
	id := NewMessageID(domain)
	h.SetMessageID(id)
	if c.InReplyTo != "" {
		h.Set("In-Reply-To", "<"+strings.Trim(c.InReplyTo, "<>")+">")
	}
	if c.References != "" {
		h.Set("References", c.References)
	}
	h.Set("X-Mailer", "BosBase")
	for k, v := range c.Headers {
		if k != "" && v != "" && !strings.ContainsAny(k+v, "\r\n") {
			h.Set(k, v)
		}
	}

	text, html := c.Text, c.HTML
	if text == "" && html == "" {
		text = " "
	}

	if len(c.Attachments) == 0 {
		switch {
		case text != "" && html != "":
			w, err := mail.CreateInlineWriter(&buf, h)
			if err != nil {
				return nil, "", err
			}
			if err := writeInline(w, "text/plain", text); err != nil {
				return nil, "", err
			}
			if err := writeInline(w, "text/html", html); err != nil {
				return nil, "", err
			}
			if err := w.Close(); err != nil {
				return nil, "", err
			}
		default:
			ct, body := "text/plain", text
			if html != "" {
				ct, body = "text/html", html
			}
			h.SetContentType(ct, map[string]string{"charset": "utf-8"})
			h.Set("Content-Transfer-Encoding", "quoted-printable")
			w, err := message.CreateWriter(&buf, h.Header)
			if err != nil {
				return nil, "", err
			}
			if _, err := io.WriteString(w, body); err != nil {
				return nil, "", err
			}
			if err := w.Close(); err != nil {
				return nil, "", err
			}
		}
		return buf.Bytes(), id, nil
	}

	mw, err := mail.CreateWriter(&buf, h)
	if err != nil {
		return nil, "", err
	}
	iw, err := mw.CreateInline()
	if err != nil {
		return nil, "", err
	}
	if text != "" {
		if err := writeInline(iw, "text/plain", text); err != nil {
			return nil, "", err
		}
	}
	if html != "" {
		if err := writeInline(iw, "text/html", html); err != nil {
			return nil, "", err
		}
	}
	if err := iw.Close(); err != nil {
		return nil, "", err
	}
	for _, a := range c.Attachments {
		var ah mail.AttachmentHeader
		ct := a.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		ah.SetContentType(ct, nil)
		ah.SetFilename(a.Filename)
		if a.Inline {
			ah.Set("Content-Disposition", "inline; filename=\""+strings.ReplaceAll(a.Filename, "\"", "")+"\"")
			if a.ContentID != "" {
				ah.Set("Content-Id", "<"+strings.Trim(a.ContentID, "<>")+">")
			}
		}
		aw, err := mw.CreateAttachment(ah)
		if err != nil {
			return nil, "", err
		}
		if _, err := aw.Write(a.Data); err != nil {
			return nil, "", err
		}
		if err := aw.Close(); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), id, nil
}

func writeInline(w *mail.InlineWriter, ct, body string) error {
	var ih mail.InlineHeader
	ih.SetContentType(ct, map[string]string{"charset": "utf-8"})
	ih.Set("Content-Transfer-Encoding", "quoted-printable")
	pw, err := w.CreatePart(ih)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(pw, body); err != nil {
		return err
	}
	return pw.Close()
}
