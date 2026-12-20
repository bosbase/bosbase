package mailsvc

import (
	"context"
	"errors"
	"io"
	netmail "net/mail"
	"sort"

	"github.com/bosbase/bosbase-enterprise/tools/hook"
	"github.com/bosbase/bosbase-enterprise/tools/mailer"
)

var _ mailer.Mailer = (*Mailer)(nil)
var _ mailer.SendInterceptor = (*Mailer)(nil)

// Mailer sends the system e-mails of BosBase (verification, password reset...) with the built-in mail service.
// It implements the mailer.Mailer interface, so it replaces the SMTP client when the SMTP settings are disabled.
type Mailer struct {
	svc    *Service
	onSend *hook.Hook[*mailer.SendEvent]
}

// OnSend implements mailer.SendInterceptor.
func (m *Mailer) OnSend() *hook.Hook[*mailer.SendEvent] {
	if m.onSend == nil {
		m.onSend = &hook.Hook[*mailer.SendEvent]{}
	}
	return m.onSend
}

// Send implements mailer.Mailer.
func (m *Mailer) Send(msg *mailer.Message) error {
	if m.onSend != nil {
		return m.onSend.Trigger(&mailer.SendEvent{Message: msg}, func(e *mailer.SendEvent) error {
			return m.send(e.Message)
		})
	}
	return m.send(msg)
}

func (m *Mailer) send(msg *mailer.Message) error {
	if msg.From.Address == "" {
		return errors.New("the sender is required")
	}
	c := &Compose{
		Subject: msg.Subject, Text: msg.Text, HTML: msg.HTML, Headers: msg.Headers,
		To: msg.To, Cc: msg.Cc, From: netmail.Address{Name: msg.From.Name, Address: msg.From.Address},
		Domain: domainOf(msg.From.Address),
	}
	for _, name := range sortedKeys(msg.Attachments) {
		data, err := io.ReadAll(msg.Attachments[name])
		if err != nil {
			return err
		}
		c.Attachments = append(c.Attachments, OutAttachment{Filename: name, Data: data})
	}
	for _, name := range sortedKeys(msg.InlineAttachments) {
		data, err := io.ReadAll(msg.InlineAttachments[name])
		if err != nil {
			return err
		}
		c.Attachments = append(c.Attachments, OutAttachment{Filename: name, Data: data, Inline: true, ContentID: name})
	}
	raw, _, err := c.Build()
	if err != nil {
		return err
	}

	var rcpts []string
	seen := map[string]bool{}
	for _, list := range [][]netmail.Address{msg.To, msg.Cc, msg.Bcc} {
		for _, a := range list {
			if v := a.Address; v != "" && !seen[v] {
				seen[v] = true
				rcpts = append(rcpts, v)
			}
		}
	}
	return m.svc.SendSystem(context.Background(), msg.From.Address, rcpts, raw)
}

func sortedKeys(m map[string]io.Reader) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Mailer returns the mailer of the system e-mails of this service.
func (s *Service) Mailer() *Mailer { return &Mailer{svc: s} }
