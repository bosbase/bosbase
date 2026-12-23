package apis

import (
	"net/http"
	"time"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/imsvc"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

// HTTP API of the task queue of the agents (see imsvc/tasks.go). The routes live under /api/im/tasks, behind the
// same user authentication as the chat.

func bindImTasks(sub *router.RouterGroup[*core.RequestEvent]) {
	imEnvInt("IM_TASKS_PER_MINUTE", &imsvc.TasksPerMinute)
	imEnvInt("IM_TASKS_QUEUED_PER_CONVERSATION", &imsvc.TasksQueuedPerChat)
	imEnvInt("IM_TASKS_PER_WORKER", &imsvc.TasksPerWorker)
	imEnvInt("IM_TASKS_RUNNING_PER_POSTER", &imsvc.TasksRunningPerPoster)
	imEnvInt("IM_TASKS_ARCHIVE_AFTER_DAYS", &imsvc.TasksArchiveAfterDays)
	imEnvInt("IM_TASKS_DELETE_AFTER_DAYS", &imsvc.TasksDeleteAfterDays)

	sub.POST("/tasks", imTaskPost)
	sub.GET("/tasks", imTaskList)
	sub.POST("/tasks/claim", imTaskClaim)
	sub.GET("/tasks/{id}", imTaskGet)
	sub.POST("/tasks/{id}/{action}", imTaskAction)
}

type imTaskBody struct {
	Conversation string   `json:"conversation"`
	Skill        string   `json:"skill"`
	Skills       []string `json:"skills"`
	Title        string   `json:"title"`
	Input        any      `json:"input"`
	Priority     int      `json:"priority"`
	ClientId     string   `json:"clientId"`
	Key          string   `json:"key"`
	Dedupe       string   `json:"dedupe"`
	Serialize    bool     `json:"serialize"`
	Parent       string   `json:"parent"`
	Quiet        bool     `json:"quiet"`
	Delay        int      `json:"delay"`
	Deadline     int      `json:"deadline"`
	Lease        int      `json:"lease"`
	RetryDelay   *int     `json:"retryDelay"`
	MaxAttempts  int      `json:"maxAttempts"`

	Wait     int    `json:"wait"`
	Claim    string `json:"claim"`
	Progress any    `json:"progress"`
	Result   any    `json:"result"`
	Error    string `json:"error"`
	Retry    *bool  `json:"retry"`
	Question string `json:"question"`
	Answer   any    `json:"answer"`
}

func imTaskWait(seconds int) time.Duration {
	return time.Duration(min(max(seconds, 0), imMaxUnreadWaitS)) * time.Second
}

func imTaskBind(e *core.RequestEvent) (*imTaskBody, error) {
	body := &imTaskBody{}
	if err := e.BindBody(body); err != nil {
		return nil, e.BadRequestError("Invalid request body.", err)
	}
	return body, nil
}

func imTaskPost(e *core.RequestEvent) error {
	b, err := imTaskBind(e)
	if err != nil {
		return err
	}
	t, err := imsvc.For(e.App).PostTask(e.Auth.Id, imsvc.PostInput{
		Conversation: b.Conversation, Skill: b.Skill, Title: b.Title, Input: b.Input, Priority: b.Priority, ClientId: b.ClientId, Key: b.Key,
		Dedupe: b.Dedupe, Serialize: b.Serialize, Parent: b.Parent, Quiet: b.Quiet, DelaySeconds: b.Delay, DeadlineSeconds: b.Deadline,
		LeaseSeconds: b.Lease, RetrySeconds: b.RetryDelay, MaxAttempts: b.MaxAttempts,
	})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, t)
}

func imTaskClaim(e *core.RequestEvent) error {
	b, err := imTaskBind(e)
	if err != nil {
		return err
	}
	c, err := imsvc.For(e.App).ClaimTask(e.Request.Context(), e.Auth.Id, b.Skills, b.Conversation, imTaskWait(b.Wait))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imTaskList(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	items, err := imsvc.For(e.App).Tasks(e.Auth.Id, imsvc.TaskFilter{
		Conversation: q.Get("conversation"), State: q.Get("state"), Mine: q.Get("mine"), Limit: int(imQueryInt(e, "limit")),
	})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imTaskGet(e *core.RequestEvent) error {
	t, err := imsvc.For(e.App).GetTask(e.Request.Context(), e.Auth.Id, e.Request.PathValue("id"), imTaskWait(int(imQueryInt(e, "wait"))))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, t)
}

func imTaskAction(e *core.RequestEvent) error {
	b, err := imTaskBind(e)
	if err != nil {
		return err
	}
	svc, user, id := imsvc.For(e.App), e.Auth.Id, e.Request.PathValue("id")
	var t *imsvc.Task
	switch e.Request.PathValue("action") {
	case "heartbeat":
		cancel, lease, err := svc.Heartbeat(user, id, b.Claim, b.Progress)
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, map[string]any{"cancel": cancel, "leaseUntil": lease})
	case "complete":
		t, err = svc.Complete(user, id, b.Claim, b.Result)
	case "fail":
		t, err = svc.Fail(user, id, b.Claim, b.Error, b.Retry == nil || *b.Retry)
	case "ask":
		t, err = svc.Ask(user, id, b.Claim, b.Question, b.Progress)
	case "await":
		t, err = svc.Await(user, id, b.Claim, b.Progress)
	case "answer":
		t, err = svc.Answer(user, id, b.Answer)
	case "cancel":
		t, err = svc.Cancel(user, id)
	case "redrive":
		t, err = svc.Redrive(user, id)
	default:
		return e.NotFoundError("Unknown task action.", nil)
	}
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, t)
}
