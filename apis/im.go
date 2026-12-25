package apis

import (
	"bytes"
	"encoding/json"
	"errors"
	validation "github.com/go-ozzo/ozzo-validation/v4"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/imsvc"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
	"github.com/bosbase/bosbase-enterprise/tools/router"
	"github.com/bosbase/bosbase-enterprise/tools/security"
	"ws"
	"ws/wsutil"
)

// Built-in instant messaging API (see the imsvc package for the protocol).
//
// Every user of the app (any auth collection except the superusers) can chat with every other user, one to one or
// in groups (rooms with an owner, admins and members, like an XMPP MUC).
// Clients use the websocket stream (/api/im/ws) to get the messages, receipts, typing states and presence changes
// in realtime and to send; the HTTP routes offer the same operations (and the history and the long polling inbox
// used by the MCP tools and by agents that don't keep a connection open).

const (
	imMaxFrameBytes   = 64 * 1024
	imIdleTimeout     = 75 * time.Second
	imPingEvery       = 30 * time.Second
	imWriteTimeout    = 10 * time.Second
	imOutBuffer       = 1024
	imMaxSessions     = 10
	imMaxUnreadWaitS  = 55
	imImHooksStoreKey = "bosbaseIMHooks"
)

// imEnvInt reads a positive integer setting from the environment.
func imEnvInt(name string, dst *int) {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil && v > 0 {
		*dst = v
	}
}

func bindImApi(app core.App, rg *router.RouterGroup[*core.RequestEvent]) {
	imEnvInt("IM_INBOX_CONCURRENCY", &imsvc.InboxConcurrency) // read when the service is created
	imEnvInt("IM_SEND_PER_MINUTE", &imsvc.SendPerMinute)
	imEnvInt("IM_CONVERSATION_PER_SECOND", &imsvc.ConversationPerSecond)
	imEnvInt("IM_REACT_PER_MINUTE", &imsvc.ReactPerMinute)
	imEnvInt("IM_EDIT_PER_MINUTE", &imsvc.EditPerMinute)
	imEnvInt("IM_CHANNELS_PER_USER", &imsvc.ChannelsPerUser)
	imEnvInt("IM_CHANNEL_MAX_SUBSCRIBERS", &imsvc.MaxSubscribers)
	imEnvInt("IM_SUBSCRIPTIONS_PER_USER", &imsvc.SubscriptionsPerUser)
	imEnvInt("IM_E2EE_BUNDLES_PER_HOUR", &imsvc.BundlesPerHour)
	imEnvInt("IM_E2EE_BUNDLES_PER_TARGET_PER_HOUR", &imsvc.BundlesPerTargetPerHour)

	imPushEnv()

	svc := imsvc.For(app)

	// forget the chats of the deleted users (once per app, bindImApi can run more than once)
	app.Store().GetOrSet(imImHooksStoreKey, func() any {
		app.OnRecordAfterDeleteSuccess().BindFunc(func(e *core.RecordEvent) error {
			if c := e.Record.Collection(); c != nil && c.IsAuth() && c.Name != core.CollectionNameSuperusers {
				if err := svc.PurgeUser(e.Record.Id); err != nil {
					e.App.Logger().Warn("Failed to remove the chats of a deleted user", slog.String("user", e.Record.Id), slog.String("error", err.Error()))
				}
			}
			return e.Next()
		})
		return true
	})

	app.Store().GetOrSet(imImHooksStoreKey+"Collections", func() any {
		drop := func(e *core.CollectionEvent) error {
			svc.DropAuthCache()
			return e.Next()
		}
		app.OnCollectionAfterCreateSuccess().BindFunc(drop)
		app.OnCollectionAfterUpdateSuccess().BindFunc(drop)
		app.OnCollectionAfterDeleteSuccess().BindFunc(drop)
		return true
	})

	// server wide announcements: published by the superusers, read by the users
	ann := rg.Group("/im/announcements").Bind(RequireAuth())
	ann.GET("", imAnnouncementList)
	ann.POST("", imAnnouncementCreate).Bind(RequireSuperuserAuth())
	ann.DELETE("/{id}", imAnnouncementDelete).Bind(RequireSuperuserAuth())
	ann.POST("/{id}/read", imAnnouncementRead).Bind(imUsersOnly())

	// stop cleanly: store what was accepted, flush the receipts, ask the clients to reconnect
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{
		Id: "__imShutdown__",
		Func: func(e *core.TerminateEvent) error {
			svc.Shutdown()
			return e.Next()
		},
	})

	bindImSupport(app, svc, rg)

	// thousands of agents poll: a log row per successful chat request would be most of the writes of the server
	sub := rg.Group("/im").Bind(RequireAuth(), imUsersOnly(), SkipSuccessActivityLog())

	sub.GET("/ws", imConnect)

	bindImTasks(sub)
	bindImCollab(rg, sub)

	sub.GET("/conversations", imConversationList)
	sub.POST("/conversations", imConversationOpen)
	sub.GET("/conversations/{id}", imConversationView)
	sub.PATCH("/conversations/{id}", imConversationUpdate)
	sub.DELETE("/conversations/{id}", imGroupDelete)
	sub.POST("/groups", imGroupCreate)
	sub.GET("/conversations/{id}/members", imMemberList)
	sub.POST("/conversations/{id}/members", imMemberAdd)
	sub.PATCH("/conversations/{id}/members/{user}", imMemberRole)
	sub.DELETE("/conversations/{id}/members/{user}", imMemberRemove)
	sub.POST("/conversations/{id}/leave", imGroupLeave)
	sub.GET("/conversations/{id}/messages", imMessageList)
	sub.POST("/conversations/{id}/messages", imMessageSend)
	sub.POST("/conversations/{id}/read", imMarkRead)
	sub.POST("/conversations/{id}/typing", imTyping)

	// channels: publish / subscribe topics and user feeds
	sub.GET("/channels", imChannelDiscover)
	sub.POST("/channels", imChannelCreate)
	sub.GET("/channels/{ref}", imChannelView)
	sub.PATCH("/channels/{ref}", imChannelUpdate)
	sub.DELETE("/channels/{ref}", imChannelDelete)
	sub.POST("/channels/{ref}/subscribe", imChannelSubscribe)
	sub.DELETE("/channels/{ref}/subscribe", imChannelUnsubscribe)
	sub.POST("/channels/{ref}/publish", imChannelPublish)
	sub.GET("/channels/{ref}/subscribers", imChannelSubscribers)
	sub.POST("/channels/{ref}/invite", imChannelInvite)
	sub.DELETE("/channels/{ref}/invite", imChannelInviteRevoke)
	sub.GET("/feed", imFeed)
	sub.POST("/users/{user}/follow", imFollow)
	sub.DELETE("/users/{user}/follow", imUnfollow)

	// offline push: where to notify the user when no client is connected
	sub.GET("/push/config", imPushConfig)
	sub.GET("/push/devices", imPushDevices)
	sub.PUT("/push/devices", imPushRegister)
	sub.DELETE("/push/devices/{id}", imPushRemove)
	sub.POST("/push/test", imPushTest)

	sub.POST("/send", imMessageSend)
	sub.GET("/unread", imUnread)
	sub.GET("/sync", imSync)
	sub.POST("/conversations/{id}/received", imReceived)

	sub.PATCH("/messages/{id}", imMessageEdit)
	sub.DELETE("/messages/{id}", imMessageRetract)
	sub.PUT("/messages/{id}/reaction", imReact)
	sub.DELETE("/messages/{id}/reaction", imReact)

	// end to end encrypted chats: the public key directory (the server never sees a private key or a plaintext)
	sub.GET("/e2ee/devices", imE2EEDevices)
	sub.PUT("/e2ee/devices/{device}", imE2EEPutDevice)
	sub.POST("/e2ee/devices/{device}/prekeys", imE2EEPreKeys)
	sub.DELETE("/e2ee/devices/{device}", imE2EERemoveDevice)
	sub.GET("/e2ee/bundles/{user}", imE2EEBundles)

	// chat settings and chat requests (approval before a stranger can start a chat)
	sub.GET("/settings", imSettingsGet)
	sub.PUT("/settings", imSettingsPut)
	sub.GET("/chat-requests", imRequestList)
	sub.POST("/chat-requests", imRequestSend)
	sub.POST("/chat-requests/{id}/accept", imRequestAnswer(true))
	sub.POST("/chat-requests/{id}/decline", imRequestAnswer(false))
	sub.DELETE("/chat-requests/{id}", imRequestCancel)

	sub.GET("/blocks", imBlockList)
	sub.PUT("/blocks/{user}", imBlock)
	sub.DELETE("/blocks/{user}", imUnblock)
	sub.GET("/presence/{user}", imPresence)

	// voice and video calls (signaling, ICE / TURN settings)
	bindImCalls(app, svc, sub)
}

// imUsersOnly restricts the chat to the accounts of the users (and the agents): superusers are administrators and
// have no chat identity.
func imUsersOnly() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Id: "__imUsersOnly__",
		Func: func(e *core.RequestEvent) error {
			if e.HasSuperuserAuth() {
				return e.ForbiddenError("The chat is available to user accounts. Authenticate as a user (superusers can create one with POST /api/admin/users).", nil)
			}
			if e.Auth != nil && e.Auth.Collection().Name == supportGuestCollection && !supportGuestAllowed(e.Request.Pattern) {
				return e.ForbiddenError("A support chat visitor can only use its own conversation.", nil)
			}
			return e.Next()
		},
	}
}

func imError(e *core.RequestEvent, err error) error {
	if ie, ok := imsvc.AsError(err); ok {
		switch ie.Kind {
		case imsvc.ErrNotFound:
			return e.NotFoundError(ie.Msg, nil)
		case imsvc.ErrConflict:
			return router.NewApiError(http.StatusConflict, ie.Msg, nil)
		case imsvc.ErrApproval:
			return e.ForbiddenError(ie.Msg, validation.Errors{"approval": validation.NewError(imsvc.ErrApproval, ie.Msg)})
		case imsvc.ErrForbidden, imsvc.ErrBlocked:
			return e.ForbiddenError(ie.Msg, nil)
		case imsvc.ErrRateLimited:
			e.Response.Header().Set("Retry-After", "1")
			return e.TooManyRequestsError(ie.Msg, nil)
		case imsvc.ErrBusy:
			e.Response.Header().Set("Retry-After", strconv.Itoa(max(ie.RetryAfter, 1)))
			return router.NewApiError(http.StatusServiceUnavailable, ie.Msg, nil)
		default:
			return e.BadRequestError(ie.Msg, nil)
		}
	}
	return e.InternalServerError("Chat request failed.", err)
}

func imQueryInt(e *core.RequestEvent, key string) int64 {
	v, _ := strconv.ParseInt(e.Request.URL.Query().Get(key), 10, 64)
	return v
}

// ---- conversations -------------------------------------------------------------------------------------------

func imConversationList(e *core.RequestEvent) error {
	items, err := imsvc.For(e.App).Conversations(e.Auth.Id, imsvc.ListOptions{
		Kind:     e.Request.URL.Query().Get("kind"),
		Archived: e.Request.URL.Query().Get("archived") == "true",
		Limit:    int(imQueryInt(e, "limit")),
		Offset:   int(imQueryInt(e, "offset")),
	})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imConversationOpen(e *core.RequestEvent) error {
	body := struct {
		Peer      string `json:"peer"`
		Encrypted bool   `json:"encrypted"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	svc := imsvc.For(e.App)
	peer, _, err := svc.ResolveUser(e.Auth.Id, body.Peer)
	if err != nil {
		return imError(e, err)
	}
	c, err := svc.Open(e.Auth.Id, peer, body.Encrypted)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imConversationView(e *core.RequestEvent) error {
	c, err := imsvc.For(e.App).Conversation(e.Auth.Id, e.Request.PathValue("id"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imConversationUpdate(e *core.RequestEvent) error {
	body := struct {
		Muted        *bool   `json:"muted"`
		Archived     *bool   `json:"archived"`
		Name         *string `json:"name"`
		Description  *string `json:"description"`
		Announcement *string `json:"announcement"`
		Notify       *string `json:"notify"`
		// AgentStreakLimit: how many messages agents can write in a row (negative = the default)
		AgentStreakLimit *int `json:"agentStreakLimit"`
		// ShareDecisions: new members see the earlier decisions of the group
		ShareDecisions *bool `json:"shareDecisions"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	svc := imsvc.For(e.App)
	id := e.Request.PathValue("id")
	if err := svc.SetFlags(e.Auth.Id, id, body.Muted, body.Archived); err != nil {
		return imError(e, err)
	}
	if body.Notify != nil {
		if err := svc.SetNotify(e.Auth.Id, id, *body.Notify); err != nil {
			return imError(e, err)
		}
	}
	if body.AgentStreakLimit != nil {
		if err := svc.SetStreakLimit(e.Auth.Id, id, *body.AgentStreakLimit, imViaMCP(e)); err != nil {
			return imError(e, err)
		}
	}
	if body.ShareDecisions != nil {
		if err := svc.SetShareDecisions(e.Auth.Id, id, *body.ShareDecisions, imViaMCP(e)); err != nil {
			return imError(e, err)
		}
	}
	if body.Name != nil || body.Description != nil || body.Announcement != nil {
		c, err := svc.UpdateGroup(e.Auth.Id, id, imsvc.GroupUpdate{Name: body.Name, Description: body.Description, Announcement: body.Announcement})
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, c)
	}
	c, err := svc.Conversation(e.Auth.Id, id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

// ---- groups --------------------------------------------------------------------------------------------------

// imResolveUsers turns user ids or e-mails into user ids.
func imResolveUsers(e *core.RequestEvent, refs []string) ([]string, error) {
	svc := imsvc.For(e.App)
	ids := make([]string, 0, len(refs))
	for _, ref := range refs {
		id, _, err := svc.ResolveUser(e.Auth.Id, ref)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func imGroupCreate(e *core.RequestEvent) error {
	body := struct {
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Members     []string `json:"members"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	members, err := imResolveUsers(e, body.Members)
	if err != nil {
		return imError(e, err)
	}
	c, err := imsvc.For(e.App).CreateGroup(e.Auth.Id, imsvc.GroupInput{Name: body.Name, Description: body.Description, Members: members})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imGroupDelete(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).DeleteGroup(e.Auth.Id, e.Request.PathValue("id")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imGroupLeave(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).Leave(e.Auth.Id, e.Request.PathValue("id")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imMemberList(e *core.RequestEvent) error {
	c, err := imsvc.For(e.App).Conversation(e.Auth.Id, e.Request.PathValue("id"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": c.Members})
}

func imMemberAdd(e *core.RequestEvent) error {
	body := struct {
		Users []string `json:"users"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	users, err := imResolveUsers(e, body.Users)
	if err != nil {
		return imError(e, err)
	}
	c, err := imsvc.For(e.App).AddMembers(e.Auth.Id, e.Request.PathValue("id"), users)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imMemberRemove(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	if err := svc.RemoveMember(e.Auth.Id, e.Request.PathValue("id"), target); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imMemberRole(e *core.RequestEvent) error {
	body := struct {
		Role string `json:"role"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	if err := svc.SetRole(e.Auth.Id, e.Request.PathValue("id"), target, body.Role); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

// ---- messages ------------------------------------------------------------------------------------------------

func imMessageList(e *core.RequestEvent) error {
	items, err := imsvc.For(e.App).Messages(e.Auth.Id, e.Request.PathValue("id"), imsvc.MessagesOptions{
		After:  imQueryInt(e, "after"),
		Before: imQueryInt(e, "before"),
		Limit:  int(imQueryInt(e, "limit")),
	})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

type imSendBody struct {
	Peer      string         `json:"peer"`
	Encrypted bool           `json:"encrypted"`
	Body      string         `json:"body"`
	ClientId  string         `json:"clientId"`
	ReplyTo   string         `json:"replyTo"`
	Metadata  map[string]any `json:"metadata"`
	To        []string       `json:"to"`
	Type      string         `json:"type"`
	Replaces  string         `json:"replaces"`
}

// imMessageSend handles POST /conversations/{id}/messages and POST /send (to a peer, the conversation is created).
func imMessageSend(e *core.RequestEvent) error {
	var body imSendBody
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	svc := imsvc.For(e.App)
	in := imsvc.SendInput{Conversation: e.Request.PathValue("id"), Encrypted: body.Encrypted, ClientId: body.ClientId, Body: body.Body, ReplyTo: body.ReplyTo, Metadata: body.Metadata}
	if in.Conversation == "" {
		peer, _, err := svc.ResolveUser(e.Auth.Id, body.Peer)
		if err != nil {
			return imError(e, err)
		}
		in.Peer = peer
	}
	to, err := imResolveUsers(e, body.To)
	if err != nil {
		return imError(e, err)
	}
	in.To, in.Type, in.Replaces, in.Agent = to, body.Type, body.Replaces, imViaMCP(e)
	m, err := svc.Send(e.Auth.Id, in)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, m)
}

func imMessageEdit(e *core.RequestEvent) error {
	body := struct {
		Body string `json:"body"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	m, err := imsvc.For(e.App).Edit(e.Auth.Id, e.Request.PathValue("id"), body.Body)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, m)
}

func imMessageRetract(e *core.RequestEvent) error {
	m, err := imsvc.For(e.App).Retract(e.Auth.Id, e.Request.PathValue("id"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, m)
}

func imReact(e *core.RequestEvent) error {
	emoji := ""
	if e.Request.Method == http.MethodPut {
		body := struct {
			Emoji string `json:"emoji"`
		}{}
		if err := e.BindBody(&body); err != nil {
			return e.BadRequestError("Invalid request body.", err)
		}
		emoji = body.Emoji
		if strings.TrimSpace(emoji) == "" {
			return e.BadRequestError("emoji is required (use DELETE to remove your reaction).", nil)
		}
	}
	m, err := imsvc.For(e.App).React(e.Auth.Id, e.Request.PathValue("id"), emoji)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, m)
}

func imMarkRead(e *core.RequestEvent) error {
	body := struct {
		Seq int64 `json:"seq"`
	}{}
	_ = e.BindBody(&body) // optional body: no seq = everything
	unread, err := imsvc.For(e.App).MarkRead(e.Auth.Id, e.Request.PathValue("id"), body.Seq)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"unread": unread})
}

func imTyping(e *core.RequestEvent) error {
	body := struct {
		State string `json:"state"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if body.State == "" {
		body.State = imsvc.TypingComposing
	}
	if err := imsvc.For(e.App).Typing(e.Auth.Id, e.Request.PathValue("id"), body.State); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

// imSync returns what changed since the cursor (new, edited, retracted messages and reactions). Without "after" it
// returns the current cursor: a client without state starts there and loads the conversations.
func imSync(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	if _, ok := e.Request.URL.Query()["after"]; !ok {
		return e.JSON(http.StatusOK, imsvc.SyncResult{Cursor: svc.SyncBaseline(), Items: []*imsvc.Message{}})
	}
	res, err := svc.Sync(e.Auth.Id, imQueryInt(e, "after"), int(imQueryInt(e, "limit")))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, res)
}

// imReceived is the delivery receipt of a client (it stored the messages up to seq).
func imReceived(e *core.RequestEvent) error {
	body := struct {
		Seq int64 `json:"seq"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if err := imsvc.For(e.App).Received(e.Auth.Id, e.Request.PathValue("id"), body.Seq); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

// ---- announcements -------------------------------------------------------------------------------------------

func imAnnouncementList(e *core.RequestEvent) error {
	all := e.HasSuperuserAuth() && e.Request.URL.Query().Get("all") == "true"
	items, err := imsvc.For(e.App).Announcements(e.Auth.Id, all, int(imQueryInt(e, "limit")))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imAnnouncementCreate(e *core.RequestEvent) error {
	body := struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Level string `json:"level"`
		// ExpiresIn is in seconds, 0 = until deleted.
		ExpiresIn int64 `json:"expiresIn"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	a, err := imsvc.For(e.App).Announce(e.Auth.Id, imsvc.AnnounceInput{
		Title: body.Title, Body: body.Body, Level: body.Level, ExpiresIn: time.Duration(body.ExpiresIn) * time.Second,
	})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, a)
}

func imAnnouncementDelete(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).DeleteAnnouncement(e.Request.PathValue("id")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imAnnouncementRead(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).AckAnnouncement(e.Auth.Id, e.Request.PathValue("id")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

// imEventWaiter is a temporary subscriber that wakes up the long polling inbox with the first new message.
type imEventWaiter struct {
	ch chan imsvc.Event
	// user skips the messages addressed to other members
	user string
	// lost is set when an event didn't fit: the inbox has to be read again
	lost atomic.Bool
}

func (w *imEventWaiter) Push(ev imsvc.Event) {
	if t, _ := ev["type"].(string); t == "message" {
		if m, _ := ev["message"].(*imsvc.Message); m != nil && w.user != "" && len(m.To) > 0 && !slices.Contains(m.To, w.user) {
			return
		}
		select {
		case w.ch <- ev:
		default:
			w.lost.Store(true)
		}
	}
}

// imUnread returns the unread messages; with wait=N (seconds) it waits until a message arrives when there is none.
func imUnread(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	user := e.Auth.Id
	wait := min(int(imQueryInt(e, "wait")), imMaxUnreadWaitS)
	per := int(imQueryInt(e, "limit"))

	// a few events: the first ones can be system messages or messages of an archived conversation
	w := &imEventWaiter{ch: make(chan imsvc.Event, 8), user: user}
	if wait > 0 {
		defer svc.Watch(user, w)()
	}
	// with skills, queued work of the task queue ends the wait too: one place to wait for both
	var skills []string
	for _, v := range strings.Split(e.Request.URL.Query().Get("skills"), ",") {
		if v = strings.TrimSpace(v); v != "" {
			skills = append(skills, v)
		}
	}
	var queued <-chan struct{}
	var tasks []*imsvc.ClaimableTask
	if len(skills) > 0 {
		ch, stop, err := svc.WatchTasks(user, skills)
		if err != nil {
			return imError(e, err)
		}
		defer stop()
		queued = ch
		if tasks, err = svc.Claimable(user, skills); err != nil {
			return imError(e, err)
		}
	}
	items, err := svc.Unread(user, per)
	if err != nil {
		return imError(e, err)
	}
	if len(items) == 0 && len(tasks) == 0 && wait > 0 {
		timer := time.NewTimer(time.Duration(wait) * time.Second)
		defer timer.Stop()
		for len(items) == 0 && len(tasks) == 0 {
			select {
			case <-queued:
				if tasks, err = svc.Claimable(user, skills); err != nil {
					return imError(e, err)
				}
			case ev := <-w.ch:
				if found, ok := svc.UnreadFromEvent(user, ev); ok {
					items = found
				} else if w.lost.Swap(false) {
					if items, err = svc.Unread(user, per); err != nil {
						return imError(e, err)
					}
				}
			case <-timer.C:
				return imInbox(e, svc, items, tasks)
			case <-e.Request.Context().Done():
				return imInbox(e, svc, items, tasks)
			}
		}
	}
	return imInbox(e, svc, items, tasks)
}

// imInbox writes the inbox, with compact=true in the form made for agents.
func imInbox(e *core.RequestEvent, svc *imsvc.Service, items []imsvc.UnreadConversation, tasks []*imsvc.ClaimableTask) error {
	out := map[string]any{"items": items}
	if e.Request.URL.Query().Get("compact") == "true" {
		out["items"] = svc.CompactUnread(items)
	}
	if tasks != nil {
		out["tasks"] = tasks
	}
	return e.JSON(http.StatusOK, out)
}

// ---- end to end encryption: key directory --------------------------------------------------------------------

func imDeviceParam(e *core.RequestEvent) (int, error) {
	n, err := strconv.Atoi(e.Request.PathValue("device"))
	if err != nil || n < 1 {
		return 0, e.BadRequestError("device must be a positive number.", nil)
	}
	return n, nil
}

func imE2EEDevices(e *core.RequestEvent) error {
	items, err := imsvc.For(e.App).Devices(e.Auth.Id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imE2EEPutDevice(e *core.RequestEvent) error {
	device, err := imDeviceParam(e)
	if err != nil {
		return err
	}
	var body imsvc.DeviceInput
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	info, err := imsvc.For(e.App).PutDevice(e.Auth.Id, device, body)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, info)
}

func imE2EEPreKeys(e *core.RequestEvent) error {
	device, err := imDeviceParam(e)
	if err != nil {
		return err
	}
	body := struct {
		PreKeys []imsvc.PreKey `json:"preKeys"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	info, err := imsvc.For(e.App).AddPreKeys(e.Auth.Id, device, body.PreKeys)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, info)
}

func imE2EERemoveDevice(e *core.RequestEvent) error {
	device, err := imDeviceParam(e)
	if err != nil {
		return err
	}
	if err := imsvc.For(e.App).RemoveDevice(e.Auth.Id, device); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imE2EEBundles(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	items, err := svc.Bundles(e.Auth.Id, target, int(imQueryInt(e, "exclude")))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"user": target, "items": items})
}

// ---- blocks and presence -------------------------------------------------------------------------------------

func imBlockList(e *core.RequestEvent) error {
	return e.JSON(http.StatusOK, map[string]any{"items": imsvc.For(e.App).BlockedUsers(e.Auth.Id)})
}

func imBlock(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	if err := svc.Block(e.Auth.Id, target); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imUnblock(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	if err := svc.Unblock(e.Auth.Id, target); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imPresence(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, svc.Presence(e.Auth.Id, target))
}

// ---- websocket stream ----------------------------------------------------------------------------------------

// imOriginAllowed protects the stream against cross-site websocket hijacking: a browser sends the cookies of
// the app along, so a request authenticated only by the cookie must come from the same origin. Requests with an
// explicit token (Authorization header or ?token=) are not ambient and can come from anywhere.
func imOriginAllowed(r *http.Request) bool {
	if r.Header.Get("Authorization") != "" || r.URL.Query().Get("token") != "" {
		return true
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true // not a browser
	}
	u, err := url.Parse(origin)
	return err == nil && strings.EqualFold(u.Host, r.Host)
}

type imSession struct {
	svc  *imsvc.Service
	user string
	// guest: a support chat visitor (limited to its conversation)
	guest bool
	conn  net.Conn
	in    io.Reader

	wmu  sync.Mutex
	out  chan []byte
	done chan struct{}
	once sync.Once
}

func imConnect(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	if !imOriginAllowed(e.Request) {
		return e.ForbiddenError("Cross-origin websocket connections must authenticate with a token.", nil)
	}
	if svc.Hub.Sessions(e.Auth.Id) >= imMaxSessions {
		return e.TooManyRequestsError("Too many open chat connections.", nil)
	}

	conn, rw, _, err := ws.UpgradeHTTP(e.Request, e.Response)
	if err != nil {
		return e.InternalServerError("Failed to establish the websocket connection.", err)
	}

	s := &imSession{svc: svc, user: e.Auth.Id, guest: e.Auth.Collection().Name == supportGuestCollection, conn: conn, in: conn, out: make(chan []byte, imOutBuffer), done: make(chan struct{})}
	if rw != nil && rw.Reader != nil {
		s.in = rw.Reader
	}
	s.run(e.App)
	return nil
}

// Push implements imsvc.Subscriber.
func (s *imSession) Push(ev imsvc.Event) {
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	s.enqueue(data)
}

// PushRaw implements imsvc.RawPusher (an event encoded once for all the members).
func (s *imSession) PushRaw(data []byte) { s.enqueue(data) }

// IsGuest keeps the server wide announcements away from the support chat visitors.
func (s *imSession) IsGuest() bool { return s.guest }

// Shutdown implements imsvc.Closer: tell the client to go away (it reconnects and syncs) and close.
func (s *imSession) Shutdown() {
	_ = s.writeFrame(ws.OpClose, ws.NewCloseFrameBody(ws.StatusGoingAway, "server restart"))
	s.close()
}

func (s *imSession) enqueue(data []byte) {
	select {
	case <-s.done:
		return
	default:
	}
	select {
	case s.out <- data:
	default:
		// the client is too slow: drop it, it catches up with Sync when it reconnects
		s.svc.Logger().Warn("chat: slow client dropped (send buffer full)", slog.String("user", s.user))
		s.close()
	}
}

func (s *imSession) close() {
	s.once.Do(func() {
		close(s.done)
		_ = s.conn.Close()
	})
}

// writeFrame writes a whole frame with one Write so the frames of the writer loop and of the control replies
// never interleave.
func (s *imSession) writeFrame(op ws.OpCode, payload []byte) error {
	var buf bytes.Buffer
	if err := ws.WriteFrame(&buf, ws.NewFrame(op, true, payload)); err != nil {
		return err
	}
	return s.writeRaw(buf.Bytes())
}

func (s *imSession) writeRaw(b []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = s.conn.SetWriteDeadline(time.Now().Add(imWriteTimeout))
	_, err := s.conn.Write(b)
	return err
}

func (s *imSession) writeLoop() {
	ping := time.NewTicker(imPingEvery)
	defer ping.Stop()
	for {
		select {
		case msg := <-s.out:
			if err := s.writeFrame(ws.OpText, msg); err != nil {
				s.close()
				return
			}
		case <-ping.C:
			if err := s.writeFrame(ws.OpPing, nil); err != nil {
				s.close()
				return
			}
		case <-s.done:
			return
		}
	}
}

func (s *imSession) run(app core.App) {
	defer s.close()
	defer s.svc.Disconnect(s.user, s)

	go s.writeLoop()

	// heartbeat: the client should answer the websocket pings (browsers do) or send {"type":"ping"} at least every
	// pingInterval, and reconnect (with an exponential backoff and jitter) when it hears nothing for idleTimeout;
	// rev is the sync cursor to start from
	s.Push(imsvc.Event{
		"type": "ready", "user": s.user, "session": security.RandomString(12), "rev": s.svc.SyncBaseline(),
		"pingInterval": int(imPingEvery.Seconds()), "idleTimeout": int(imIdleTimeout.Seconds()), "maxFrameBytes": imMaxFrameBytes,
	})
	s.svc.Connect(s.user, s)

	ctl := func(h ws.Header, r io.Reader) error {
		var buf bytes.Buffer
		err := wsutil.ControlHandler{DisableSrcCiphering: true, Src: r, Dst: &buf, State: ws.StateServerSide}.Handle(h)
		if buf.Len() > 0 {
			_ = s.writeRaw(buf.Bytes())
		}
		return err
	}
	rd := &wsutil.Reader{Source: s.in, State: ws.StateServerSide, CheckUTF8: true, MaxFrameSize: imMaxFrameBytes, OnIntermediate: ctl}

	for {
		_ = s.conn.SetReadDeadline(time.Now().Add(imIdleTimeout))
		hdr, err := rd.NextFrame()
		if err != nil {
			return
		}
		if hdr.OpCode.IsControl() {
			if err := ctl(hdr, rd); err != nil {
				return
			}
			continue
		}
		if hdr.OpCode != ws.OpText {
			if err := rd.Discard(); err != nil {
				return
			}
			continue
		}
		payload, err := io.ReadAll(io.LimitReader(rd, imMaxFrameBytes+1))
		if err != nil || len(payload) > imMaxFrameBytes {
			return
		}
		s.handle(app, payload)
	}
}

type imFrame struct {
	Type         string         `json:"type"`
	Ref          string         `json:"ref"`
	Conversation string         `json:"conversation"`
	Peer         string         `json:"peer"`
	Encrypted    bool           `json:"encrypted"`
	Id           string         `json:"id"`
	Body         string         `json:"body"`
	ClientId     string         `json:"clientId"`
	ReplyTo      string         `json:"replyTo"`
	Emoji        string         `json:"emoji"`
	State        string         `json:"state"`
	Seq          int64          `json:"seq"`
	Metadata     map[string]any `json:"metadata"`

	// call frames
	Action      string          `json:"action"`
	Media       string          `json:"media"`
	Sid         string          `json:"sid"`
	To          string          `json:"to"`
	Users       []string        `json:"users"`
	Data        json.RawMessage `json:"data"`
	Recipients  []string        `json:"recipients"`  // "to" is the target of a call signal
	MessageType string          `json:"messageType"` // "type" is the type of the frame
	Replaces    string          `json:"replaces"`
}

func (s *imSession) reply(ref string, ev imsvc.Event) {
	if ref != "" {
		ev["ref"] = ref
	}
	s.Push(ev)
}

func (s *imSession) fail(ref string, err error) {
	code, msg := "internal", "Chat request failed."
	if ie, ok := imsvc.AsError(err); ok {
		code, msg = ie.Kind, ie.Msg
	}
	s.reply(ref, imsvc.Event{"type": "error", "code": code, "message": msg})
}

func (s *imSession) handle(app core.App, payload []byte) {
	defer func() {
		if r := recover(); r != nil {
			app.Logger().Error("chat websocket handler panic", slog.Any("panic", r))
			s.close()
		}
	}()

	var f imFrame
	if err := json.Unmarshal(payload, &f); err != nil {
		s.reply("", imsvc.Event{"type": "error", "code": imsvc.ErrBadRequest, "message": "Invalid frame."})
		return
	}

	var (
		m   *imsvc.Message
		err error
	)
	switch f.Type {
	case "ping":
		s.reply(f.Ref, imsvc.Event{"type": "pong"})
		return
	case "send":
		if f.Conversation == "" && s.guest {
			s.reply(f.Ref, imsvc.Event{"type": "error", "code": imsvc.ErrForbidden, "message": "A support chat visitor can only use its own conversation."})
			return
		}
		in := imsvc.SendInput{Conversation: f.Conversation, Encrypted: f.Encrypted, ClientId: f.ClientId, Body: f.Body, ReplyTo: f.ReplyTo, Metadata: f.Metadata, Type: f.MessageType, To: f.Recipients, Replaces: f.Replaces}
		if in.Conversation == "" {
			var peer string
			if peer, _, err = s.svc.ResolveUser(s.user, f.Peer); err == nil {
				in.Peer = peer
			}
		}
		if err == nil {
			m, err = s.svc.Send(s.user, in)
		}
	case "edit":
		m, err = s.svc.Edit(s.user, f.Id, f.Body)
	case "retract":
		m, err = s.svc.Retract(s.user, f.Id)
	case "react":
		m, err = s.svc.React(s.user, f.Id, f.Emoji)
	case "received":
		if err = s.svc.Received(s.user, f.Conversation, f.Seq); err == nil {
			return // fire and forget: no answer for a receipt
		}
	case "read":
		var unread int64
		if unread, err = s.svc.MarkRead(s.user, f.Conversation, f.Seq); err == nil {
			s.reply(f.Ref, imsvc.Event{"type": "ack", "conversation": f.Conversation, "unread": unread})
			return
		}
	case "typing":
		if err = s.svc.Typing(s.user, f.Conversation, f.State); err == nil {
			if f.Ref != "" {
				s.reply(f.Ref, imsvc.Event{"type": "ack"})
			}
			return
		}
	case "call":
		if s.guest {
			s.reply(f.Ref, imsvc.Event{"type": "error", "code": imsvc.ErrForbidden, "message": "Calls are not available in the support chat."})
			return
		}
		// {type:"call", action: start|accept|reject|end|ringing|signal|invite, ...}: the same actions as POST /api/im/calls
		var out any
		out, err = imCallDo(s.svc, s.user, f.Action, imCallReq{Id: f.Id, Conversation: f.Conversation, Peer: f.Peer, Media: f.Media, Sid: f.Sid, To: f.To, Users: f.Users, Data: f.Data})
		if err == nil {
			if f.Ref != "" {
				s.reply(f.Ref, imsvc.Event{"type": "ack", "call": out})
			}
			return
		}
	default:
		err = errors.New("unknown frame type")
		s.reply(f.Ref, imsvc.Event{"type": "error", "code": imsvc.ErrBadRequest, "message": "Unknown frame type " + strconv.Quote(f.Type) + "."})
		return
	}
	if err != nil {
		s.fail(f.Ref, err)
		return
	}
	s.reply(f.Ref, imsvc.Event{"type": "ack", "message": m})
}

// ---- chat settings and chat requests -------------------------------------------------------------------------

func imSettingsGet(e *core.RequestEvent) error {
	return e.JSON(http.StatusOK, imsvc.For(e.App).ChatSettings(e.Auth.Id))
}

func imSettingsPut(e *core.RequestEvent) error {
	body := struct {
		// ChatApproval true: strangers must send a chat request first; false: anybody may chat; null: the server default.
		ChatApproval *bool `json:"chatApproval"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	st, err := imsvc.For(e.App).SetChatApproval(e.Auth.Id, body.ChatApproval)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, st)
}

func imRequestList(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	items, err := imsvc.For(e.App).ChatRequests(e.Auth.Id, q.Get("direction"), q.Get("status"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imRequestSend(e *core.RequestEvent) error {
	body := struct {
		User string `json:"user"`
		Note string `json:"note"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	res, err := imsvc.For(e.App).SendChatRequest(e.Auth.Id, body.User, body.Note)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, res)
}

func imRequestAnswer(accept bool) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		res, err := imsvc.For(e.App).AnswerChatRequest(e.Auth.Id, e.Request.PathValue("id"), accept)
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, res)
	}
}

func imRequestCancel(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).CancelChatRequest(e.Auth.Id, e.Request.PathValue("id")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}
