package imsvc

import (
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"time"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// The ingest queue protects the database from bursts (a hot group chat where hundreds of users write at once).
//
// Without it every message is a transaction that locks the conversation row (to take the next seq) and runs a
// handful of statements: the writers of a hot conversation are serialized and the connection pool is exhausted.
// With it the senders put their message into a bounded queue and one worker commits them in batches (group commit):
//
//   - one UPDATE per conversation of the batch reserves a range of seq numbers (lastSeq += n)
//   - one multi row INSERT stores all the messages of the batch
//   - one transaction (one WAL flush) for everything
//
// A sender gets its answer only after the commit, so an accepted message is never lost (no write-behind for
// messages). When the queue is full the request fails at once with a "busy" error (load shedding): the client
// retries with the same clientId, which is idempotent.
//
// This is the same idea as the group commit of databases and of the streaming ingestion engines, kept in process
// so the service stays a single binary. The database remains the only source of truth.

const (
	ingestQueueSize = 8192
	ingestBatchMax  = 256
	ingestBatchWait = 3 * time.Millisecond
	ingestTimeout   = 20 * time.Second
)

type sendRes struct {
	msg *Message
	err error
}

type sendReq struct {
	conv, sender, clientId, body, replyTo, meta string
	members                                     []string
	collab                                      collabMeta
	agent                                       bool
	done                                        chan sendRes
}

type ingest struct {
	s    *Service
	q    chan *sendReq
	stop chan struct{}
	wg   sync.WaitGroup
}

func newIngest(s *Service) *ingest {
	in := &ingest{s: s, q: make(chan *sendReq, ingestQueueSize), stop: make(chan struct{})}
	in.wg.Add(1)
	go in.loop()
	return in
}

// submit queues a message and waits for its commit.
func (in *ingest) submit(r *sendReq) (*Message, error) {
	r.done = make(chan sendRes, 1)
	select {
	case <-in.stop:
		return nil, newErr(ErrBusy, "The chat service is shutting down, retry in a moment.")
	default:
	}
	select {
	case in.q <- r:
	default:
		return nil, newErr(ErrBusy, "The chat service is busy, retry in a moment.")
	}
	select {
	case res := <-r.done:
		return res.msg, res.err
	case <-time.After(ingestTimeout):
		return nil, newErr(ErrBusy, "The message could not be stored in time, retry with the same clientId.")
	}
}

func (in *ingest) close() {
	close(in.stop)
	in.wg.Wait()
}

func (in *ingest) loop() {
	defer in.wg.Done()
	for {
		var first *sendReq
		select {
		case first = <-in.q:
		case <-in.stop:
			// drain what was accepted
			for {
				select {
				case r := <-in.q:
					in.flush([]*sendReq{r})
				default:
					return
				}
			}
		}
		batch := append(make([]*sendReq, 0, ingestBatchMax), first)
		timer := time.NewTimer(ingestBatchWait)
	collect:
		for len(batch) < ingestBatchMax {
			select {
			case r := <-in.q:
				batch = append(batch, r)
			case <-timer.C:
				break collect
			}
		}
		timer.Stop()
		in.flush(batch)
	}
}

func fail(batch []*sendReq, err error) {
	for _, r := range batch {
		r.done <- sendRes{err: err}
	}
}

type insertedRow struct {
	Id      string `db:"id"`
	Rev     int64  `db:"rev"`
	Conv    string `db:"conversation"`
	Seq     int64  `db:"seq"`
	Created string `db:"created"`
}

func (in *ingest) flush(batch []*sendReq) {
	s := in.s

	// per conversation: the requests in arrival order
	byConv := map[string][]*sendReq{}
	for _, r := range batch {
		byConv[r.conv] = append(byConv[r.conv], r)
	}
	convs := make([]string, 0, len(byConv))
	for c := range byConv {
		convs = append(convs, c)
	}
	sort.Strings(convs) // fixed lock order: no deadlocks between the batches and the other writers

	seqOf := map[*sendReq]int64{}
	rows := map[string]insertedRow{} // conv|seq -> row

	// the statements take the batch as one JSON parameter: their text never changes, so they are parsed once
	// H: somebody who is not an agent wrote, A: the messages of agents after the last one of them
	type convRange struct {
		C string `json:"c"`
		N int    `json:"n"`
		H bool   `json:"h"`
		A int    `json:"a"`
	}
	type newMessage struct {
		C string `json:"c"`
		S int64  `json:"s"`
		U string `json:"u"`
		K string `json:"k"`
		B string `json:"b"`
		R string `json:"r"`
		M string `json:"m"`
	}
	ranges := make([]convRange, len(convs))
	for i, c := range convs {
		ranges[i] = convRange{C: c, N: len(byConv[c])}
		for _, r := range byConv[c] {
			if r.agent {
				ranges[i].A++
			} else {
				ranges[i].H, ranges[i].A = true, 0
			}
		}
	}
	rangesJSON, err := json.Marshal(ranges)
	if err != nil {
		fail(batch, err)
		return
	}

	err = s.app.RunInTransaction(func(tx core.App) error {
		// lock the rows in a fixed order (the UPDATE below doesn't guarantee one): no deadlocks with the other nodes
		var locked []string
		if err := tx.DB().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[id]] IN (SELECT v.c FROM jsonb_to_recordset({:v}::jsonb) AS v(c text))
			ORDER BY [[id]] FOR NO KEY UPDATE`).Bind(dbx.Params{"v": string(rangesJSON)}).Column(&locked); err != nil {
			return err
		}
		var reserved []struct {
			Id      string `db:"id"`
			LastSeq int64  `db:"lastSeq"`
		}
		if err := tx.DB().NewQuery(`UPDATE {{_im_conversations}} AS c SET [[lastSeq]] = c.[[lastSeq]] + v.n, [[lastAt]] = NOW(),
			[[agentStreak]] = CASE WHEN v.h OR c.[[lastAt]] < NOW() - make_interval(secs => {:reset}) THEN v.a ELSE c.[[agentStreak]] + v.a END
			FROM jsonb_to_recordset({:v}::jsonb) AS v(c text, n bigint, h boolean, a bigint) WHERE c.[[id]] = v.c RETURNING c.[[id]], c.[[lastSeq]]`).
			Bind(dbx.Params{"v": string(rangesJSON), "reset": AgentStreakResetSeconds}).All(&reserved); err != nil {
			return err
		}
		if len(reserved) != len(convs) {
			return newErr(ErrNotFound, "Conversation not found.")
		}
		for _, row := range reserved {
			reqs := byConv[row.Id]
			for i, r := range reqs {
				seqOf[r] = row.LastSeq - int64(len(reqs)) + int64(i) + 1
			}
		}

		messages := make([]newMessage, 0, len(batch))
		for _, c := range convs {
			for _, r := range byConv[c] {
				messages = append(messages, newMessage{C: c, S: seqOf[r], U: r.sender, K: r.clientId, B: r.body, R: r.replyTo, M: r.meta})
			}
		}
		messagesJSON, err := json.Marshal(messages)
		if err != nil {
			return err
		}
		var inserted []insertedRow
		if err := tx.DB().NewQuery(`INSERT INTO {{_im_messages}} ([[conversation]], [[seq]], [[sender]], [[kind]], [[clientId]], [[body]], [[replyTo]], [[metadata]])
			SELECT v.c, v.s, v.u, 'text', v.k, v.b, v.r, v.m::jsonb FROM jsonb_to_recordset({:v}::jsonb) AS v(c text, s bigint, u text, k text, b text, r text, m text)
			ON CONFLICT ([[conversation]], [[sender]], [[clientId]]) WHERE [[clientId]] <> '' DO NOTHING
			RETURNING [[id]], [[rev]], [[conversation]], [[seq]], ` + ts("[[created]]") + ` AS [[created]]`).
			Bind(dbx.Params{"v": string(messagesJSON)}).All(&inserted); err != nil {
			return err
		}
		for _, r := range inserted {
			rows[fmt.Sprintf("%s|%d", r.Conv, r.Seq)] = r
		}
		return nil
	})
	if err != nil {
		fail(batch, err)
		return
	}

	// answer in the order of the seq, publish from here so the members get a conversation in order
	for _, c := range convs {
		for _, r := range byConv[c] {
			seq := seqOf[r]
			row, ok := rows[fmt.Sprintf("%s|%d", c, seq)]
			if !ok {
				// the clientId was stored by a concurrent retry (the seq is skipped: seq numbers are increasing, not gapless)
				m, err := s.byClientId(c, r.sender, r.clientId)
				if m != nil {
					m = s.withStatus(r.sender, m) // it may be delivered or read by now
				}
				r.done <- sendRes{msg: m, err: err}
				continue
			}
			meta := json.RawMessage("{}")
			if r.meta != "" {
				meta = json.RawMessage(r.meta)
			}
			m := &Message{Rev: row.Rev, Id: row.Id, Conversation: c, Seq: seq, Sender: r.sender, Kind: MessageText, ClientId: r.clientId,
				Body: r.body, ReplyTo: r.replyTo, Metadata: meta, Type: r.collab.Type, To: r.collab.To, Reactions: []Reaction{}, Status: StatusSent, Created: row.Created}
			// the sender has obviously received and read what they sent (written behind, see marks.go)
			s.noteMark(c, r.sender, seq, seq)
			s.Hub.Publish(r.members, Event{"type": "message", "message": m})
			s.pushMessage(c, m, r.members)
			if hook := s.OnMessage; hook != nil {
				hook(c, m, r.members)
			}
			r.done <- sendRes{msg: m}
		}
	}
}
