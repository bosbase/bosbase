package imsvc

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/tools/security"
)

// The task queue: work that is done once.
//
// A task belongs to a conversation and needs one skill. A member who has the skill claims it (one statement with
// FOR UPDATE SKIP LOCKED, so two workers never get the same task), renews its lease with heartbeats and completes
// or fails it. Every claim has a new token: a worker whose lease expired can't record anything anymore. A task
// whose worker vanished is queued again after the lease, until its attempts are used up. Delivery is therefore at
// least once, and only one completion is recorded.
//
// States: submitted -> working -> completed | failed | canceled, plus input-required while the task waits for an
// answer of the poster or for its sub-tasks.
//
// The queue is the database: a node only remembers who is waiting, and looks for work for them once a second, which
// also covers the delayed retries and the tasks posted on another node.

const (
	TaskSubmitted     = "submitted"
	TaskWorking       = "working"
	TaskInputRequired = "input-required"
	TaskCompleted     = "completed"
	TaskFailed        = "failed"
	TaskCanceled      = "canceled"

	waitingAnswer   = "answer"
	waitingChildren = "children"

	maxTaskJSONBytes  = 16 * 1024
	maxTaskTitleRunes = 200
	maxTaskSkills     = 20
	taskTick          = time.Second
	taskArchiveEvery  = time.Minute
)

// Limits of the queue (IM_TASK_* environment variables, see apis/im_tasks.go).
var (
	TasksPerMinute        = 600   // posted by a user
	TasksQueuedPerChat    = 10000 // queued in a conversation
	TasksPerWorker        = 10    // claimed by a worker at the same time
	TasksRunningPerPoster = 200   // running for one poster at the same time
	TasksArchiveAfterDays = 1     // completed and canceled tasks leave the queue table (failed ones after 7 days)
	TasksDeleteAfterDays  = 30    // archived tasks are deleted
)

// Task is a task as seen by a member of its conversation. The claim token is only in the answer of the claim.
type Task struct {
	Id           string          `json:"id"`
	Conversation string          `json:"conversation"`
	Poster       string          `json:"poster"`
	Skill        string          `json:"skill"`
	Title        string          `json:"title"`
	State        string          `json:"state"`
	Waiting      string          `json:"waitingFor,omitempty"`
	Priority     int             `json:"priority"`
	Input        json.RawMessage `json:"input"`
	Progress     json.RawMessage `json:"progress,omitempty"`
	Result       json.RawMessage `json:"result,omitempty"`
	Question     string          `json:"question,omitempty"`
	Answer       json.RawMessage `json:"answer,omitempty"`
	Error        string          `json:"error,omitempty"`
	Key          string          `json:"key,omitempty"`
	Parent       string          `json:"parent,omitempty"`
	Worker       string          `json:"worker,omitempty"`
	Attempt      int             `json:"attempt"`
	MaxAttempts  int             `json:"maxAttempts"`
	LeaseSeconds int             `json:"leaseSeconds"`
	RunAt        string          `json:"runAt"`
	LeaseUntil   string          `json:"leaseUntil,omitempty"`
	Deadline     string          `json:"deadline,omitempty"`
	Created      string          `json:"created"`
	Updated      string          `json:"updated"`
	Finished     string          `json:"finished,omitempty"`
	Children     []ChildTask     `json:"children,omitempty"`
}

// ChildTask is the summary of a sub-task.
type ChildTask struct {
	Id     string          `json:"id"`
	Title  string          `json:"title"`
	State  string          `json:"state"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

type taskRow struct {
	Id           string `db:"id"`
	Conversation string `db:"conversation"`
	Poster       string `db:"poster"`
	Skill        string `db:"skill"`
	Title        string `db:"title"`
	Key          string `db:"key"`
	Parent       string `db:"parent"`
	State        string `db:"state"`
	Waiting      string `db:"waiting"`
	Priority     int    `db:"priority"`
	Input        string `db:"input"`
	Progress     string `db:"progress"`
	Result       string `db:"result"`
	Question     string `db:"question"`
	Answer       string `db:"answer"`
	Error        string `db:"error"`
	Quiet        bool   `db:"quiet"`
	Worker       string `db:"worker"`
	Claim        string `db:"claim"`
	Attempt      int    `db:"attempt"`
	MaxAttempts  int    `db:"maxAttempts"`
	LeaseSeconds int    `db:"leaseSeconds"`
	RetrySeconds int    `db:"retrySeconds"`
	LeaseLive    bool   `db:"leaseLive"`
	RunAt        string `db:"runAt"`
	LeaseUntil   string `db:"leaseUntil"`
	Deadline     string `db:"deadline"`
	Created      string `db:"created"`
	Updated      string `db:"updated"`
	Finished     string `db:"finished"`
}

var taskColumns = `[[id]], [[conversation]], [[poster]], [[skill]], [[title]], [[key]], [[parent]], [[state]], [[waiting]], [[priority]],
	[[input]]::text AS [[input]], COALESCE([[progress]]::text, '') AS [[progress]], COALESCE([[result]]::text, '') AS [[result]], [[question]],
	COALESCE([[answer]]::text, '') AS [[answer]], [[error]], [[quiet]], [[worker]], [[claim]], [[attempt]], [[maxAttempts]], [[leaseSeconds]], [[retrySeconds]],
	COALESCE([[leaseUntil]] > clock_timestamp(), FALSE) AS [[leaseLive]], ` +
	ts("[[runAt]]") + ` AS [[runAt]], ` + ts("[[leaseUntil]]") + ` AS [[leaseUntil]], ` + ts("[[deadline]]") + ` AS [[deadline]], ` +
	ts("[[created]]") + ` AS [[created]], ` + ts("[[updated]]") + ` AS [[updated]], ` + ts("[[finished]]") + ` AS [[finished]]`

func rawJSON(v string) json.RawMessage {
	if v == "" {
		return nil
	}
	return json.RawMessage(v)
}

func (r *taskRow) task() *Task {
	return &Task{
		Id: r.Id, Conversation: r.Conversation, Poster: r.Poster, Skill: r.Skill, Title: r.Title, State: r.State, Waiting: r.Waiting,
		Priority: r.Priority, Input: rawJSON(r.Input), Progress: rawJSON(r.Progress), Result: rawJSON(r.Result), Question: r.Question,
		Answer: rawJSON(r.Answer), Error: r.Error, Key: r.Key, Parent: r.Parent, Worker: r.Worker, Attempt: r.Attempt, MaxAttempts: r.MaxAttempts,
		LeaseSeconds: r.LeaseSeconds, RunAt: r.RunAt, LeaseUntil: r.LeaseUntil, Deadline: r.Deadline, Created: r.Created, Updated: r.Updated, Finished: r.Finished,
	}
}

func terminalState(state string) bool {
	return state == TaskCompleted || state == TaskFailed || state == TaskCanceled
}

// ---- waiting workers -------------------------------------------------------------------------------------------

type taskWaiter struct {
	user   string
	skills []string
	ch     chan struct{}
}

type queueLength struct {
	n  int
	at time.Time
}

type taskQueue struct {
	queued  map[string]queueLength
	mu      sync.Mutex
	waiters []*taskWaiter              // who waits for work, the longest first
	watch   map[string][]chan struct{} // who waits for a task to need them (its poster)
	stop    chan struct{}
	wg      sync.WaitGroup
	once    sync.Once
}

func newTaskQueue(s *Service) *taskQueue {
	q := &taskQueue{watch: map[string][]chan struct{}{}, queued: map[string]queueLength{}, stop: make(chan struct{})}
	q.wg.Add(1)
	go func() {
		defer q.wg.Done()
		t := time.NewTicker(taskTick)
		defer t.Stop()
		lastArchive := time.Now()
		for {
			select {
			case <-t.C:
				if !s.app.IsBootstrapped() {
					continue
				}
				s.rescueTasks()
				s.wakeForQueued()
				if time.Since(lastArchive) > taskArchiveEvery {
					lastArchive = time.Now()
					s.archiveTasks()
				}
			case <-q.stop:
				return
			}
		}
	}()
	return q
}

func (q *taskQueue) close() {
	q.once.Do(func() { close(q.stop) })
	q.wg.Wait()
}

func (q *taskQueue) add(w *taskWaiter) {
	q.mu.Lock()
	q.waiters = append(q.waiters, w)
	q.mu.Unlock()
}

func (q *taskQueue) remove(w *taskWaiter) {
	q.mu.Lock()
	q.waiters = slices.DeleteFunc(q.waiters, func(x *taskWaiter) bool { return x == w })
	q.mu.Unlock()
}

// wake wakes up to n waiting workers that have the skill and are members of the conversation: not all of them, a
// thousand workers must not race for one task.
func (s *Service) wake(conversation, skill string, n int) {
	q := s.tq
	q.mu.Lock()
	idle := len(q.waiters) == 0
	q.mu.Unlock()
	if idle || n <= 0 {
		return
	}
	members := map[string]struct{}{}
	for _, m := range s.memberIds(conversation) {
		members[m] = struct{}{}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	var woken []*taskWaiter
	for _, w := range q.waiters {
		if n == 0 {
			break
		}
		if _, ok := members[w.user]; !ok || !slices.Contains(w.skills, skill) || len(w.ch) > 0 {
			continue
		}
		w.ch <- struct{}{}
		woken = append(woken, w)
		n--
	}
	// to the end of the line
	if len(woken) > 0 {
		q.waiters = append(slices.DeleteFunc(q.waiters, func(x *taskWaiter) bool { return slices.Contains(woken, x) }), woken...)
	}
}

// wakeForQueued looks for queued work of the skills somebody waits for: delayed retries, tasks of other nodes and
// wake ups that another task consumed.
func (s *Service) wakeForQueued() {
	q := s.tq
	q.mu.Lock()
	var skills []string
	for _, w := range q.waiters {
		for _, k := range w.skills {
			if !slices.Contains(skills, k) {
				skills = append(skills, k)
			}
		}
	}
	q.mu.Unlock()
	if len(skills) == 0 {
		return
	}
	var rows []struct {
		Conversation string `db:"conversation"`
		Skill        string `db:"skill"`
		N            int    `db:"n"`
	}
	if err := s.db().NewQuery(`SELECT [[conversation]], [[skill]], COUNT(*) AS [[n]] FROM (SELECT [[conversation]], [[skill]] FROM {{_agent_tasks}}
		WHERE [[state]] = 'submitted' AND [[skill]] = ANY({:skills}::text[]) AND [[runAt]] <= clock_timestamp() LIMIT 500) q GROUP BY 1, 2`).
		Bind(dbx.Params{"skills": pgArray(skills)}).All(&rows); err != nil {
		return
	}
	for _, r := range rows {
		s.wake(r.Conversation, r.Skill, r.N)
	}
}

// taskChanged tells who watches the task that it may need them.
func (s *Service) taskChanged(id string) {
	q := s.tq
	q.mu.Lock()
	list := q.watch[id]
	delete(q.watch, id)
	q.mu.Unlock()
	for _, ch := range list {
		close(ch)
	}
}

// ---- helpers -------------------------------------------------------------------------------------------------

func taskJSON(v any, name string) (string, error) {
	if v == nil {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > maxTaskJSONBytes || strings.Contains(string(raw), `\u0000`) {
		return "", newErr(ErrBadRequest, name+" must be JSON of at most 16KB without NUL characters.")
	}
	return string(raw), nil
}

func cleanText(v string, max int) string {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\x00", ""))
	if utf8.RuneCountInString(v) > max {
		v = string([]rune(v)[:max])
	}
	return v
}

func cleanSkill(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" || len(v) > 64 || strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r == '"' || r == '\\' || r == ',' || r == '{' || r == '}' }) {
		return "", newErr(ErrBadRequest, `A skill is 1 to 64 characters without spaces, commas, quotes or braces, eg. "code-review".`)
	}
	return v, nil
}

func (s *Service) taskRow(db dbx.Builder, table, id, lock string) (*taskRow, error) {
	var r taskRow
	if err := db.NewQuery(`SELECT ` + taskColumns + ` FROM {{` + table + `}} WHERE [[id]] = {:id} ` + lock).Bind(dbx.Params{"id": id}).One(&r); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, newErr(ErrNotFound, "Task not found.")
		}
		return nil, err
	}
	return &r, nil
}

// taskOf loads a task the user may see (a member of its conversation).
func (s *Service) taskOf(user, id string) (*taskRow, *access, error) {
	r, err := s.taskRow(s.db(), "_agent_tasks", id, "")
	if e, ok := AsError(err); ok && e.Kind == ErrNotFound {
		r, err = s.taskRow(s.db(), "_agent_tasks_archive", id, "")
	}
	if err != nil {
		return nil, nil, err
	}
	a, err := s.open(user, r.Conversation)
	if err != nil || (a.Conv.Channel && !isAdmin(a.Me.Role) && s.isPublicChannel(r.Conversation)) {
		return nil, nil, newErr(ErrNotFound, "Task not found.")
	}
	return r, a, nil
}

func (s *Service) isPublicChannel(conversation string) bool {
	var public bool
	_ = s.db().NewQuery(`SELECT [[public]] FROM {{_im_conversations}} WHERE [[id]] = {:c} AND [[channel]]`).
		Bind(dbx.Params{"c": conversation}).Row(&public)
	return public
}

func (s *Service) withChildren(t *Task) *Task {
	var rows []struct {
		Id     string `db:"id"`
		Title  string `db:"title"`
		State  string `db:"state"`
		Result string `db:"result"`
		Error  string `db:"error"`
	}
	const cols = `SELECT [[id]], [[title]], [[state]], COALESCE([[result]]::text, '') AS [[result]], [[error]], [[created]] FROM `
	_ = s.db().NewQuery(cols + `{{_agent_tasks}} WHERE [[parent]] = {:p} AND [[parent]] <> '' UNION ALL ` + cols + `{{_agent_tasks_archive}} WHERE [[parent]] = {:p} ORDER BY [[created]] LIMIT 100`).
		Bind(dbx.Params{"p": t.Id}).All(&rows)
	for _, r := range rows {
		t.Children = append(t.Children, ChildTask{Id: r.Id, Title: r.Title, State: r.State, Result: rawJSON(r.Result), Error: r.Error})
	}
	return t
}

// taskMessage writes the change of a task into its conversation (unless the task is quiet) and returns the
// message id.
func taskMessage(tx dbx.Builder, r *taskRow, actor, event string) (string, error) {
	if r.Quiet {
		return "", nil
	}
	meta, _ := json.Marshal(map[string]any{"task": map[string]any{"id": r.Id, "state": r.State, "event": event, "skill": r.Skill, "title": r.Title}})
	id, _, err := insertMessage(tx, r.Conversation, actor, MessageSystem, "", "Task "+event+": "+r.Title, "", string(meta))
	return id, err
}

func (s *Service) publishTaskMessage(conversation, id string) {
	if id != "" {
		s.publishSystem(s.memberIds(conversation), id)
	}
}

// taskTx runs a change of a task in a transaction.
//
// A change that writes a message into the conversation runs on the single write connection of the node, like every
// other message: the revision numbers of the messages (the sync cursor) must be committed in their order. A quiet
// task writes no message, so its changes run in parallel.
func (s *Service) taskTx(quiet bool, fn func(tx dbx.Builder) error) error {
	db, ok := s.app.ConcurrentDB().(*dbx.DB)
	if !quiet || !ok {
		return s.app.RunInTransaction(func(tx core.App) error { return fn(tx.DB()) })
	}
	for try := 0; ; try++ {
		err := db.Transactional(func(tx *dbx.Tx) error { return fn(tx) })
		// two changes that lock a task and its sub-tasks in the opposite order: PostgreSQL aborts one, run it again
		if err == nil || try >= 3 || !strings.Contains(err.Error(), "40P01") {
			return err
		}
	}
}

// queuedTasks is the length of the queue of a conversation. Counting it reads the whole queue, so the number is kept
// for a second and the posts of this node are added to it: the limit is a guard against runaway agents, not exact.
func (s *Service) queuedTasks(db dbx.Builder, conversation string) int {
	q := s.tq
	q.mu.Lock()
	c, ok := q.queued[conversation]
	if ok && time.Since(c.at) < time.Second {
		c.n++
		q.queued[conversation] = c
		q.mu.Unlock()
		return c.n - 1
	}
	q.mu.Unlock()
	n := 0
	_ = db.NewQuery(`SELECT COUNT(*) FROM (SELECT 1 FROM {{_agent_tasks}} WHERE [[conversation]] = {:c} AND [[state]] = 'submitted' LIMIT {:max}) q`).
		Bind(dbx.Params{"c": conversation, "max": TasksQueuedPerChat}).Row(&n)
	q.mu.Lock()
	if len(q.queued) > convCacheMax {
		q.queued = map[string]queueLength{}
	}
	q.queued[conversation] = queueLength{n: n + 1, at: time.Now()}
	q.mu.Unlock()
	return n
}

// ---- post ----------------------------------------------------------------------------------------------------

// PostInput is a new task.
type PostInput struct {
	Conversation string
	Skill        string
	Title        string
	Input        any
	Priority     int
	// ClientId makes the post idempotent.
	ClientId string
	// Key names what the task works on. With Dedupe "replace" a queued task with the same key and skill is updated
	// instead of adding one; with Serialize only one task of the key runs at a time.
	Key       string
	Dedupe    string
	Serialize bool
	// Parent: a sub-task of a task you work on.
	Parent string
	// Quiet: no messages about this task in the conversation.
	Quiet           bool
	DelaySeconds    int
	DeadlineSeconds int
	LeaseSeconds    int
	RetrySeconds    *int
	MaxAttempts     int
}

// PostTask queues a task in a conversation the user may send to.
func (s *Service) PostTask(user string, in PostInput) (*Task, error) {
	a, err := s.open(user, in.Conversation)
	if err != nil {
		return nil, err
	}
	if err := s.checkDirect(a, user); err != nil {
		return nil, err
	}
	if a.Conv.Channel && !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the publishers of this channel can post.")
	}
	if a.Conv.Encrypted {
		return nil, newErr(ErrBadRequest, "An end to end encrypted conversation has no tasks: the server would read them.")
	}
	skill, err := cleanSkill(in.Skill)
	if err != nil {
		return nil, err
	}
	title := cleanText(in.Title, maxTaskTitleRunes)
	if title == "" {
		return nil, newErr(ErrBadRequest, "The title is required.")
	}
	input, err := taskJSON(in.Input, "input")
	if err != nil {
		return nil, err
	}
	if input == "" {
		input = "{}"
	}
	key, clientId := cleanText(in.Key, 200), cleanText(in.ClientId, 100)
	if in.Dedupe != "" && (in.Dedupe != "replace" || key == "") {
		return nil, newErr(ErrBadRequest, `dedupe is "replace" and needs a key.`)
	}
	if in.Serialize && key == "" {
		return nil, newErr(ErrBadRequest, "serialize needs a key.")
	}
	serialKey := ""
	if in.Serialize {
		serialKey = key
	}
	if in.Priority < -100 || in.Priority > 100 || in.DelaySeconds < 0 || in.DeadlineSeconds < 0 || in.MaxAttempts < 0 || in.MaxAttempts > 100 {
		return nil, newErr(ErrBadRequest, "priority is -100 to 100, maxAttempts at most 100, delays can't be negative.")
	}
	lease, retry, attempts := in.LeaseSeconds, 5, in.MaxAttempts
	if lease == 0 {
		lease = 60
	}
	lease = min(max(lease, 5), 3600)
	if in.RetrySeconds != nil {
		retry = min(max(*in.RetrySeconds, 0), 3600)
	}
	if attempts == 0 {
		attempts = 5
	}
	if err := s.limit(user, "task", TasksPerMinute, time.Minute); err != nil {
		return nil, err
	}

	var row *taskRow
	var msg string
	created := false
	err = s.taskTx(in.Quiet, func(tx dbx.Builder) error {
		if clientId != "" || in.Dedupe != "" {
			// concurrent posts of the same key or clientId wait for each other
			lock := in.Conversation + "|" + key
			if in.Dedupe == "" {
				lock = in.Conversation + "|" + user + "|" + clientId
			}
			if _, err := tx.NewQuery(`SELECT pg_advisory_xact_lock(hashtextextended({:k}, 0))`).Bind(dbx.Params{"k": lock}).Execute(); err != nil {
				return err
			}
		}
		var id string
		if clientId != "" {
			_ = tx.NewQuery(`SELECT [[id]] FROM {{_agent_tasks}} WHERE [[conversation]] = {:c} AND [[poster]] = {:p} AND [[clientId]] = {:cid}`).
				Bind(dbx.Params{"c": in.Conversation, "p": user, "cid": clientId}).Row(&id)
			if id != "" {
				row, err = s.taskRow(tx, "_agent_tasks", id, "")
				return err
			}
		}
		params := dbx.Params{"c": in.Conversation, "p": user, "cid": clientId, "skill": skill, "title": title, "key": key, "serial": serialKey,
			"parent": in.Parent, "priority": in.Priority, "input": input, "quiet": in.Quiet, "attempts": attempts, "lease": lease, "retry": retry,
			"delay": in.DelaySeconds, "deadline": in.DeadlineSeconds}
		if in.Dedupe == "replace" {
			_ = tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[title]] = {:title}, [[input]] = {:input}::jsonb, [[priority]] = {:priority}, [[updated]] = clock_timestamp()
				WHERE [[id]] = (SELECT [[id]] FROM {{_agent_tasks}} WHERE [[conversation]] = {:c} AND [[key]] = {:key} AND [[skill]] = {:skill} AND [[poster]] = {:p} AND [[state]] = 'submitted'
					ORDER BY [[created]] LIMIT 1 FOR UPDATE) RETURNING [[id]]`).Bind(params).Row(&id)
			if id != "" {
				row, err = s.taskRow(tx, "_agent_tasks", id, "")
				return err
			}
		}
		if in.Parent != "" {
			var n int
			_ = tx.NewQuery(`SELECT COUNT(*) FROM {{_agent_tasks}} WHERE [[id]] = {:parent} AND [[conversation]] = {:c} AND [[state]] = 'working' AND [[worker]] = {:p}`).Bind(params).Row(&n)
			if n == 0 {
				return newErr(ErrForbidden, "A sub-task needs a parent you are working on in this conversation.")
			}
		}
		if s.queuedTasks(tx, in.Conversation) >= TasksQueuedPerChat {
			return newErr(ErrRateLimited, "The queue of this conversation is full.")
		}
		if err := tx.NewQuery(`INSERT INTO {{_agent_tasks}} ([[conversation]], [[poster]], [[clientId]], [[skill]], [[title]], [[key]], [[serialKey]], [[parent]], [[priority]],
				[[input]], [[quiet]], [[maxAttempts]], [[leaseSeconds]], [[retrySeconds]], [[runAt]], [[deadline]])
			VALUES ({:c}, {:p}, {:cid}, {:skill}, {:title}, {:key}, {:serial}, {:parent}, {:priority}, {:input}::jsonb, {:quiet}, {:attempts}, {:lease}, {:retry},
				clock_timestamp() + make_interval(secs => {:delay}), CASE WHEN {:deadline}::int > 0 THEN clock_timestamp() + make_interval(secs => {:deadline}) END)
			RETURNING [[id]]`).Bind(params).Row(&id); err != nil {
			return err
		}
		if row, err = s.taskRow(tx, "_agent_tasks", id, ""); err != nil {
			return err
		}
		created = true
		msg, err = taskMessage(tx, row, user, "posted")
		return err
	})
	if err != nil {
		return nil, err
	}
	if created {
		s.publishTaskMessage(row.Conversation, msg)
		if in.DelaySeconds == 0 {
			s.wake(row.Conversation, row.Skill, 1)
		}
	}
	return row.task(), nil
}

// ---- claim ---------------------------------------------------------------------------------------------------

// Claimed is a task with the token that proves the claim.
type Claimed struct {
	Task  *Task  `json:"task"`
	Claim string `json:"claim,omitempty"`
}

// ClaimTask gives the user the first queued task of one of the skills in their conversations (or in one of them).
// Without work it waits up to wait; the task is nil when there is none.
func (s *Service) ClaimTask(ctx context.Context, user string, skills []string, conversation string, wait time.Duration) (*Claimed, error) {
	if len(skills) == 0 || len(skills) > maxTaskSkills {
		return nil, newErr(ErrBadRequest, "skills is a list of 1 to 20 skills you can do.")
	}
	clean := make([]string, len(skills))
	for i, v := range skills {
		k, err := cleanSkill(v)
		if err != nil {
			return nil, err
		}
		clean[i] = k
	}
	if conversation != "" {
		if _, err := s.open(user, conversation); err != nil {
			return nil, err
		}
	}
	var w *taskWaiter
	if wait > 0 {
		w = &taskWaiter{user: user, skills: clean, ch: make(chan struct{}, 1)}
		s.tq.add(w)
		defer s.tq.remove(w)
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	for {
		c, err := s.claimOnce(user, clean, conversation)
		if err != nil || c != nil {
			if c != nil {
				// there may be more: the next waiting worker looks
				s.wake(c.Task.Conversation, c.Task.Skill, 1)
			}
			return c, err
		}
		if w == nil {
			break
		}
		select {
		case <-w.ch:
			continue
		case <-timer.C:
		case <-ctx.Done():
		case <-s.tq.stop:
		}
		break
	}
	return &Claimed{}, nil
}

func (s *Service) claimOnce(user string, skills []string, conversation string) (*Claimed, error) {
	var running int
	if err := s.db().NewQuery(`SELECT COUNT(*) FROM {{_agent_tasks}} WHERE [[worker]] = {:u} AND [[state]] = 'working'`).Bind(dbx.Params{"u": user}).Row(&running); err != nil {
		return nil, err
	}
	if running >= TasksPerWorker {
		return nil, newErr(ErrRateLimited, "You already work on the maximum number of tasks: complete or fail one first.")
	}
	one := ""
	if conversation != "" {
		one = ` AND c.[[conversation]] = {:conv}`
	}
	token := security.RandomString(32)
	for try := 0; ; try++ {
		var id string
		// each skill is read in the order of its index (one scan over all of them would sort the whole queue)
		err := s.app.ConcurrentDB().NewQuery(`
			UPDATE {{_agent_tasks}} AS t SET [[state]] = 'working', [[worker]] = {:u}, [[claim]] = {:claim}, [[attempt]] = t.[[attempt]] + 1,
				[[leaseUntil]] = clock_timestamp() + make_interval(secs => t.[[leaseSeconds]]), [[updated]] = clock_timestamp()
			WHERE t.[[id]] = (SELECT p.[[id]] FROM unnest({:skills}::text[]) AS k(s)
				CROSS JOIN LATERAL (SELECT c.[[id]], c.[[priority]], c.[[runAt]] FROM {{_agent_tasks}} c
					WHERE c.[[state]] = 'submitted' AND c.[[skill]] = k.s AND c.[[runAt]] <= clock_timestamp()
						AND (c.[[deadline]] IS NULL OR c.[[deadline]] > clock_timestamp())` + one + `
						AND EXISTS (SELECT 1 FROM {{_im_members}} m JOIN {{_im_conversations}} v ON v.[[id]] = m.[[conversation]]
							WHERE m.[[conversation]] = c.[[conversation]] AND m.[[user]] = {:u} AND (NOT (v.[[channel]] AND v.[[public]]) OR m.[[role]] IN ('owner', 'admin')))
						AND (c.[[serialKey]] = '' OR NOT EXISTS (SELECT 1 FROM {{_agent_tasks}} w
							WHERE w.[[state]] = 'working' AND w.[[conversation]] = c.[[conversation]] AND w.[[serialKey]] = c.[[serialKey]]))
						AND c.[[poster]] NOT IN (SELECT r.[[poster]] FROM {{_agent_tasks}} r WHERE r.[[state]] = 'working' GROUP BY r.[[poster]] HAVING COUNT(*) >= {:fair})
					ORDER BY c.[[priority]] DESC, c.[[runAt]], c.[[id]] LIMIT 1 FOR UPDATE OF c SKIP LOCKED) p
				ORDER BY p.[[priority]] DESC, p.[[runAt]], p.[[id]] LIMIT 1)
			RETURNING t.[[id]]`).Bind(dbx.Params{"u": user, "claim": token, "skills": pgArray(skills), "conv": conversation, "fair": TasksRunningPerPoster}).Row(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			// two tasks of one serial key were claimed at the same moment: the unique index refused the second
			if try < 3 && strings.Contains(err.Error(), "idx__agent_tasks_serial") {
				continue
			}
			return nil, err
		}
		r, err := s.taskRow(s.db(), "_agent_tasks", id, "")
		if err != nil {
			return nil, err
		}
		return &Claimed{Task: s.withChildren(r.task()), Claim: token}, nil
	}
}

// ---- the worker ----------------------------------------------------------------------------------------------

func staleClaim() error {
	return newErr(ErrConflict, "Your claim of this task is no longer valid: stop working on it.")
}

// onClaim runs change on the locked task when the claim is the current one and its lease is alive. done tells that
// the same call was recorded before (a retry of a lost answer).
func (s *Service) onClaim(user, id, claim string, done func(r *taskRow) bool, change func(tx dbx.Builder, r *taskRow) (string, error)) (*Task, error) {
	seen, _, err := s.taskOf(user, id)
	if err != nil {
		return nil, err
	}
	var row *taskRow
	var msg string
	changed := false
	err = s.taskTx(seen.Quiet, func(tx dbx.Builder) error {
		changed = false
		r, err := s.taskRow(tx, "_agent_tasks", id, "FOR UPDATE")
		if err != nil {
			return err
		}
		row = r
		if claim == "" || r.Claim != claim || r.Worker != user {
			return staleClaim()
		}
		if done != nil && done(r) {
			return nil
		}
		if r.State != TaskWorking || !r.LeaseLive {
			return staleClaim()
		}
		if msg, err = change(tx, r); err != nil {
			return err
		}
		changed = true
		row, err = s.taskRow(tx, "_agent_tasks", id, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	if changed {
		s.afterTaskChange(row, msg)
	}
	return row.task(), nil
}

// afterTaskChange tells the conversation, the watchers and the waiting workers.
func (s *Service) afterTaskChange(r *taskRow, msg string) {
	s.publishTaskMessage(r.Conversation, msg)
	switch {
	case r.State == TaskSubmitted:
		s.wake(r.Conversation, r.Skill, 1)
	case r.State == TaskInputRequired || terminalState(r.State):
		s.taskChanged(r.Id)
	}
}

// Heartbeat renews the lease and stores the progress. cancel tells the worker to stop: the task was canceled.
func (s *Service) Heartbeat(user, id, claim string, progress any) (cancel bool, leaseUntil string, err error) {
	p, err := taskJSON(progress, "progress")
	if err != nil {
		return false, "", err
	}
	if _, _, err := s.taskOf(user, id); err != nil {
		return false, "", err
	}
	err = s.app.ConcurrentDB().NewQuery(`UPDATE {{_agent_tasks}} SET [[leaseUntil]] = clock_timestamp() + make_interval(secs => [[leaseSeconds]]),
			[[progress]] = COALESCE(NULLIF({:p}, '')::jsonb, [[progress]]), [[updated]] = clock_timestamp()
		WHERE [[id]] = {:id} AND [[claim]] = {:claim} AND [[worker]] = {:u} AND [[state]] = 'working' AND [[leaseUntil]] > clock_timestamp()
		RETURNING ` + ts("[[leaseUntil]]")).Bind(dbx.Params{"p": p, "id": id, "claim": claim, "u": user}).Row(&leaseUntil)
	if err == nil {
		return false, leaseUntil, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, "", err
	}
	r, _, err := s.taskOf(user, id)
	if err != nil {
		return false, "", err
	}
	if r.State == TaskCanceled && r.Claim == claim {
		return true, "", nil
	}
	return false, "", staleClaim()
}

// finishTask moves a locked task to a terminal state and wakes its parent when it was the last open sub-task.
func (s *Service) finishTask(tx dbx.Builder, r *taskRow, state, result, errText, actor string) (string, error) {
	if _, err := tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = {:s}, [[waiting]] = '', [[result]] = NULLIF({:r}, '')::jsonb, [[error]] = {:e},
		[[leaseUntil]] = NULL, [[finished]] = clock_timestamp(), [[updated]] = clock_timestamp() WHERE [[id]] = {:id}`).
		Bind(dbx.Params{"s": state, "r": result, "e": errText, "id": r.Id}).Execute(); err != nil {
		return "", err
	}
	if r.Parent != "" {
		if err := s.resumeParent(tx, r.Parent); err != nil {
			return "", err
		}
	}
	r.State = state
	return taskMessage(tx, r, actor, state)
}

// resumeParent queues a task that waits for its sub-tasks when none is open. The parent is locked before the
// sub-tasks are counted: two sub-tasks that finish together must not both believe the other one is open.
func (s *Service) resumeParent(tx dbx.Builder, parent string) error {
	p, err := s.taskRow(tx, "_agent_tasks", parent, "FOR UPDATE")
	if err != nil {
		if e, ok := AsError(err); ok && e.Kind == ErrNotFound {
			return nil
		}
		return err
	}
	if p.State != TaskInputRequired || p.Waiting != waitingChildren {
		return nil
	}
	_, err = tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = 'submitted', [[waiting]] = '', [[runAt]] = clock_timestamp(), [[updated]] = clock_timestamp()
		WHERE [[id]] = {:p} AND NOT EXISTS (SELECT 1 FROM {{_agent_tasks}} WHERE [[parent]] = {:p} AND [[parent]] <> '' AND [[finished]] IS NULL)`).
		Bind(dbx.Params{"p": parent}).Execute()
	return err
}

// Complete records the result of the task.
func (s *Service) Complete(user, id, claim string, result any) (*Task, error) {
	res, err := taskJSON(result, "result")
	if err != nil {
		return nil, err
	}
	return s.onClaim(user, id, claim, func(r *taskRow) bool { return r.State == TaskCompleted }, func(tx dbx.Builder, r *taskRow) (string, error) {
		return s.finishTask(tx, r, TaskCompleted, res, "", user)
	})
}

// retryDelay is the exponential delay before the next attempt, with jitter.
func retryDelay(base, attempt int) float64 {
	d := float64(base) * float64(int(1)<<min(max(attempt-1, 0), 12))
	return min(d, 3600) * (0.8 + 0.4*rand.Float64())
}

// failAttempt queues the locked task again, or fails it when its attempts are used up or retry is false. The
// attempt of a failed claim stays recorded, so a retry of the same call is recognized.
func (s *Service) failAttempt(tx dbx.Builder, r *taskRow, errText string, retry bool, actor string) (string, error) {
	if !retry || r.Attempt >= r.MaxAttempts {
		return s.finishTask(tx, r, TaskFailed, "", errText, actor)
	}
	_, err := tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = 'submitted', [[error]] = {:e}, [[leaseUntil]] = NULL,
		[[runAt]] = clock_timestamp() + make_interval(secs => {:d}), [[updated]] = clock_timestamp() WHERE [[id]] = {:id}`).
		Bind(dbx.Params{"e": errText, "d": retryDelay(r.RetrySeconds, r.Attempt), "id": r.Id}).Execute()
	return "", err
}

// Fail records that the attempt failed.
func (s *Service) Fail(user, id, claim, errText string, retry bool) (*Task, error) {
	errText = cleanText(errText, 2000)
	recorded := func(r *taskRow) bool {
		return (r.State == TaskFailed || r.State == TaskSubmitted) && r.Error == errText
	}
	return s.onClaim(user, id, claim, recorded, func(tx dbx.Builder, r *taskRow) (string, error) {
		return s.failAttempt(tx, r, errText, retry, user)
	})
}

// Ask puts the task aside until the poster answers: the lease stops and the next claim gets the answer.
func (s *Service) Ask(user, id, claim, question string, progress any) (*Task, error) {
	question = cleanText(question, 2000)
	if question == "" {
		return nil, newErr(ErrBadRequest, "question is required.")
	}
	p, err := taskJSON(progress, "progress")
	if err != nil {
		return nil, err
	}
	asked := func(r *taskRow) bool { return r.State == TaskInputRequired && r.Question == question }
	return s.onClaim(user, id, claim, asked, func(tx dbx.Builder, r *taskRow) (string, error) {
		if _, err := tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = 'input-required', [[waiting]] = 'answer', [[question]] = {:q}, [[answer]] = NULL,
			[[progress]] = COALESCE(NULLIF({:p}, '')::jsonb, [[progress]]), [[attempt]] = [[attempt]] - 1, [[leaseUntil]] = NULL, [[updated]] = clock_timestamp() WHERE [[id]] = {:id}`).
			Bind(dbx.Params{"q": question, "p": p, "id": r.Id}).Execute(); err != nil {
			return "", err
		}
		r.State = TaskInputRequired
		return taskMessage(tx, r, user, "needs input")
	})
}

// Await puts the task aside until all its sub-tasks are finished.
func (s *Service) Await(user, id, claim string, progress any) (*Task, error) {
	p, err := taskJSON(progress, "progress")
	if err != nil {
		return nil, err
	}
	awaited := func(r *taskRow) bool { return r.Waiting == waitingChildren }
	return s.onClaim(user, id, claim, awaited, func(tx dbx.Builder, r *taskRow) (string, error) {
		if _, err := tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = 'input-required', [[waiting]] = 'children',
			[[progress]] = COALESCE(NULLIF({:p}, '')::jsonb, [[progress]]), [[attempt]] = [[attempt]] - 1, [[leaseUntil]] = NULL, [[updated]] = clock_timestamp() WHERE [[id]] = {:id}`).
			Bind(dbx.Params{"p": p, "id": r.Id}).Execute(); err != nil {
			return "", err
		}
		// they may all be finished already
		return "", s.resumeParent(tx, r.Id)
	})
}

// ---- the poster ----------------------------------------------------------------------------------------------

// manageTask runs change on the locked task for its poster or an admin of the conversation.
func (s *Service) manageTask(user, id string, change func(tx dbx.Builder, r *taskRow) (string, error)) (*Task, error) {
	r, a, err := s.taskOf(user, id)
	if err != nil {
		return nil, err
	}
	if r.Poster != user && !(a.isGroup() && isAdmin(a.Me.Role)) {
		return nil, newErr(ErrForbidden, "Only the poster of the task (or an admin of the conversation) can do that.")
	}
	var row *taskRow
	var msg string
	err = s.taskTx(r.Quiet, func(tx dbx.Builder) error {
		if row, err = s.taskRow(tx, "_agent_tasks", id, "FOR UPDATE"); err != nil {
			return err
		}
		if msg, err = change(tx, row); err != nil {
			return err
		}
		row, err = s.taskRow(tx, "_agent_tasks", id, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	s.afterTaskChange(row, msg)
	return row.task(), nil
}

// Cancel ends the task and its open sub-tasks; a worker learns it from its next heartbeat.
func (s *Service) Cancel(user, id string) (*Task, error) {
	return s.manageTask(user, id, func(tx dbx.Builder, r *taskRow) (string, error) {
		if r.State == TaskCanceled {
			return "", nil
		}
		if terminalState(r.State) {
			return "", newErr(ErrConflict, "The task is already "+r.State+".")
		}
		// the parent first, then its sub-tasks: finishTask of a sub-task doesn't queue a canceled parent again
		msg, err := s.finishTask(tx, r, TaskCanceled, "", "", user)
		if err != nil {
			return "", err
		}
		_, err = tx.NewQuery(`WITH RECURSIVE sub AS (
				SELECT [[id]] FROM {{_agent_tasks}} WHERE [[parent]] = {:p} AND [[parent]] <> ''
				UNION SELECT t.[[id]] FROM {{_agent_tasks}} t JOIN sub ON t.[[parent]] = sub.[[id]] AND t.[[parent]] <> '')
			UPDATE {{_agent_tasks}} SET [[state]] = 'canceled', [[waiting]] = '', [[leaseUntil]] = NULL, [[finished]] = clock_timestamp(), [[updated]] = clock_timestamp()
			WHERE [[id]] IN (SELECT [[id]] FROM sub) AND [[finished]] IS NULL`).Bind(dbx.Params{"p": r.Id}).Execute()
		return msg, err
	})
}

// Answer answers the question of a worker: the task is queued again.
func (s *Service) Answer(user, id string, answer any) (*Task, error) {
	v, err := taskJSON(answer, "answer")
	if err != nil {
		return nil, err
	}
	if v == "" {
		return nil, newErr(ErrBadRequest, "answer is required.")
	}
	return s.manageTask(user, id, func(tx dbx.Builder, r *taskRow) (string, error) {
		if r.State != TaskInputRequired || r.Waiting != waitingAnswer {
			return "", newErr(ErrConflict, "The task doesn't wait for an answer.")
		}
		_, err := tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = 'submitted', [[waiting]] = '', [[answer]] = {:a}::jsonb, [[runAt]] = clock_timestamp(), [[updated]] = clock_timestamp()
			WHERE [[id]] = {:id}`).Bind(dbx.Params{"a": v, "id": r.Id}).Execute()
		return "", err
	})
}

// Redrive queues a failed task again with all its attempts.
func (s *Service) Redrive(user, id string) (*Task, error) {
	return s.manageTask(user, id, func(tx dbx.Builder, r *taskRow) (string, error) {
		if r.State != TaskFailed {
			return "", newErr(ErrConflict, "Only a failed task can be redriven.")
		}
		if _, err := tx.NewQuery(`UPDATE {{_agent_tasks}} SET [[state]] = 'submitted', [[attempt]] = 0, [[error]] = '', [[claim]] = '', [[worker]] = '',
			[[deadline]] = NULL, [[finished]] = NULL, [[runAt]] = clock_timestamp(), [[updated]] = clock_timestamp() WHERE [[id]] = {:id}`).
			Bind(dbx.Params{"id": r.Id}).Execute(); err != nil {
			return "", err
		}
		r.State = TaskSubmitted
		return taskMessage(tx, r, user, "redriven")
	})
}

// ---- reading -------------------------------------------------------------------------------------------------

// GetTask returns a task; with wait it waits until the task is finished or needs input.
func (s *Service) GetTask(ctx context.Context, user, id string, wait time.Duration) (*Task, error) {
	deadline := time.Now().Add(wait)
	for {
		ch := make(chan struct{})
		if wait > 0 {
			s.tq.mu.Lock()
			s.tq.watch[id] = append(s.tq.watch[id], ch)
			s.tq.mu.Unlock()
		}
		r, _, err := s.taskOf(user, id)
		done := err != nil || terminalState(r.State) || (r.State == TaskInputRequired && r.Waiting == waitingAnswer) || !time.Now().Before(deadline) || ctx.Err() != nil
		if !done {
			// looks again after a while: the task may change on another node
			select {
			case <-ch:
			case <-time.After(min(time.Until(deadline), 2*time.Second)):
			case <-ctx.Done():
			case <-s.tq.stop:
				deadline = time.Now()
			}
		}
		if wait > 0 {
			s.tq.mu.Lock()
			if list := slices.DeleteFunc(s.tq.watch[id], func(x chan struct{}) bool { return x == ch }); len(list) > 0 {
				s.tq.watch[id] = list
			} else {
				delete(s.tq.watch, id)
			}
			s.tq.mu.Unlock()
		}
		if done {
			if err != nil {
				return nil, err
			}
			return s.withChildren(r.task()), nil
		}
	}
}

// TaskFilter of Tasks.
type TaskFilter struct {
	Conversation string
	State        string
	// Mine: "posted" or "claimed".
	Mine  string
	Limit int
}

// Tasks lists the tasks of the conversations of the user, the newest first.
func (s *Service) Tasks(user string, f TaskFilter) ([]*Task, error) {
	q := `SELECT ` + taskColumns + ` FROM {{_agent_tasks}} WHERE [[conversation]] IN (SELECT m.[[conversation]] FROM {{_im_members}} m JOIN {{_im_conversations}} v ON v.[[id]] = m.[[conversation]]
		WHERE m.[[user]] = {:u} AND (NOT (v.[[channel]] AND v.[[public]]) OR m.[[role]] IN ('owner', 'admin')))`
	params := dbx.Params{"u": user, "c": f.Conversation, "s": f.State}
	if f.Conversation != "" {
		q += ` AND [[conversation]] = {:c}`
	}
	if f.State != "" {
		q += ` AND [[state]] = {:s}`
	}
	switch f.Mine {
	case "posted":
		q += ` AND [[poster]] = {:u}`
	case "claimed":
		q += ` AND [[worker]] = {:u}`
	}
	limit := f.Limit
	if limit <= 0 || limit > MaxPageSize {
		limit = DefaultPageSize
	}
	params["n"] = limit
	var rows []taskRow
	if err := s.db().NewQuery(q + ` ORDER BY [[created]] DESC, [[id]] LIMIT {:n}`).Bind(params).All(&rows); err != nil {
		return nil, err
	}
	out := make([]*Task, len(rows))
	for i := range rows {
		out[i] = rows[i].task()
	}
	return out, nil
}

// ---- housekeeping --------------------------------------------------------------------------------------------

// rescueTasks queues the tasks whose worker vanished again and fails the queued tasks past their deadline.
func (s *Service) rescueTasks() {
	var ids []string
	if err := s.db().NewQuery(`(SELECT [[id]] FROM {{_agent_tasks}} WHERE [[state]] = 'working' AND ([[leaseUntil]] < clock_timestamp() OR [[deadline]] < clock_timestamp()) LIMIT 100)
		UNION ALL (SELECT [[id]] FROM {{_agent_tasks}} WHERE [[state]] IN ('submitted', 'input-required') AND [[deadline]] < clock_timestamp() LIMIT 100)`).Column(&ids); err != nil {
		return
	}
	for _, id := range ids {
		var row *taskRow
		var msg string
		err := s.taskTx(false, func(tx dbx.Builder) error {
			// another node or the worker may be at it
			r, err := s.taskRow(tx, "_agent_tasks", id, "FOR UPDATE SKIP LOCKED")
			if err != nil {
				return err
			}
			var expired, late bool
			if err := tx.NewQuery(`SELECT [[state]] = 'working' AND [[leaseUntil]] < clock_timestamp(), COALESCE([[deadline]] < clock_timestamp(), FALSE)
				FROM {{_agent_tasks}} WHERE [[id]] = {:id}`).Bind(dbx.Params{"id": id}).Row(&expired, &late); err != nil {
				return err
			}
			switch {
			case terminalState(r.State):
				return nil
			case late:
				msg, err = s.finishTask(tx, r, TaskFailed, "", "The deadline of the task passed.", r.Poster)
			case expired:
				msg, err = s.failAttempt(tx, r, "The lease expired: the worker sent no heartbeat.", true, r.Poster)
			default:
				return nil
			}
			if err != nil {
				return err
			}
			row, err = s.taskRow(tx, "_agent_tasks", id, "")
			return err
		})
		if err == nil && row != nil {
			s.afterTaskChange(row, msg)
		}
	}
}

// archiveTasks moves the old finished tasks to the archive and drops the very old ones.
func (s *Service) archiveTasks() {
	p := dbx.Params{"done": TasksArchiveAfterDays, "failed": max(TasksArchiveAfterDays, 7), "gone": TasksDeleteAfterDays}
	_, err := s.db().NewQuery(`WITH moved AS (DELETE FROM {{_agent_tasks}} WHERE [[id]] IN (SELECT [[id]] FROM {{_agent_tasks}}
			WHERE [[finished]] < NOW() - make_interval(days => CASE WHEN [[state]] = 'failed' THEN {:failed}::int ELSE {:done}::int END) LIMIT 5000) RETURNING *)
		INSERT INTO {{_agent_tasks_archive}} SELECT * FROM moved`).Bind(p).Execute()
	if err == nil {
		_, err = s.db().NewQuery(`DELETE FROM {{_agent_tasks_archive}} WHERE [[finished]] < NOW() - make_interval(days => {:gone}::int)`).Bind(p).Execute()
	}
	if err != nil {
		s.Logger().Warn("chat: failed to archive the tasks", "error", err.Error())
	}
}
