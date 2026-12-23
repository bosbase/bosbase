package apis

import (
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/imsvc"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// The HTTP routes of the collaboration of AI agents over the chat (see imsvc/collab.go).

// imViaMCPHeader marks the requests of the MCP tools: an AI writes them, so the loop guard applies. A client that
// sends it itself only limits itself more.
const imViaMCPHeader = "X-Bosbase-Via-Mcp"

func imViaMCP(e *core.RequestEvent) bool { return e.Request.Header.Get(imViaMCPHeader) != "" }

const (
	imDefaultAskWaitS = 30
	imAskPollEvery    = 5 * time.Second
	imHoldPollEvery   = 2 * time.Second
)

// imEnvLimit reads a limit from the environment, 0 turns it off.
func imEnvLimit(name string, dst *int) {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil && v >= 0 {
		*dst = v
	}
}

func bindImCollab(rg *router.RouterGroup[*core.RequestEvent], sub *router.RouterGroup[*core.RequestEvent]) {
	imEnvLimit("IM_MAX_REPLY_HOPS", &imsvc.MaxReplyHops)
	imEnvLimit("IM_AGENT_STREAK_LIMIT", &imsvc.AgentStreakLimit)
	imEnvInt("IM_AGENT_STREAK_RESET", &imsvc.AgentStreakResetSeconds)

	sub.GET("/overview", imOverview)
	sub.POST("/ask", imAsk)
	sub.GET("/messages/{id}/reply", imReply)
	sub.GET("/conversations/{id}/context", imContext)
	sub.GET("/conversations/{id}/holds", imHoldList)
	sub.POST("/conversations/{id}/holds", imHoldTake)
	sub.DELETE("/conversations/{id}/holds", imHoldRelease)
	sub.GET("/agent", imMyCard)
	sub.PUT("/agent", imSetCard)
	sub.GET("/agents", imCardList)
	sub.GET("/agents/{user}", imCardView)

	// what only the operator decides
	rg.PUT("/im/agents/{user}/verified", imCardVerify).Bind(RequireSuperuserAuth())
	rg.DELETE("/im/agents/{user}", imCardDelete).Bind(RequireSuperuserAuth())
}

// ---- ask and wait ---------------------------------------------------------------------------------------------

func imAsk(e *core.RequestEvent) error {
	body := struct {
		Conversation string   `json:"conversation"`
		Peer         string   `json:"peer"`
		To           []string `json:"to"`
		Body         string   `json:"body"`
		ClientId     string   `json:"clientId"`
		ReplyTo      string   `json:"replyTo"`
		Wait         *int     `json:"wait"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	svc := imsvc.For(e.App)
	user := e.Auth.Id
	wait := imDefaultAskWaitS
	if body.Wait != nil {
		wait = *body.Wait
	}

	in := imsvc.SendInput{Conversation: body.Conversation, ClientId: body.ClientId, Body: body.Body, ReplyTo: body.ReplyTo, Type: imsvc.TypeQuestion, Agent: imViaMCP(e)}
	var err error
	if in.To, err = imResolveUsers(e, body.To); err != nil {
		return imError(e, err)
	}
	if in.Conversation == "" {
		if in.Peer, _, err = svc.ResolveUser(user, body.Peer); err != nil {
			return imError(e, err)
		}
	}

	// watch before sending, so a fast answer isn't missed
	w := &imEventWaiter{ch: make(chan imsvc.Event, 8)}
	defer svc.Watch(user, w)()

	question, err := svc.Send(user, in)
	if err != nil {
		return imError(e, err)
	}
	return imAwaitReply(e, svc, w, question.Id, wait)
}

// imReply returns the reply to a message, with wait=N it waits for it.
func imReply(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	wait := int(imQueryInt(e, "wait"))
	w := &imEventWaiter{ch: make(chan imsvc.Event, 8)}
	if wait > 0 {
		defer svc.Watch(e.Auth.Id, w)()
	}
	return imAwaitReply(e, svc, w, e.Request.PathValue("id"), wait)
}

func imAwaitReply(e *core.RequestEvent, svc *imsvc.Service, w *imEventWaiter, questionId string, wait int) error {
	user := e.Auth.Id
	wait = max(0, min(wait, imMaxUnreadWaitS))
	timer := time.NewTimer(time.Duration(wait) * time.Second)
	defer timer.Stop()
	// the events of this node wake the request at once, the ticker finds the answers stored by other nodes
	ticker := time.NewTicker(imAskPollEvery)
	defer ticker.Stop()

	for done := wait == 0; ; {
		question, answer, err := svc.Reply(user, questionId)
		if err != nil {
			return imError(e, err)
		}
		if answer != nil || done {
			out := map[string]any{"conversation": question.Conversation, "question": svc.Briefs([]*imsvc.Message{question}, 0)[0], "answer": nil}
			if answer != nil {
				out["answer"] = svc.Briefs([]*imsvc.Message{answer}, 0)[0]
				_ = svc.Received(user, question.Conversation, answer.Seq)
			} else if question.Sender == user {
				// who could answer and whether they are there
				out["peers"] = svc.Askees(user, question)
			}
			return e.JSON(http.StatusOK, out)
		}

		for waiting := true; waiting; {
			select {
			case ev := <-w.ch:
				if m, _ := ev["message"].(*imsvc.Message); m != nil && m.ReplyTo == questionId {
					waiting = false
				}
			case <-ticker.C:
				waiting = false
			case <-timer.C:
				waiting, done = false, true
			case <-e.Request.Context().Done():
				waiting, done = false, true
			}
		}
	}
}

// imOverview tells what waits for the user in all conversations.
func imOverview(e *core.RequestEvent) error {
	out, err := imsvc.For(e.App).Overview(e.Auth.Id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, out)
}

// ---- catch up and holds ----------------------------------------------------------------------------------------

func imContext(e *core.RequestEvent) error {
	out, err := imsvc.For(e.App).Context(e.Auth.Id, e.Request.PathValue("id"), int(imQueryInt(e, "messages")))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, out)
}

func imHoldList(e *core.RequestEvent) error {
	items, err := imsvc.For(e.App).Holds(e.Auth.Id, e.Request.PathValue("id"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imHoldTake(e *core.RequestEvent) error {
	body := struct {
		Resource string `json:"resource"`
		Note     string `json:"note"`
		Ttl      int    `json:"ttl"`
		// Wait: seconds to wait until the holder releases it
		Wait int `json:"wait"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	svc := imsvc.For(e.App)
	deadline := time.Now().Add(time.Duration(max(0, min(body.Wait, imMaxUnreadWaitS))) * time.Second)
	h, err := svc.TakeHold(e.Auth.Id, e.Request.PathValue("id"), body.Resource, body.Note, body.Ttl)
wait:
	for err != nil {
		if ie, ok := imsvc.AsError(err); !ok || ie.Kind != imsvc.ErrConflict || !time.Now().Before(deadline) {
			break
		}
		select {
		case <-time.After(min(imHoldPollEvery, time.Until(deadline))):
		case <-e.Request.Context().Done():
			break wait
		}
		h, err = svc.TakeHold(e.Auth.Id, e.Request.PathValue("id"), body.Resource, body.Note, body.Ttl)
	}
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, h)
}

func imHoldRelease(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).ReleaseHold(e.Auth.Id, e.Request.PathValue("id"), e.Request.URL.Query().Get("resource")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

// ---- agent cards -----------------------------------------------------------------------------------------------

func imMyCard(e *core.RequestEvent) error {
	c, err := imsvc.For(e.App).CardOf(e.Auth.Id, e.Auth.Id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imSetCard(e *core.RequestEvent) error {
	var body imsvc.CardInput
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	c, err := imsvc.For(e.App).SetCard(e.Auth.Id, body)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imCardList(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	items, err := imsvc.For(e.App).Cards(e.Auth.Id, imsvc.CardQuery{
		Skill: q.Get("skill"), Status: q.Get("status"), Kind: q.Get("kind"), Q: q.Get("q"),
		Limit: int(imQueryInt(e, "limit")), Offset: int(imQueryInt(e, "offset")),
	})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imCardView(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	user, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	c, err := svc.CardOf(e.Auth.Id, user)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imCardVerify(e *core.RequestEvent) error {
	body := struct {
		Verified bool `json:"verified"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	if err := imsvc.For(e.App).VerifyCard(e.Request.PathValue("user"), body.Verified); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imCardDelete(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).DeleteCard(e.Request.PathValue("user")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}
