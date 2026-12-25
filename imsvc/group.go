package imsvc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"dbx"
	"github.com/bosbase/bosbase-enterprise/core"
)

// Group conversations work like an XMPP multi user chat (MUC): a room with an owner, admins and members, messages
// that all the members receive, and system messages ("X added Y") for the changes of the room.
//
//   - owner:  everything, including changing roles and deleting the group
//   - admin:  rename the group, add members, remove members (not admins and not the owner)
//   - member: write, react, leave
//
// A member only sees the messages sent since they joined (like WhatsApp); a member that was removed or left
// loses access to the conversation.

// GroupInput creates a group. Members are user ids (the creator is added automatically).
type GroupInput struct {
	Name        string
	Description string
	Members     []string
}

func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxGroupNameRunes {
		return "", newErr(ErrBadRequest, fmt.Sprintf("The group name is required (max %d characters).", MaxGroupNameRunes))
	}
	return name, nil
}

func cleanDescription(d string) (string, error) {
	d = strings.TrimSpace(d)
	if utf8.RuneCountInString(d) > MaxDescriptionRunes {
		return "", newErr(ErrBadRequest, fmt.Sprintf("The description is too long (max %d characters).", MaxDescriptionRunes))
	}
	return d, nil
}

func systemMeta(event, actor string, users []string, extra map[string]any) string {
	m := map[string]any{"event": event, "actor": actor}
	if len(users) > 0 {
		m["users"] = users
	}
	for k, v := range extra {
		m[k] = v
	}
	raw, _ := json.Marshal(m)
	return string(raw)
}

// addSystem appends a system message, returns its id and seq.
func addSystem(tx core.App, conversation, actor, event string, users []string, extra map[string]any) (string, int64, error) {
	return insertMessage(tx.DB(), conversation, actor, MessageSystem, "", "", "", systemMeta(event, actor, users, extra))
}

func (s *Service) publishSystem(members []string, id string) {
	if m, err := s.messageById(id); err == nil {
		s.invalidate(m.Conversation)
	}
	if m, err := s.messageById(id); err == nil {
		s.Hub.Publish(members, Event{"type": "message", "message": m})
	}
}

func (s *Service) requireGroup(user, conversation string) (*access, error) {
	a, err := s.openFresh(user, conversation)
	if err != nil {
		return nil, err
	}
	if !a.isGroup() {
		return nil, newErr(ErrBadRequest, "This is not a group conversation.")
	}
	return a, nil
}

func isAdmin(role string) bool { return role == RoleOwner || role == RoleAdmin }

func (s *Service) groupEvent(users []string, conversation, action, actor string, affected []string) {
	s.invalidate(conversation)
	s.Hub.Publish(users, Event{"type": "conversation", "action": action, "conversation": conversation, "actor": actor, "users": affected})
}

// CreateGroup creates a group owned by the user.
func (s *Service) CreateGroup(user string, in GroupInput) (*Conversation, error) {
	name, err := cleanName(in.Name)
	if err != nil {
		return nil, err
	}
	desc, err := cleanDescription(in.Description)
	if err != nil {
		return nil, err
	}
	members := []string{}
	seen := map[string]bool{user: true}
	for _, m := range in.Members {
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		if s.findUser(m) == nil {
			return nil, newErr(ErrNotFound, "User not found.")
		}
		if s.isBlocked(m, user) {
			return nil, newErr(ErrBlocked, "You can't add "+s.UserName(m)+" to a group.")
		}
		if !s.mayChat(user, m) {
			return nil, approvalErr(s.UserName(m))
		}
		members = append(members, m)
	}
	if len(members)+1 > MaxMembers {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("A group has at most %d members.", MaxMembers))
	}
	if err := s.limit(user, "group", 10, time.Hour); err != nil {
		return nil, err
	}

	var id, sysId string
	err = s.app.RunInTransaction(func(tx core.App) error {
		if err := tx.DB().NewQuery(`INSERT INTO {{_im_conversations}} ([[kind]], [[name]], [[description]], [[createdBy]]) VALUES ('group', {:n}, {:d}, {:u}) RETURNING [[id]]`).
			Bind(dbx.Params{"n": name, "d": desc, "u": user}).Row(&id); err != nil {
			return err
		}
		if _, err := tx.DB().NewQuery(`INSERT INTO {{_im_members}} ([[conversation]], [[user]], [[role]]) VALUES ({:c}, {:u}, 'owner')`).
			Bind(dbx.Params{"c": id, "u": user}).Execute(); err != nil {
			return err
		}
		for _, m := range members {
			if _, err := tx.DB().NewQuery(`INSERT INTO {{_im_members}} ([[conversation]], [[user]], [[role]]) VALUES ({:c}, {:u}, 'member')`).
				Bind(dbx.Params{"c": id, "u": m}).Execute(); err != nil {
				return err
			}
		}
		var err error
		sysId, _, err = addSystem(tx, id, user, "group_created", members, map[string]any{"name": name})
		return err
	})
	if err != nil {
		return nil, err
	}
	all := append([]string{user}, members...)
	s.publishSystem(all, sysId)
	s.groupEvent(all, id, "created", user, members)
	return s.Conversation(user, id)
}

// GroupUpdate are the changes of a group; nil fields stay as they are.
type GroupUpdate struct {
	Name        *string
	Description *string
	// Announcement is the notice pinned to the group (empty clears it): the group announcement.
	Announcement *string
}

// UpdateGroup renames the group, changes its description and / or its announcement (admins).
func (s *Service) UpdateGroup(user, conversation string, u GroupUpdate) (*Conversation, error) {
	a, err := s.requireGroup(user, conversation)
	if err != nil {
		return nil, err
	}
	if !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the admins can change the group.")
	}
	changes := map[string]any{}
	newName, newDesc, newAnn := a.Conv.Name, a.Conv.Description, a.Conv.Announcement
	if u.Name != nil {
		if newName, err = cleanName(*u.Name); err != nil {
			return nil, err
		}
		if newName != a.Conv.Name {
			changes["name"] = newName
		}
	}
	if u.Description != nil {
		if newDesc, err = cleanDescription(*u.Description); err != nil {
			return nil, err
		}
		if newDesc != a.Conv.Description {
			changes["description"] = newDesc
		}
	}
	if u.Announcement != nil {
		newAnn = strings.TrimSpace(*u.Announcement)
		if utf8.RuneCountInString(newAnn) > MaxGroupAnnouncementRunes {
			return nil, newErr(ErrBadRequest, fmt.Sprintf("The announcement is too long (max %d characters).", MaxGroupAnnouncementRunes))
		}
		if newAnn != a.Conv.Announcement {
			changes["announcement"] = newAnn
		}
	}
	if len(changes) == 0 {
		return s.Conversation(user, conversation)
	}
	event := "group_updated"
	if len(changes) == 1 && changes["announcement"] != nil {
		event = "group_announcement"
	}
	var sysId string
	err = s.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`UPDATE {{_im_conversations}} SET [[name]] = {:n}, [[description]] = {:d}, [[announcement]] = {:a} WHERE [[id]] = {:c}`).
			Bind(dbx.Params{"n": newName, "d": newDesc, "a": newAnn, "c": conversation}).Execute(); err != nil {
			return err
		}
		var err error
		sysId, _, err = addSystem(tx, conversation, user, event, nil, changes)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.publishSystem(a.Members, sysId)
	s.groupEvent(a.Members, conversation, "updated", user, nil)
	return s.Conversation(user, conversation)
}

// AddMembers adds users to a group (admins).
func (s *Service) AddMembers(user, conversation string, users []string) (*Conversation, error) {
	a, err := s.requireGroup(user, conversation)
	if err != nil {
		return nil, err
	}
	if !isAdmin(a.Me.Role) {
		return nil, newErr(ErrForbidden, "Only the admins can add members.")
	}
	if a.Conv.Channel {
		return nil, newErr(ErrBadRequest, "Users subscribe to a channel themselves: share its slug, or its invite code for a private channel.")
	}
	existing := map[string]bool{}
	for _, m := range a.Members {
		existing[m] = true
	}
	add := []string{}
	for _, u := range users {
		if u == "" || existing[u] {
			continue
		}
		existing[u] = true
		if s.findUser(u) == nil {
			return nil, newErr(ErrNotFound, "User not found.")
		}
		if s.isBlocked(u, user) {
			return nil, newErr(ErrBlocked, "You can't add "+s.UserName(u)+" to a group.")
		}
		if !s.mayChat(user, u) {
			return nil, approvalErr(s.UserName(u))
		}
		add = append(add, u)
	}
	if len(add) == 0 {
		return s.Conversation(user, conversation)
	}
	if len(a.Members)+len(add) > MaxMembers {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("A group has at most %d members.", MaxMembers))
	}

	var sysId string
	err = s.app.RunInTransaction(func(tx core.App) error {
		var seq int64
		// one change of the member list at a time: somebody else may just have added the same users
		var locked string
		if err := tx.DB().NewQuery(`SELECT [[id]] FROM {{_im_conversations}} WHERE [[id]] = {:c} FOR UPDATE`).
			Bind(dbx.Params{"c": conversation}).Row(&locked); err != nil {
			return err
		}
		var current []string
		if err := tx.DB().NewQuery(`SELECT [[user]] FROM {{_im_members}} WHERE [[conversation]] = {:c}`).
			Bind(dbx.Params{"c": conversation}).Column(&current); err != nil {
			return err
		}
		add = slices.DeleteFunc(add, func(u string) bool { return slices.Contains(current, u) })
		if len(add) == 0 {
			return nil
		}
		var err error
		sysId, seq, err = addSystem(tx, conversation, user, "member_added", add, nil)
		if err != nil {
			return err
		}
		for _, u := range add {
			// the new member sees the "added" message and nothing before it
			if _, err := tx.DB().NewQuery(`INSERT INTO {{_im_members}} ([[conversation]], [[user]], [[role]], [[since]], [[delivered]], [[read]])
				VALUES ({:c}, {:u}, 'member', {:since}, {:seq}, {:seq})`).
				Bind(dbx.Params{"c": conversation, "u": u, "since": seq - 1, "seq": seq}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(add) == 0 {
		return s.Conversation(user, conversation)
	}
	all := append(append([]string{}, a.Members...), add...)
	s.publishSystem(all, sysId)
	s.groupEvent(all, conversation, "member_added", user, add)
	return s.Conversation(user, conversation)
}

// RemoveMember removes a member from a group: admins remove members, the owner removes everybody else.
func (s *Service) RemoveMember(user, conversation, target string) error {
	if target == user {
		return s.Leave(user, conversation)
	}
	a, err := s.requireGroup(user, conversation)
	if err != nil {
		return err
	}
	var role string
	if err := s.db().NewQuery(`SELECT [[role]] FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
		Bind(dbx.Params{"c": conversation, "u": target}).Row(&role); err != nil {
		return newErr(ErrNotFound, "This user is not a member of the group.")
	}
	switch {
	case !isAdmin(a.Me.Role):
		return newErr(ErrForbidden, "Only the admins can remove members.")
	case role == RoleOwner || (role == RoleAdmin && a.Me.Role != RoleOwner):
		return newErr(ErrForbidden, "You can't remove this member.")
	}
	return s.dropMember(a, user, target, "member_removed")
}

func (s *Service) dropMember(a *access, actor, target, event string) error {
	var sysId string
	err := s.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().NewQuery(`DELETE FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
			Bind(dbx.Params{"c": a.Conv.Id, "u": target}).Execute(); err != nil {
			return err
		}
		// who left is not working on anything here anymore
		if _, err := tx.DB().NewQuery(`DELETE FROM {{_im_holds}} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
			Bind(dbx.Params{"c": a.Conv.Id, "u": target}).Execute(); err != nil {
			return err
		}
		if a.Conv.Channel {
			return nil // a subscriber that leaves is not an event of the channel
		}
		var err error
		sysId, _, err = addSystem(tx, a.Conv.Id, actor, event, []string{target}, nil)
		return err
	})
	if err != nil {
		return err
	}
	s.removeFromCalls(a.Conv.Id, target)
	remaining := a.Others(target)
	if sysId != "" {
		s.publishSystem(remaining, sysId)
	}
	// the removed user is told too (they no longer receive the messages of the group)
	if a.Conv.Channel {
		// only the publishers and the subscriber are told, not the other thousands of subscribers
		audience := append(s.publisherIds(a.Conv.Id), target)
		s.invalidateChannel(a.Conv.Id, len(a.Members))
		s.Hub.Publish(audience, Event{"type": "conversation", "action": event, "conversation": a.Conv.Id, "actor": actor, "users": []string{target}})
		return nil
	}
	s.groupEvent(a.Members, a.Conv.Id, event, actor, []string{target})
	return nil
}

// SetRole makes a member admin or a plain member (owner only).
func (s *Service) SetRole(user, conversation, target, role string) error {
	if role != RoleAdmin && role != RoleMember {
		return newErr(ErrBadRequest, "role must be admin or member.")
	}
	a, err := s.requireGroup(user, conversation)
	if err != nil {
		return err
	}
	if a.Me.Role != RoleOwner {
		return newErr(ErrForbidden, "Only the owner can change roles.")
	}
	if target == user {
		return newErr(ErrBadRequest, "You can't change your own role.")
	}
	res, err := s.db().NewQuery(`UPDATE {{_im_members}} SET [[role]] = {:r} WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
		Bind(dbx.Params{"r": role, "c": conversation, "u": target}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "This user is not a member of the group.")
	}
	s.groupEvent(a.Members, conversation, "role", user, []string{target})
	return nil
}

// Leave removes the user from a group. When the owner leaves, the oldest admin (or member) becomes the owner;
// the last member leaving deletes the group.
func (s *Service) Leave(user, conversation string) error {
	a, err := s.requireGroup(user, conversation)
	if err != nil {
		return err
	}
	if a.Conv.Channel {
		if a.Me.Role == RoleOwner {
			return newErr(ErrBadRequest, "The owner can't unsubscribe from the own channel: delete it instead.")
		}
		return s.dropMember(a, user, user, "unsubscribed")
	}
	others := a.Others(user)
	if len(others) == 0 {
		return s.deleteGroup(a)
	}
	if a.Me.Role == RoleOwner {
		var next string
		if err := s.db().NewQuery(`SELECT [[user]] FROM {{_im_members}} WHERE [[conversation]] = {:c} AND [[user]] <> {:u}
			ORDER BY CASE [[role]] WHEN 'admin' THEN 0 ELSE 1 END, [[joined]], [[user]] LIMIT 1`).
			Bind(dbx.Params{"c": conversation, "u": user}).Row(&next); err != nil {
			return err
		}
		if _, err := s.db().NewQuery(`UPDATE {{_im_members}} SET [[role]] = 'owner' WHERE [[conversation]] = {:c} AND [[user]] = {:u}`).
			Bind(dbx.Params{"c": conversation, "u": next}).Execute(); err != nil {
			return err
		}
		s.groupEvent(a.Members, conversation, "role", user, []string{next})
	}
	return s.dropMember(a, user, user, "member_left")
}

// DeleteGroup deletes a group with all its messages (owner only).
func (s *Service) DeleteGroup(user, conversation string) error {
	a, err := s.requireGroup(user, conversation)
	if err != nil {
		return err
	}
	if a.Me.Role != RoleOwner {
		return newErr(ErrForbidden, "Only the owner can delete the group.")
	}
	return s.deleteGroup(a)
}

func (s *Service) deleteGroup(a *access) error {
	s.endCalls(a.Conv.Id)
	err := s.app.RunInTransaction(func(tx core.App) error {
		for _, q := range []string{
			`DELETE FROM {{_im_reactions}} WHERE [[message]] IN (SELECT [[id]] FROM {{_im_messages}} WHERE [[conversation]] = {:c})`,
			`DELETE FROM {{_im_messages}} WHERE [[conversation]] = {:c}`,
			`DELETE FROM {{_im_members}} WHERE [[conversation]] = {:c}`,
			`DELETE FROM {{_agent_tasks}} WHERE [[conversation]] = {:c}`,
			`DELETE FROM {{_agent_tasks_archive}} WHERE [[conversation]] = {:c}`,
			`DELETE FROM {{_im_holds}} WHERE [[conversation]] = {:c}`,
			`DELETE FROM {{_im_conversations}} WHERE [[id]] = {:c}`,
		} {
			if _, err := tx.DB().NewQuery(q).Bind(dbx.Params{"c": a.Conv.Id}).Execute(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.groupEvent(a.Members, a.Conv.Id, "deleted", "", nil)
	return nil
}
