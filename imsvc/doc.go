// Package imsvc implements the built-in instant messaging service of BosBase.
//
// The protocol is inspired by XMPP but expressed as JSON stanzas:
//
//	message / edit / retract    messages of a conversation (XEP-0308 correction, XEP-0424 retraction)
//	reaction                    one emoji reaction per user and message (XEP-0444)
//	receipt                     delivered and read watermarks (XEP-0184, XEP-0333)
//	typing                      chat states: composing / paused (XEP-0085)
//	presence                    online / offline and the last seen time
//
// Every message of a conversation gets a sequence number (seq) that grows by one, so a client can detect gaps and
// catch up by asking for the messages after the last seq it knows. Delivered and read states are watermarks (a seq per
// user and conversation) instead of one row per message, which keeps the "sent / delivered / read" ticks cheap.
//
// All the state lives in the database; the Hub only fans the events out to the connected clients of this node.
// A client that missed events (reconnect, another node) catches up with the conversations list and the messages
// listing, so a lost push never loses a message.
package imsvc
