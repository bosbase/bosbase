package imsvc

import (
	"sync"
	"time"

	"dbx"
)

// A hot conversation is read on every message (is the sender a member? who gets the message?). The membership of a
// conversation is cached for a few seconds, and dropped at once when this node changes it. On a cluster, a
// membership change made by another node is seen after at most convCacheTTL (a removed member can still post for
// that long); the operations that manage a group always read the database.

const (
	convCacheTTL = 5 * time.Second
	convCacheMax = 20000
)

type cachedConv struct {
	at      time.Time
	conv    convInfo
	members []memberRow
}

type convCache struct {
	mu sync.RWMutex
	m  map[string]*cachedConv
}

func (s *Service) invalidate(conversation string) {
	s.cc.mu.Lock()
	delete(s.cc.m, conversation)
	s.cc.mu.Unlock()
}

func (s *Service) loadConv(conversation string, fresh bool) (*cachedConv, error) {
	if !fresh {
		s.cc.mu.RLock()
		c := s.cc.m[conversation]
		s.cc.mu.RUnlock()
		if c != nil && time.Since(c.at) < convCacheTTL {
			return c, nil
		}
	}
	c := &cachedConv{at: time.Now()}
	if err := s.db().NewQuery(`SELECT [[id]], [[kind]], [[name]], [[description]], [[announcement]], [[encrypted]], [[createdBy]], [[lastSeq]], [[channel]] FROM {{_im_conversations}} WHERE [[id]] = {:c}`).
		Bind(dbx.Params{"c": conversation}).One(&c.conv); err != nil {
		return nil, newErr(ErrNotFound, "Conversation not found.")
	}
	if err := s.db().NewQuery(`SELECT ` + memberColumns + ` FROM {{_im_members}} WHERE [[conversation]] = {:c} ORDER BY [[joined]], [[user]]`).
		Bind(dbx.Params{"c": conversation}).All(&c.members); err != nil {
		return nil, err
	}
	s.cc.mu.Lock()
	if len(s.cc.m) >= convCacheMax {
		s.cc.m = map[string]*cachedConv{}
	}
	s.cc.m[conversation] = c
	s.cc.mu.Unlock()
	return c, nil
}
