package imsvc

import (
	"fmt"
	"strings"
	"sync"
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

// FlushMarks writes the pending watermarks and publishes the group wide watermarks that moved.
func (s *Service) FlushMarks() {
	m := s.mq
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
		params := dbx.Params{}
		values := make([]string, 0, end-start)
		for i, k := range keys[start:end] {
			v := pending[k]
			values = append(values, fmt.Sprintf("({:c%[1]d}::text, {:u%[1]d}::text, {:d%[1]d}::bigint, {:r%[1]d}::bigint)", i))
			params[fmt.Sprintf("c%d", i)] = k.conv
			params[fmt.Sprintf("u%d", i)] = k.user
			params[fmt.Sprintf("d%d", i)] = v.delivered
			params[fmt.Sprintf("r%d", i)] = v.read
		}
		// LEAST(.., lastSeq): a client can't confirm a message that doesn't exist
		_, err := s.db().NewQuery(`UPDATE {{_im_members}} AS m SET
				[[delivered]] = GREATEST(m.[[delivered]], LEAST(v.d, c.[[lastSeq]])),
				[[read]]      = GREATEST(m.[[read]], LEAST(v.r, c.[[lastSeq]]))
			FROM (VALUES ` + strings.Join(values, ", ") + `) AS v(cv, uv, d, r)
			JOIN {{_im_conversations}} c ON c.[[id]] = v.cv
			WHERE m.[[conversation]] = v.cv AND m.[[user]] = v.uv`).Bind(params).Execute()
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
	if err := s.db().NewQuery(`SELECT [[conversation]], MIN([[delivered]]) AS [[delivered]], MIN([[read]]) AS [[read]] FROM {{_im_members}}
		WHERE [[conversation]] IN (` + strings.Join(holders, ",") + `) GROUP BY [[conversation]]`).Bind(params).All(&rows); err != nil {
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

// sweepLimiter forgets the rate limit entries of the users and conversations that were quiet for a while.
func (s *Service) sweepLimiter() {
	cutoff := time.Now().Add(-2 * time.Minute)
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	for k, list := range s.rl {
		if len(list) == 0 || list[len(list)-1].Before(cutoff) {
			delete(s.rl, k)
		}
	}
}
