package imsvc

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dbx"
)

// Delivered and read watermarks are written behind: every client confirms every message (a group of 256 members
// would write 256 rows and run a few aggregate queries per message). The confirmations are merged in memory (a
// watermark only grows, so the merge is a max) and flushed in one statement every markFlushEvery. The group wide
// watermark that the senders see is computed once per conversation and flush, and published only when it moved.
//
// A crash loses at most markFlushEvery of confirmations; the clients confirm again when they reconnect.

const (
	markFlushEvery = 250 * time.Millisecond
	markChunk      = 200
	publishedMax   = 20000
)

type markKey struct{ conv, user string }
type markVal struct{ delivered, read int64 }

type marks struct {
	mu        sync.Mutex
	pending   map[markKey]markVal
	published map[string]markVal // conversation -> the group wide watermarks the members were told
	stop      chan struct{}
	wg        sync.WaitGroup

	flushMu sync.Mutex
	started atomic.Uint64 // flushes that took the pending watermarks
}

func newMarks(s *Service) *marks {
	m := &marks{pending: map[markKey]markVal{}, published: map[string]markVal{}, stop: make(chan struct{})}
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		t := time.NewTicker(markFlushEvery)
		defer t.Stop()
		sweep := time.NewTicker(time.Minute)
		defer sweep.Stop()
		for {
			select {
			case <-t.C:
				s.FlushMarks()
			case <-sweep.C:
				s.sweepLimiter()
			case <-m.stop:
				s.FlushMarks()
				return
			}
		}
	}()
	return m
}

// noteMark records that the user received (delivered) and / or read the conversation up to a seq.
func (s *Service) noteMark(conv, user string, delivered, read int64) {
	if read > delivered {
		delivered = read // read implies delivered
	}
	m := s.mq
	m.mu.Lock()
	k := markKey{conv, user}
	v := m.pending[k]
	if delivered > v.delivered {
		v.delivered = delivered
	}
	if read > v.read {
		v.read = read
	}
	m.pending[k] = v
	m.mu.Unlock()
}

// FlushMarks writes the pending watermarks and publishes the group wide watermarks that moved. Everything noted
// before the call is written when it returns. Concurrent callers share a flush instead of queueing one each.
func (s *Service) FlushMarks() {
	m := s.mq
	ticket := m.started.Load()
	m.flushMu.Lock()
	defer m.flushMu.Unlock()
	if m.started.Load() > ticket {
		return // a flush that started after this call has finished
	}
	m.started.Add(1)

	m.mu.Lock()
	pending := m.pending
	m.pending = map[markKey]markVal{}
	m.mu.Unlock()
	if len(pending) == 0 {
		return
	}

	keys := make([]markKey, 0, len(pending))
	touched := map[string]struct{}{}
	for k := range pending {
		keys = append(keys, k)
		touched[k.conv] = struct{}{}
	}
	for start := 0; start < len(keys); start += markChunk {
		end := start + markChunk
		if end > len(keys) {
			end = len(keys)
		}
		type mark struct {
			C string `json:"c"`
			U string `json:"u"`
			D int64  `json:"d"`
			R int64  `json:"r"`
		}
		chunk := make([]mark, 0, end-start)
		for _, k := range keys[start:end] {
			chunk = append(chunk, mark{C: k.conv, U: k.user, D: pending[k].delivered, R: pending[k].read})
		}
		// one JSON parameter: the text of the statement never changes, so it is parsed once
		raw, err := json.Marshal(chunk)
		if err == nil {
			// LEAST(.., lastSeq): a client can't confirm a message that doesn't exist. The conversation is looked up
			// with a subquery: joined in FROM, the planner can use only the conversation of the primary key of the
			// members and then reads every member of a large channel for every row
			const last = `(SELECT c.[[lastSeq]] FROM {{_im_conversations}} c WHERE c.[[id]] = v.c)`
			_, err = s.db().NewQuery(`UPDATE {{_im_members}} AS m SET
					[[delivered]] = GREATEST(m.[[delivered]], LEAST(v.d, ` + last + `)),
					[[read]]      = GREATEST(m.[[read]], LEAST(v.r, ` + last + `))
				FROM jsonb_to_recordset({:v}::jsonb) AS v(c text, u text, d bigint, r bigint)
				WHERE m.[[conversation]] = v.c AND m.[[user]] = v.u`).Bind(dbx.Params{"v": string(raw)}).Execute()
		}
		if err != nil {
			// put them back, they are tried again with the next flush
			m.mu.Lock()
			for _, k := range keys[start:end] {
				cur, v := m.pending[k], pending[k]
				if v.delivered > cur.delivered {
					cur.delivered = v.delivered
				}
				if v.read > cur.read {
					cur.read = v.read
				}
				m.pending[k] = cur
			}
			m.mu.Unlock()
			s.app.Logger().Warn("chat: failed to flush the receipts", "error", err.Error())
			return
		}
	}

	// group wide watermarks of the touched conversations, one query
	convs := make([]string, 0, len(touched))
	params := dbx.Params{}
	holders := make([]string, 0, len(touched))
	for c := range touched {
		params[fmt.Sprintf("x%d", len(convs))] = c
		holders = append(holders, fmt.Sprintf("{:x%d}", len(convs)))
		convs = append(convs, c)
	}
	var rows []struct {
		Conversation string `db:"conversation"`
		Delivered    int64  `db:"delivered"`
		Read         int64  `db:"read"`
	}
	// channels have no receipts: the watermark of thousands of subscribers is not computed
	if err := s.db().NewQuery(`SELECT m.[[conversation]], MIN(m.[[delivered]]) AS [[delivered]], MIN(m.[[read]]) AS [[read]] FROM {{_im_conversations}} c
		JOIN {{_im_members}} m ON m.[[conversation]] = c.[[id]]
		WHERE c.[[id]] IN (` + strings.Join(holders, ",") + `) AND NOT c.[[channel]] GROUP BY m.[[conversation]]`).Bind(params).All(&rows); err != nil {
		return
	}
	for _, r := range rows {
		m.mu.Lock()
		if len(m.published) > publishedMax {
			m.published = map[string]markVal{}
		}
		prev := m.published[r.Conversation]
		m.published[r.Conversation] = markVal{r.Delivered, r.Read}
		m.mu.Unlock()

		if r.Delivered <= prev.delivered && r.Read <= prev.read {
			continue
		}
		members := s.memberIds(r.Conversation)
		if r.Delivered > prev.delivered {
			s.Hub.Publish(members, Event{"type": "receipt", "conversation": r.Conversation, "kind": "delivered", "seq": r.Delivered})
		}
		if r.Read > prev.read {
			s.Hub.Publish(members, Event{"type": "receipt", "conversation": r.Conversation, "kind": "read", "seq": r.Read})
		}
	}
}

// sweepLimiter forgets the rate limit entries of the users and conversations that were quiet for longer than the
// window of the limit (forgetting earlier would reset the limit).
func (s *Service) sweepLimiter() {
	now := time.Now()
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	for k, list := range s.rl {
		if len(list) == 0 || list[len(list)-1].Before(now.Add(-max(s.rlKeep[k], 2*time.Minute))) {
			delete(s.rl, k)
			delete(s.rlKeep, k)
		}
	}
}
