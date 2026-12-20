package mailsvc

import (
	"context"
	"errors"
	"fmt"
	netmail "net/mail"
	"strings"
)

// UserError is an error caused by the request (the message can be shown to the user).
type UserError struct{ Msg string }

func (e *UserError) Error() string { return e.Msg }

func userErr(format string, a ...any) error { return &UserError{Msg: fmt.Sprintf(format, a...)} }

func addrOf(a string) netmail.Address { return netmail.Address{Address: a} }

// SendRequest is a message sent from a mailbox.
type SendRequest struct {
	// Owner is the BosBase user sending the message: From must be one of their addresses.
	Owner, OwnerCollection string
	// Admin allows a superuser to send from any address.
	Admin bool

	From                  string
	To, Cc, Bcc           []string
	Subject, Text, HTML   string
	InReplyTo, References string
	Attachments           []OutAttachment
}

// SendResult describes what happened to a sent message.
type SendResult struct {
	Id        string   `json:"id"`
	MessageID string   `json:"messageId"`
	From      string   `json:"from"`
	Delivered []string `json:"delivered"`
	Queued    []string `json:"queued"`
	Failed    []string `json:"failed,omitempty"`
}

func parseRecipients(lists ...[]string) (all []string, parsed [][]netmail.Address, err error) {
	seen := map[string]bool{}
	parsed = make([][]netmail.Address, len(lists))
	for i, list := range lists {
		for _, raw := range list {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			a, err := netmail.ParseAddress(raw)
			if err != nil {
				return nil, nil, userErr("invalid recipient address: %s", raw)
			}
			addr := strings.ToLower(a.Address)
			if _, _, _, err := NormalizeAddress(addr); err != nil {
				return nil, nil, userErr("invalid recipient address: %s", raw)
			}
			a.Address = addr
			parsed[i] = append(parsed[i], *a)
			if !seen[addr] {
				seen[addr] = true
				all = append(all, addr)
			}
		}
	}
	return all, parsed, nil
}

// Send sends a message from the mailbox of a user: it is stored in the Sent folder, delivered at once to the
// local recipients and queued for the others.
func (s *Service) Send(ctx context.Context, req *SendRequest) (*SendResult, error) {
	_, fromDomain, from, err := NormalizeAddress(req.From)
	if err != nil {
		return nil, userErr("invalid sender address: %s", req.From)
	}
	addr, err := s.Store.FindAddress(from)
	if err != nil || (addr.Owner != req.Owner && !req.Admin) {
		return nil, userErr("%s is not one of your addresses", from)
	}
	dom, err := s.Store.FindDomain(fromDomain)
	if err != nil || !dom.Enabled {
		return nil, userErr("the domain %s is not served by this server", fromDomain)
	}

	rcpts, lists, err := parseRecipients(req.To, req.Cc, req.Bcc)
	if err != nil {
		return nil, err
	}
	if len(rcpts) == 0 {
		return nil, userErr("at least one recipient is required")
	}
	if len(rcpts) > MaxRecipients {
		return nil, userErr("too many recipients (max %d)", MaxRecipients)
	}
	if strings.TrimSpace(req.Subject) == "" && strings.TrimSpace(req.Text) == "" && strings.TrimSpace(req.HTML) == "" && len(req.Attachments) == 0 {
		return nil, userErr("the message is empty")
	}
	if !req.Admin && s.cfg.SendPerHour > 0 {
		n, err := s.Store.SentLastHour(addr.Owner)
		if err != nil {
			return nil, err
		}
		if n >= s.cfg.SendPerHour {
			return nil, userErr("sending limit reached (%d messages per hour): try again later", s.cfg.SendPerHour)
		}
	}

	c := &Compose{
		Subject: req.Subject, Text: req.Text, HTML: req.HTML, InReplyTo: req.InReplyTo, References: req.References,
		Attachments: req.Attachments, To: lists[0], Cc: lists[1], Domain: fromDomain,
	}
	c.From = netmail.Address{Name: addr.Name, Address: from}
	raw, msgID, err := c.Build()
	if err != nil {
		return nil, fmt.Errorf("failed to build the message: %w", err)
	}
	if int64(len(raw)) > s.cfg.MaxMessageBytes {
		return nil, userErr("the message is too large (max %d MB)", s.cfg.MaxMessageBytes>>20)
	}
	signed, err := s.Store.Sign(raw, dom)
	if err != nil {
		return nil, fmt.Errorf("failed to sign the message: %w", err)
	}
	rel, err := s.Store.writeRaw(signed)
	if err != nil {
		return nil, err
	}
	parsed, err := Parse(signed)
	if err != nil {
		s.Store.removeRaw(rel)
		return nil, err
	}

	sent, err := s.Store.InsertMessage(&MessageInput{
		Owner: addr.Owner, Address: from, Folder: FolderSent, Direction: "out", Parsed: parsed, RawPath: rel,
		Size: int64(len(signed)), Read: true,
	})
	if err != nil {
		s.Store.removeRaw(rel)
		return nil, err
	}

	res := &SendResult{Id: sent.Id, MessageID: msgID, From: from, Delivered: []string{}, Queued: []string{}}
	s.route(ctx, addr.Owner, from, rcpts, parsed, rel, int64(len(signed)), msgID, res)
	return res, nil
}

// route delivers a signed message: locally when the recipient is hosted here, through the queue otherwise.
func (s *Service) route(ctx context.Context, owner, sender string, rcpts []string, parsed *Parsed, rel string, size int64, msgID string, res *SendResult) {
	queued := false
	for _, rcpt := range rcpts {
		if isLocalDomain(s, domainOf(rcpt)) {
			dst, err := s.Store.FindAddress(rcpt)
			if err != nil {
				if res != nil {
					res.Failed = append(res.Failed, rcpt+": no such address on this server")
				}
				if from, err := s.Store.FindAddress(sender); err == nil && owner != "" && from.Owner == owner {
					s.postmasterNote(from, "Undelivered mail: "+rcpt, fmt.Sprintf("Your message to %s could not be delivered.\r\n\r\nReason: no such address on this server.\r\n", rcpt), msgID)
				}
				continue
			}
			_, err = s.Store.InsertMessage(&MessageInput{
				Owner: dst.Owner, Address: dst.Address, Folder: FolderInbox, Direction: "in", Parsed: parsed, RawPath: rel, Size: size,
				SPF: "local", DKIM: "local", DMARC: "local",
			})
			if err != nil {
				s.app.Logger().Error("Failed to deliver a local message", "to", rcpt, "error", err)
				if res != nil {
					res.Failed = append(res.Failed, rcpt+": delivery failed")
				}
				continue
			}
			if res != nil {
				res.Delivered = append(res.Delivered, rcpt)
			}
			continue
		}
		if err := s.Store.Enqueue(owner, msgID, sender, rcpt, rel); err != nil {
			s.app.Logger().Error("Failed to queue a message", "to", rcpt, "error", err)
			if res != nil {
				res.Failed = append(res.Failed, rcpt+": could not be queued")
			}
			continue
		}
		queued = true
		if res != nil {
			res.Queued = append(res.Queued, rcpt)
		}
	}
	if queued {
		s.kick()
	}
}

// SendSystem sends a ready-made message that doesn't belong to a mailbox (the system e-mails of BosBase).
// The message is signed with the DKIM key of the sender domain when the domain is registered.
func (s *Service) SendSystem(ctx context.Context, sender string, rcpts []string, raw []byte) error {
	if len(rcpts) == 0 {
		return errors.New("no recipient")
	}
	if d, err := s.Store.FindDomain(domainOf(sender)); err == nil && d.Enabled {
		signed, err := s.Store.Sign(raw, d)
		if err != nil {
			return err
		}
		raw = signed
	} else {
		s.app.Logger().Warn("The sender domain of a system e-mail is not registered in the built-in mail service: the message is not DKIM signed and may be treated as spam. Register the domain with the mail_domain tool or POST /api/mail/domains.", "sender", sender)
	}
	rel, err := s.Store.writeRaw(raw)
	if err != nil {
		return err
	}
	parsed, err := Parse(raw)
	if err != nil {
		s.Store.removeRaw(rel)
		return err
	}
	res := &SendResult{}
	s.route(ctx, "", sender, rcpts, parsed, rel, int64(len(raw)), parsed.MessageID, res)
	if len(res.Delivered)+len(res.Queued) == 0 {
		s.Store.removeRaw(rel)
		return fmt.Errorf("the message could not be sent: %s", strings.Join(res.Failed, "; "))
	}
	return nil
}
