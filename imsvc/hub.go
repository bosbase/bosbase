package imsvc

import (
	"encoding/json"
	"sync"
)

// Event is a JSON stanza pushed to the connected clients. Every event has a "type".
type Event map[string]any

// Subscriber receives the events of a user (a websocket session).
type Subscriber interface {
	Push(ev Event)
}

// RawPusher is implemented by the subscribers that accept an already encoded event: a message for a group of 256
// members is encoded once instead of 256 times.
type RawPusher interface {
	PushRaw(data []byte)
}

func deliver(targets []Subscriber, ev Event) {
	var raw []byte
	for _, s := range targets {
		if rp, ok := s.(RawPusher); ok {
			if raw == nil {
				raw, _ = json.Marshal(ev)
			}
			if raw != nil {
				rp.PushRaw(raw)
				continue
			}
		}
		s.Push(ev)
	}
}

// Hub keeps the sessions of the connected users of this node and fans the events out to them.
type Hub struct {
	mu       sync.RWMutex
	sessions map[string]map[Subscriber]struct{}
	// watchers are temporary subscribers (long polling): they get the events but are not sessions of the user
	watchers map[string]map[Subscriber]struct{}
}

func newHub() *Hub {
	return &Hub{sessions: map[string]map[Subscriber]struct{}{}, watchers: map[string]map[Subscriber]struct{}{}}
}

// add registers a session and reports whether it is the first one of the user.
func (h *Hub) add(user string, s Subscriber) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.sessions[user]
	if set == nil {
		set = map[Subscriber]struct{}{}
		h.sessions[user] = set
	}
	set[s] = struct{}{}
	return len(set) == 1
}

// remove unregisters a session and reports whether it was the last one of the user.
func (h *Hub) remove(user string, s Subscriber) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.sessions[user]
	if set == nil {
		return false
	}
	if _, ok := set[s]; !ok {
		return false
	}
	delete(set, s)
	if len(set) == 0 {
		delete(h.sessions, user)
		return true
	}
	return false
}

func (h *Hub) watch(user string, s Subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.watchers[user]
	if set == nil {
		set = map[Subscriber]struct{}{}
		h.watchers[user] = set
	}
	set[s] = struct{}{}
}

func (h *Hub) unwatch(user string, s Subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.watchers[user], s)
	if len(h.watchers[user]) == 0 {
		delete(h.watchers, user)
	}
}

// Online reports whether the user has at least one session or pending long poll on this node.
func (h *Hub) Online(user string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.sessions[user]) > 0 || len(h.watchers[user]) > 0
}

// OnlineUsers returns the subset of users that are connected.
func (h *Hub) OnlineUsers(users []string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := []string{}
	for _, u := range users {
		if len(h.sessions[u]) > 0 || len(h.watchers[u]) > 0 {
			out = append(out, u)
		}
	}
	return out
}

// Publish sends the event to every session of the users.
func (h *Hub) Publish(users []string, ev Event) {
	h.mu.RLock()
	var targets []Subscriber
	seen := map[string]struct{}{}
	for _, u := range users {
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		for s := range h.sessions[u] {
			targets = append(targets, s)
		}
		for s := range h.watchers[u] {
			targets = append(targets, s)
		}
	}
	h.mu.RUnlock()

	deliver(targets, ev)
}

// Sessions returns the number of sessions of the user on this node.
func (h *Hub) Sessions(user string) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.sessions[user])
}

// guestSession is implemented by the subscribers that may belong to a visitor of the support chat.
type guestSession interface {
	IsGuest() bool
}

func isGuest(s Subscriber) bool {
	g, ok := s.(guestSession)
	return ok && g.IsGuest()
}

// Broadcast sends the event to every session on this node, except those of the support chat visitors.
func (h *Hub) Broadcast(ev Event) {
	h.mu.RLock()
	var targets []Subscriber
	for _, all := range []map[string]map[Subscriber]struct{}{h.sessions, h.watchers} {
		for _, set := range all {
			for s := range set {
				if !isGuest(s) {
					targets = append(targets, s)
				}
			}
		}
	}
	h.mu.RUnlock()

	deliver(targets, ev)
}

// Closer is implemented by the subscribers that can be asked to close (server shutdown).
type Closer interface {
	Shutdown()
}

// CloseAll asks every session to close gracefully, so the clients reconnect at once instead of after a timeout.
func (h *Hub) CloseAll() {
	h.mu.RLock()
	var targets []Subscriber
	for _, set := range h.sessions {
		for s := range set {
			targets = append(targets, s)
		}
	}
	h.mu.RUnlock()

	for _, s := range targets {
		if c, ok := s.(Closer); ok {
			c.Shutdown()
		}
	}
}
