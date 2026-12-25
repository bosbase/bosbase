package apis

import (
	"encoding/base64"
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/mailsvc"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// Built-in mail service API.
//
// Every BosBase user has private mailboxes: the addresses they own on the domains registered by a superuser. A user
// only sees the addresses, messages and deliveries of their own mailboxes; superusers manage the domains and can
// inspect everything (with all=true).

func bindMailApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	sub := rg.Group("/mail").Bind(RequireAuth(), mailAccess())

	sub.GET("/status", mailStatus)

	sub.GET("/domains", mailDomainList)
	sub.POST("/domains", mailDomainCreate).Bind(RequireSuperuserAuth())
	sub.GET("/domains/{domain}/dns", mailDomainDNS)
	sub.PATCH("/domains/{domain}", mailDomainUpdate).Bind(RequireSuperuserAuth())
	sub.DELETE("/domains/{domain}", mailDomainDelete).Bind(RequireSuperuserAuth())

	// the exclusion list: address names a regular user can't take
	sub.GET("/reserved", mailReservedList)
	sub.GET("/reserved/check", mailReservedCheck)
	sub.POST("/reserved", mailReservedAdd).Bind(RequireSuperuserAuth())
	sub.DELETE("/reserved/{id}", mailReservedDelete).Bind(RequireSuperuserAuth())

	sub.GET("/addresses", mailAddressList)
	sub.POST("/addresses", mailAddressCreate)
	sub.DELETE("/addresses/{id}", mailAddressDelete)

	sub.GET("/messages", mailMessageList)
	sub.GET("/messages/{id}", mailMessageView)
	sub.GET("/messages/{id}/raw", mailMessageRaw)
	sub.GET("/messages/{id}/attachments/{index}", mailMessageAttachment)
	sub.PATCH("/messages/{id}", mailMessageUpdate)
	sub.DELETE("/messages/{id}", mailMessageDelete)

	sub.POST("/send", mailSend)
	sub.GET("/queue", mailQueue)
}

// mailAccess restricts the mail API to the superusers unless the service is open to the regular users
// (MAIL_USER_ACCESS=true). The status route stays available to tell the users why.
func mailAccess() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "__mailAccess__",
		Func: func(e *core.RequestEvent) error {
			if e.HasSuperuserAuth() || e.Request.URL.Path == "/api/mail/status" {
				return e.Next()
			}
			if s := mailsvc.Current(); s != nil && !s.Config().AllowUsers {
				return e.ForbiddenError("The mail service is only available to superusers on this server.", nil)
			}
			return e.Next()
		},
	}
}

func mailService(e *core.RequestEvent) (*mailsvc.Service, error) {
	s := mailsvc.Current()
	if s == nil {
		return nil, e.BadRequestError("The built-in mail service is disabled.", nil)
	}
	return s, nil
}

func mailError(e *core.RequestEvent, msg string, err error) error {
	var ue *mailsvc.UserError
	if errors.As(err, &ue) {
		return e.BadRequestError(ue.Msg, nil)
	}
	if errors.Is(err, mailsvc.ErrNotFound) {
		return e.NotFoundError("Not found.", nil)
	}
	return e.InternalServerError(msg, err)
}

func mailAll(e *core.RequestEvent) bool {
	return e.HasSuperuserAuth() && e.Request.URL.Query().Get("all") == "true"
}

func mailStatus(e *core.RequestEvent) error {
	s := mailsvc.Current()
	if s == nil {
		return e.JSON(http.StatusOK, map[string]any{"enabled": false})
	}
	domains, err := s.Store.Domains()
	if err != nil {
		return e.InternalServerError("Failed to read the mail domains.", err)
	}
	names := []string{}
	for _, d := range domains {
		if d.Enabled {
			names = append(names, d.Domain)
		}
	}
	return e.JSON(http.StatusOK, map[string]any{
		"enabled":      true,
		"userAccess":   s.Config().AllowUsers || e.HasSuperuserAuth(),
		"hostname":     s.Hostname(),
		"smtp":         s.ListenAddr(),
		"receiving":    s.ListenAddr() != "",
		"domains":      names,
		"maxMessage":   s.Config().MaxMessageBytes,
		"sendPerHour":  s.Config().SendPerHour,
		"maxAddresses": s.Config().MaxAddresses,
		"addresses":    s.Store.CountAddresses(e.Auth.Id),
		"folders":      mailsvc.Folders,
	})
}

// ---- domains -------------------------------------------------------------------------------------------------

func mailDomainList(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	domains, err := s.Store.Domains()
	if err != nil {
		return e.InternalServerError("Failed to list the domains.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": domains})
}

func mailDomainCreate(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	payload := struct {
		Domain string `json:"domain"`
	}{}
	if err := e.BindBody(&payload); err != nil {
		return e.BadRequestError("Failed to read the request body.", err)
	}
	d, err := s.Store.CreateDomain(payload.Domain)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(http.StatusOK, map[string]any{"domain": d, "dns": s.DNSRecords(d, mailServerIP(e))})
}

// mailServerIP returns the public IP of the server when it is known (the MAIL_PUBLIC_IP setting), otherwise "".
func mailServerIP(e *core.RequestEvent) string {
	if s := mailsvc.Current(); s != nil {
		return s.Config().PublicIP
	}
	return ""
}

func mailDomainDNS(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	d, err := s.Store.FindDomain(e.Request.PathValue("domain"))
	if err != nil {
		return mailError(e, "Failed to read the domain.", err)
	}
	ip := mailServerIP(e)
	if e.Request.URL.Query().Get("check") == "true" {
		return e.JSON(http.StatusOK, map[string]any{"domain": d.Domain, "records": s.CheckDNS(e.Request.Context(), d, ip)})
	}
	return e.JSON(http.StatusOK, map[string]any{"domain": d.Domain, "records": s.DNSRecords(d, ip)})
}

func mailDomainUpdate(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	payload := struct {
		Enabled *bool `json:"enabled"`
	}{}
	if err := e.BindBody(&payload); err != nil || payload.Enabled == nil {
		return e.BadRequestError("The enabled field is required.", err)
	}
	if err := s.Store.SetDomainEnabled(e.Request.PathValue("domain"), *payload.Enabled); err != nil {
		return mailError(e, "Failed to update the domain.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

func mailDomainDelete(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteDomain(e.Request.PathValue("domain")); err != nil {
		return mailError(e, "Failed to delete the domain.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

// ---- addresses -----------------------------------------------------------------------------------------------

func mailAddressList(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	items, err := s.Store.Addresses(e.Auth.Id, mailAll(e))
	if err != nil {
		return e.InternalServerError("Failed to list the addresses.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func mailReservedList(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	items, err := s.Store.ReservedNames()
	if err != nil {
		return e.InternalServerError("Failed to list the reserved names.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func mailReservedCheck(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	addr := e.Request.URL.Query().Get("address")
	return e.JSON(http.StatusOK, map[string]any{"address": addr, "reserved": s.IsReserved(addr)})
}

func mailReservedAdd(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	payload := struct {
		Pattern string `json:"pattern"`
		Note    string `json:"note"`
	}{}
	if err := e.BindBody(&payload); err != nil {
		return e.BadRequestError("Failed to read the request body.", err)
	}
	r, err := s.Store.AddReservedName(payload.Pattern, payload.Note)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	s.ReloadReserved()
	return e.JSON(http.StatusOK, r)
}

func mailReservedDelete(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteReservedName(e.Request.PathValue("id")); err != nil {
		return mailError(e, "Failed to delete the reserved name.", err)
	}
	s.ReloadReserved()
	return e.NoContent(http.StatusNoContent)
}

func mailAddressCreate(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	payload := struct {
		Address string `json:"address"`
		Name    string `json:"name"`
		// Owner lets a superuser create an address for another user.
		Owner           string `json:"owner"`
		OwnerCollection string `json:"ownerCollection"`
	}{}
	if err := e.BindBody(&payload); err != nil {
		return e.BadRequestError("Failed to read the request body.", err)
	}
	owner, coll := e.Auth.Id, e.Auth.Collection().Name
	if payload.Owner != "" && payload.Owner != owner {
		if !e.HasSuperuserAuth() {
			return e.ForbiddenError("Only superusers can create addresses for other users.", nil)
		}
		owner, coll = payload.Owner, payload.OwnerCollection
		if coll == "" {
			coll = "users"
		}
		if _, err := e.App.FindRecordById(coll, owner); err != nil {
			return e.BadRequestError("The owner doesn't exist.", nil)
		}
	}
	max := s.Config().MaxAddresses
	if e.HasSuperuserAuth() {
		max = 0
	} else if s.IsReserved(payload.Address) {
		return e.BadRequestError("This address name is reserved. Choose another one.", nil)
	}
	a, err := s.Store.CreateAddress(owner, coll, payload.Address, payload.Name, max)
	if err != nil {
		return e.BadRequestError(err.Error(), nil)
	}
	return e.JSON(http.StatusOK, a)
}

func mailAddressDelete(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	a, err := s.Store.FindAddressById(e.Request.PathValue("id"))
	if err != nil || (a.Owner != e.Auth.Id && !e.HasSuperuserAuth()) {
		return e.NotFoundError("Address not found.", nil)
	}
	if err := s.Store.DeleteAddress(a.Id); err != nil {
		return e.InternalServerError("Failed to delete the address.", err)
	}
	return e.NoContent(http.StatusNoContent)
}

// ---- messages ------------------------------------------------------------------------------------------------

// mailOwnMessage loads a message of the request path, hiding the messages of the other users.
func mailOwnMessage(e *core.RequestEvent, s *mailsvc.Service) (*mailsvc.Message, error) {
	m, err := s.Store.FindMessage(e.Request.PathValue("id"))
	if err != nil || (m.Owner != e.Auth.Id && !e.HasSuperuserAuth()) {
		return nil, e.NotFoundError("Message not found.", nil)
	}
	return m, nil
}

func mailMessageList(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	q := e.Request.URL.Query()
	limit, _ := strconv.Atoi(q.Get("perPage"))
	page, _ := strconv.Atoi(q.Get("page"))
	if limit <= 0 || limit > 200 {
		limit = 30
	}
	if page < 1 {
		page = 1
	}
	folder := q.Get("folder")
	if folder != "" {
		valid := false
		for _, f := range mailsvc.Folders {
			valid = valid || f == folder
		}
		if !valid {
			return e.BadRequestError("Invalid folder.", nil)
		}
	}
	items, total, err := s.Store.ListMessages(mailsvc.ListFilter{
		Owner: e.Auth.Id, All: mailAll(e), Address: strings.ToLower(q.Get("address")), Folder: folder,
		UnreadOnly: q.Get("unread") == "true", Starred: q.Get("starred") == "true", Query: q.Get("search"),
		Limit: limit, Offset: (page - 1) * limit,
	})
	if err != nil {
		return e.InternalServerError("Failed to list the messages.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"page": page, "perPage": limit, "totalItems": total, "items": items})
}

func mailMessageView(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	m, err := mailOwnMessage(e, s)
	if err != nil {
		return err
	}
	// reading a message of the own mailbox marks it as read (use ?markRead=false to keep it unread)
	if !m.Read && m.Owner == e.Auth.Id && e.Request.URL.Query().Get("markRead") != "false" {
		t := true
		if err := s.Store.UpdateMessage(m.Id, &t, nil, ""); err == nil {
			m.Read = true
		}
	}
	return e.JSON(http.StatusOK, m)
}

func mailMessageRaw(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	m, err := mailOwnMessage(e, s)
	if err != nil {
		return err
	}
	raw, err := s.Store.ReadRaw(m.RawPath)
	if err != nil {
		return e.NotFoundError("The raw message is not available.", nil)
	}
	e.Response.Header().Set("Content-Type", "message/rfc822")
	e.Response.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": m.Id + ".eml"}))
	e.Response.Header().Set("X-Content-Type-Options", "nosniff")
	e.Response.WriteHeader(http.StatusOK)
	_, err = e.Response.Write(raw)
	return err
}

func mailMessageAttachment(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	m, err := mailOwnMessage(e, s)
	if err != nil {
		return err
	}
	idx, err := strconv.Atoi(e.Request.PathValue("index"))
	if err != nil || idx < 0 {
		return e.BadRequestError("Invalid attachment index.", nil)
	}
	raw, err := s.Store.ReadRaw(m.RawPath)
	if err != nil {
		return e.NotFoundError("The raw message is not available.", nil)
	}
	att, data, err := mailsvc.ExtractAttachment(raw, idx)
	if err != nil || att == nil {
		return e.NotFoundError("Attachment not found.", nil)
	}
	// attachments are untrusted content: they are always downloaded, never rendered in the origin of the API
	e.Response.Header().Set("Content-Type", "application/octet-stream")
	e.Response.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": att.Filename}))
	e.Response.Header().Set("X-Content-Type-Options", "nosniff")
	e.Response.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	e.Response.WriteHeader(http.StatusOK)
	_, err = e.Response.Write(data)
	return err
}

func mailMessageUpdate(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	m, err := mailOwnMessage(e, s)
	if err != nil {
		return err
	}
	payload := struct {
		Read    *bool  `json:"read"`
		Starred *bool  `json:"starred"`
		Folder  string `json:"folder"`
	}{}
	if err := e.BindBody(&payload); err != nil {
		return e.BadRequestError("Failed to read the request body.", err)
	}
	if payload.Folder != "" {
		valid := false
		for _, f := range mailsvc.Folders {
			valid = valid || f == payload.Folder
		}
		if !valid {
			return e.BadRequestError("Invalid folder.", nil)
		}
	}
	if err := s.Store.UpdateMessage(m.Id, payload.Read, payload.Starred, payload.Folder); err != nil {
		return e.InternalServerError("Failed to update the message.", err)
	}
	updated, err := s.Store.FindMessage(m.Id)
	if err != nil {
		return e.InternalServerError("Failed to read the message.", err)
	}
	return e.JSON(http.StatusOK, updated)
}

// mailMessageDelete moves a message to the trash; a message that is already in the trash (or ?permanent=true) is deleted.
func mailMessageDelete(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	m, err := mailOwnMessage(e, s)
	if err != nil {
		return err
	}
	if m.Folder != mailsvc.FolderTrash && e.Request.URL.Query().Get("permanent") != "true" {
		if err := s.Store.UpdateMessage(m.Id, nil, nil, mailsvc.FolderTrash); err != nil {
			return e.InternalServerError("Failed to move the message to the trash.", err)
		}
		return e.JSON(http.StatusOK, map[string]any{"id": m.Id, "folder": mailsvc.FolderTrash, "deleted": false})
	}
	if err := s.Store.DeleteMessage(m); err != nil {
		return e.InternalServerError("Failed to delete the message.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"id": m.Id, "deleted": true})
}

// ---- send / queue --------------------------------------------------------------------------------------------

type mailAttachmentPayload struct {
	Filename      string `json:"filename"`
	ContentType   string `json:"contentType"`
	ContentBase64 string `json:"contentBase64"`
}

func mailSend(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	payload := struct {
		From        string                  `json:"from"`
		To          []string                `json:"to"`
		Cc          []string                `json:"cc"`
		Bcc         []string                `json:"bcc"`
		Subject     string                  `json:"subject"`
		Text        string                  `json:"text"`
		HTML        string                  `json:"html"`
		InReplyTo   string                  `json:"inReplyTo"`
		References  string                  `json:"references"`
		Attachments []mailAttachmentPayload `json:"attachments"`
	}{}
	if err := e.BindBody(&payload); err != nil {
		return e.BadRequestError("Failed to read the request body.", err)
	}
	if strings.ContainsAny(payload.InReplyTo+payload.References, "\r\n\x00") {
		return e.BadRequestError("inReplyTo and references can't contain line breaks.", nil)
	}
	req := &mailsvc.SendRequest{
		Owner: e.Auth.Id, OwnerCollection: e.Auth.Collection().Name, Admin: false,
		From: payload.From, To: payload.To, Cc: payload.Cc, Bcc: payload.Bcc, Subject: payload.Subject,
		Text: payload.Text, HTML: payload.HTML, InReplyTo: payload.InReplyTo, References: payload.References,
	}
	if req.From == "" {
		// default to the first address of the user
		if addrs, err := s.Store.Addresses(e.Auth.Id, false); err == nil && len(addrs) > 0 {
			req.From = addrs[0].Address
		}
	}
	for _, a := range payload.Attachments {
		data, err := base64.StdEncoding.DecodeString(a.ContentBase64)
		if err != nil || a.Filename == "" {
			return e.BadRequestError("Each attachment needs a filename and a base64 encoded contentBase64.", nil)
		}
		req.Attachments = append(req.Attachments, mailsvc.OutAttachment{Filename: a.Filename, ContentType: a.ContentType, Data: data})
	}
	res, err := s.Send(e.Request.Context(), req)
	if err != nil {
		return mailError(e, "Failed to send the message.", err)
	}
	return e.JSON(http.StatusOK, res)
}

func mailQueue(e *core.RequestEvent) error {
	s, err := mailService(e)
	if err != nil {
		return err
	}
	limit, _ := strconv.Atoi(e.Request.URL.Query().Get("limit"))
	items, err := s.Store.QueueItems(e.Auth.Id, mailAll(e), limit)
	if err != nil {
		return e.InternalServerError("Failed to list the deliveries.", err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}
