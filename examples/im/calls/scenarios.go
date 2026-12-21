package main

import (
	"fmt"
	"strings"
	"time"
)

func all() {
	alice, bob, carol, dave := login("alice"), login("bob"), login("carol"), login("dave")
	for _, c := range []*client{alice, bob, carol, dave} {
		c.connect()
	}
	mode := "peer to peer"
	if *relay {
		mode = "through the TURN relay"
	}

	// ---- ICE configuration ----
	_, cfg := call(alice.token, "GET", "/api/im/calls/config", nil)
	hasTurn := false
	for _, s := range cfg["iceServers"].([]any) {
		m := s.(map[string]any)
		if u, ok := m["username"].(string); ok {
			hasTurn = strings.Contains(u, ":"+alice.id) && m["credential"] != ""
		}
	}
	check(hasTurn, "config: TURN credentials are temporary (username = expiry:user)")

	// ---- 1:1 audio ----
	conv := convOf(alice, "bob@example.com")
	id, ci := alice.start("bob@example.com", "audio", false)
	check(id != "" && ci["state"] == "ringing" && ci["kind"] == "direct" && ci["calleeOnline"] == true, "1:1: alice starts an audio call, it rings (bob is online)")
	check(bob.waitCall(id, "incoming", 3*time.Second) != nil, "1:1: bob's device gets the incoming call")
	bob.act("ringing", id, nil)
	check(alice.waitCall(id, "ringing", 3*time.Second) != nil, "1:1: alice sees 'ringing' (XEP-0353 ringing)")
	bob.accept(id)
	check(alice.waitCall(id, "accepted", 3*time.Second) != nil, "1:1: alice is told that bob accepted")
	ok, why := flows(id, []string{"audio"}, 12*time.Second, alice, bob)
	check(ok, "1:1 audio: RTP flows in both directions, "+mode, why)
	time.Sleep(1200 * time.Millisecond)
	alice.act("end", id, nil)
	ended := bob.waitCall(id, "ended", 3*time.Second)
	check(ended != nil && ended["status"] == "ended", "1:1: hanging up ends the call for the other side")
	alice.closeMedia(id)
	bob.closeMedia(id)
	rec := record(alice, conv, id)
	check(rec != nil && rec["status"] == "ended" && rec["media"] == "audio" && rec["duration"].(float64) >= 1, "1:1: the conversation keeps a call record with its duration", fmt.Sprint(rec))

	// ---- 1:1 video ----
	id, _ = bob.start("alice@example.com", "video", false)
	alice.waitCall(id, "incoming", 3*time.Second)
	alice.accept(id)
	ok, why = flows(id, []string{"audio", "video"}, 12*time.Second, alice, bob)
	check(ok, "1:1 video: audio + video RTP flow in both directions, "+mode, why)
	bob.act("end", id, nil)
	alice.waitCall(id, "ended", 3*time.Second)
	alice.closeMedia(id)
	bob.closeMedia(id)

	// ---- reject, cancel, missed, busy ----
	id, _ = alice.start("bob@example.com", "audio", false)
	bob.waitCall(id, "incoming", 3*time.Second)
	bob.act("reject", id, nil)
	e := alice.waitCall(id, "ended", 3*time.Second)
	check(e != nil && e["status"] == "declined", "decline: the caller is told 'declined'")
	check(record(alice, conv, id)["status"] == "declined", "decline: recorded as declined")

	id, _ = alice.start("bob@example.com", "video", false)
	bob.waitCall(id, "incoming", 3*time.Second)
	alice.act("end", id, nil)
	e = bob.waitCall(id, "ended", 3*time.Second)
	check(e != nil && e["status"] == "cancelled", "cancel: the callee stops ringing, recorded as cancelled")

	id, _ = alice.start("bob@example.com", "audio", false)
	e = alice.waitCall(id, "ended", 8*time.Second)
	check(e != nil && e["status"] == "missed" && bob.waitCall(id, "ended", 2*time.Second) != nil, "missed: nobody answers, the call ends after the ring time")
	check(record(bob, conv, id)["status"] == "missed", "missed: recorded as a missed call in the conversation")

	id, _ = alice.start("bob@example.com", "audio", false)
	bob.waitCall(id, "incoming", 3*time.Second)
	bob.accept(id)
	alice.waitCall(id, "accepted", 3*time.Second)
	cid, cci := carol.start("bob@example.com", "audio", false)
	check(cid != "" && cci["state"] == "ended", "busy: calling someone who is in a call is refused at once")
	e = carol.waitCall(cid, "ended", 3*time.Second)
	check(e != nil && e["status"] == "busy", "busy: the caller is told 'busy'")
	code2, _ := alice.act("start", "", map[string]any{"peer": "carol@example.com", "media": "audio"})
	check(code2 == 409, "busy: a user in a call can't start another one (409)", fmt.Sprint(code2))
	got, _ := alice.act("signal", id, map[string]any{"to": dave.id, "data": map[string]any{"kind": "offer"}})
	check(got == 404, "a user that is not in the call can't receive signaling", fmt.Sprint(got))
	code3, _ := dave.act("accept", id, nil)
	check(code3 == 404, "a user outside the conversation can't join the call (404)", fmt.Sprint(code3))

	// ---- the connection of a participant drops ----
	bob.drop()
	e = alice.waitCall(id, "left", 10*time.Second)
	check(e != nil && e["reason"] == "disconnected", "dropped connection: the participant is removed after the grace period")
	e = alice.waitCall(id, "ended", 3*time.Second)
	check(e != nil && e["status"] == "failed", "dropped connection: the call ends (failed)")
	alice.closeMedia(id)
	bob = login("bob")
	bob.connect()

	// ---- offline callee: the ring is replayed when the callee connects ----
	erin := login("erin")
	id, ci = alice.start("erin@example.com", "audio", false)
	check(ci["calleeOnline"] == false, "offline callee: the caller is told nobody can hear the ring yet")
	erin.connect()
	check(erin.waitCall(id, "incoming", 3*time.Second) != nil, "offline callee: the call rings when the callee connects inside the ring time")
	erin.act("reject", id, nil)
	alice.waitCall(id, "ended", 3*time.Second)

	// ---- group call, 3 users, mesh ----
	_, g := call(alice.token, "POST", "/api/im/groups", map[string]any{"name": "standup", "members": []string{"bob@example.com", "carol@example.com", "dave@example.com"}})
	gid := g["id"].(string)
	bob.wait(func(ev map[string]any) bool { return ev["type"] == "conversation" }, 2*time.Second)
	id, ci = alice.start(gid, "video", true)
	check(id != "" && ci["kind"] == "group" && ci["mode"] == "mesh" && len(ci["invited"].([]any)) == 3, "group: alice rings the 3 other members (mesh call)")
	for _, c := range []*client{bob, carol, dave} {
		check(c.waitCall(id, "incoming", 3*time.Second) != nil, "group: "+c.name+" is rung")
	}
	bob.accept(id)
	carol.accept(id)
	ok, why = flows(id, []string{"audio", "video"}, 20*time.Second, alice, bob, carol)
	check(ok, "group video of 3: every participant receives audio + video from each of the others (6 flows), "+mode, why)
	dave.act("reject", id, nil)
	e = alice.waitCall(id, "rejected", 3*time.Second)
	check(e != nil, "group: a member declines, the others are told, the call goes on")
	// invite dave again: the participants can ring a member who declined or joined late
	_, ci = alice.act("invite", id, map[string]any{"users": []string{"dave@example.com"}})
	check(dave.waitCall(id, "incoming", 3*time.Second) != nil, "group: alice rings dave again during the call (invite)")
	dave.accept(id)
	ok, why = flows(id, []string{"audio"}, 25*time.Second, alice, bob, carol, dave)
	check(ok, "group of 4 (the mesh limit): a late joiner gets media from and to all 3 others (12 flows)", why)
	// the late join is visible to a client that connects after the call began
	_, act := call(carol.token, "GET", "/api/im/calls?conversation="+gid, nil)
	check(len(act["items"].([]any)) == 1, "group: GET /api/im/calls lists the running call (a client that reconnects can resume or join it)")
	bob.act("end", id, nil)
	check(alice.waitCall(id, "left", 3*time.Second) != nil, "group: a participant leaves, the call continues")
	time.Sleep(300 * time.Millisecond)
	_, st := call(alice.token, "GET", "/api/im/calls/"+id, nil)
	check(st["state"] == "active", "group: the call is still active with the 3 others")
	carol.act("end", id, nil)
	dave.act("end", id, nil)
	e = alice.waitCall(id, "ended", 3*time.Second)
	check(e != nil && e["status"] == "ended", "group: the call ends when fewer than 2 participants are left")
	check(record(alice, gid, id)["status"] == "ended", "group: the call record is in the group conversation")
	for _, c := range []*client{alice, bob, carol, dave} {
		c.closeMedia(id)
	}

	// ---- a group above the mesh limit needs an SFU ----
	_, g2 := call(alice.token, "POST", "/api/im/groups", map[string]any{"name": "all-hands", "members": []string{"bob@example.com", "carol@example.com", "dave@example.com", "erin@example.com"}})
	code4, body := alice.act("start", "", map[string]any{"conversation": g2["id"], "media": "audio"})
	check(code4 == 400 && strings.Contains(fmt.Sprint(body["message"]), "limited"), "group of 5 without an SFU: refused with a clear message", fmt.Sprint(code4, body["message"]))
}
