package imsvc

import (
	"strconv"
	"sync"
	"time"

	"dbx"
	"golang.org/x/sync/singleflight"
)

// A hot conversation is read on every message (who gets the message?). The conversation and the ids of its members
// are cached for a few seconds, and dropped at once when this node changes them. Concurrent misses of a conversation
// share one load: without that, thousands of clients catching up on a large channel would each load all its members.
// The row of the user who asks is not cached: it is one primary key lookup, so a removed member is refused at once.
// On a cluster, a membership change made by another node reaches the fan out after at most convCacheTTL.

const (
	convCacheTTL = 5 * time.Second
	convCacheMax = 20000
)

type cachedConv struct {
	at      time.Time
	conv    convInfo
	members []string // shared by all the readers: never modify it
}

type convCache struct {
	mu     sync.RWMutex
	m      map[string]*cachedConv
	gen    map[string]uint64 // grows with every invalidation: an older load must not be cached or joined
	flight singleflight.Group
}

func newConvCache() *convCache {
	return &convCache{m: map[string]*cachedConv{}, gen: map[string]uint64{}}
}

func (s *Service) invalidate(conversation string) {
	s.cc.mu.Lock()
	delete(s.cc.m, conversation)
	s.cc.gen[conversation]++
	s.cc.mu.Unlock()
}

func (s *Service) loadConv(conversation string, fresh bool) (*cachedConv, error) {
	s.cc.mu.RLock()
	c, gen := s.cc.m[conversation], s.cc.gen[conversation]
	s.cc.mu.RUnlock()
	if fresh {
		return s.readConv(conversation, gen)
	}
	if c != nil && time.Since(c.at) < convCacheTTL {
		return c, nil
	}
	v, err, _ := s.cc.flight.Do(conversation+"#"+strconv.FormatUint(gen, 10), func() (any, error) {
		return s.readConv(conversation, gen)
	})
	if err != nil {
		return nil, err
	}
	return v.(*cachedConv), nil
}

func (s *Service) readConv(conversation string, gen uint64) (*cachedConv, error) {
	c := &cachedConv{at: time.Now()}
	if err := s.db().NewQuery(`SELECT [[id]], [[kind]], [[name]], [[description]], [[announcement]], [[encrypted]], [[createdBy]], [[lastSeq]], [[channel]] FROM {{_im_conversations}} WHERE [[id]] = {:c}`).
		Bind(dbx.Params{"c": conversation}).One(&c.conv); err != nil {
		return nil, newErr(ErrNotFound, "Conversation not found.")
	}
	if err := s.db().NewQuery(`SELECT [[user]] FROM {{_im_members}} WHERE [[conversation]] = {:c} ORDER BY [[joined]], [[user]]`).
		Bind(dbx.Params{"c": conversation}).Column(&c.members); err != nil {
		return nil, err
	}
	s.cc.mu.Lock()
	if s.cc.gen[conversation] == gen {
		if len(s.cc.m) >= convCacheMax {
			s.cc.m = map[string]*cachedConv{}
		}
		s.cc.m[conversation] = c
	}
	s.cc.mu.Unlock()
	return c, nil
}
