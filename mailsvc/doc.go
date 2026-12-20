// Package mailsvc is the built-in mail service of BosBase: it receives and sends
// e-mail without any third party.
//
//   - Inbound: an SMTP server (github.com/emersion/go-smtp) accepts the mail for the domains
//     registered in BosBase. The messages are checked with SPF, DKIM and DMARC and stored in the
//     mailbox of the BosBase user that owns the address (the raw .eml files are kept on disk).
//   - Outbound: the messages are signed with DKIM (github.com/emersion/go-msgauth) and delivered
//     straight to the MX servers of the recipients from a persistent queue with retries.
//     Mail between two local addresses is delivered without leaving the server.
//   - BosBase itself (verification, password reset...) sends its system e-mails with the
//     built-in service unless the SMTP settings are enabled (the third party SMTP server stays supported).
//
// Mailboxes are private: a user only sees the addresses and the messages they own, superusers see all.
// The service is used through the HTTP API (/api/mail) and the MCP tools (mail_*).
package mailsvc
