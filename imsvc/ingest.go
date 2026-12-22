package imsvc

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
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

	err := s.app.RunInTransaction(func(tx core.App) error {
		for _, c := range convs {
			reqs := byConv[c]
			var last int64
			if err := tx.DB().NewQuery(`UPDATE {{_im_conversations}} SET [[lastSeq]] = [[lastSeq]] + {:n}, [[lastAt]] = NOW()
				WHERE [[id]] = {:c} RETURNING [[lastSeq]]`).Bind(dbx.Params{"n": len(reqs), "c": c}).Row(&last); err != nil {
				return err
			}
			for i, r := range reqs {
				seqOf[r] = last - int64(len(reqs)) + int64(i) + 1
			}
		}

		params := dbx.Params{}
		values := make([]string, 0, len(batch))
		i := 0
		for _, c := range convs {
			for _, r := range byConv[c] {
				p := func(k string) string { return fmt.Sprintf("{:%s%d}", k, i) }
				values = append(values, fmt.Sprintf("(%s, %s, %s, 'text', %s, %s, %s, %s::jsonb)", p("c"), p("s"), p("u"), p("k"), p("b"), p("r"), p("m")))
				params[fmt.Sprintf("c%d", i)] = c
				params[fmt.Sprintf("s%d", i)] = seqOf[r]
				params[fmt.Sprintf("u%d", i)] = r.sender
				params[fmt.Sprintf("k%d", i)] = r.clientId
				params[fmt.Sprintf("b%d", i)] = r.body
				params[fmt.Sprintf("r%d", i)] = r.replyTo
				params[fmt.Sprintf("m%d", i)] = r.meta
				i++
			}
		}
		var inserted []insertedRow
		err := tx.DB().NewQuery(`INSERT INTO {{_im_messages}} ([[conversation]], [[seq]], [[sender]], [[kind]], [[clientId]], [[body]], [[replyTo]], [[metadata]])
			VALUES ` + strings.Join(values, ", ") + `
			ON CONFLICT ([[conversation]], [[sender]], [[clientId]]) WHERE [[clientId]] <> '' DO NOTHING
			RETURNING [[id]], [[rev]], [[conversation]], [[seq]], ` + ts("[[created]]") + ` AS [[created]]`).Bind(params).All(&inserted)
		if err != nil {
			return err
		}
		for _, r := range inserted {
			rows[fmt.Sprintf("%s|%d", r.Conv, r.Seq)] = r
		}
		return nil
	})
	if err != nil {
		for _, r := range batch {
			r.done <- sendRes{err: err}
		}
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
				Body: r.body, ReplyTo: r.replyTo, Metadata: meta, Reactions: []Reaction{}, Status: StatusSent, Created: row.Created}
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
