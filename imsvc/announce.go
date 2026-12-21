package imsvc

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"dbx"
)

// Server wide announcements: a superuser publishes a notice (maintenance, an update, an event...) that is pushed in
// realtime to every connected user, stored, and handed to the users that were offline when they connect. A user
// acknowledges an announcement (read) to stop getting it on connect.

const (
	MaxAnnouncementTitle = 200
	MaxAnnouncementBody  = 4000

	LevelInfo     = "info"
	LevelWarning  = "warning"
	LevelCritical = "critical"
)

// Announcement is a server wide notice.
type Announcement struct {
	Id        string `json:"id"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Level     string `json:"level"`
	CreatedBy string `json:"createdBy,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	Created   string `json:"created"`
	// Read is whether the requesting user acknowledged it.
	Read bool `json:"read"`
}

type announcementRow struct {
	Id        string `db:"id"`
	Title     string `db:"title"`
	Body      string `db:"body"`
	Level     string `db:"level"`
	CreatedBy string `db:"createdBy"`
	ExpiresAt string `db:"expiresAt"`
	Created   string `db:"created"`
	Read      bool   `db:"read"`
}

const announcementColumns = `a.[[id]], a.[[title]], a.[[body]], a.[[level]], a.[[createdBy]], ` +
	`COALESCE(to_char(a.[[expiresAt]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[expiresAt]], ` +
	`COALESCE(to_char(a.[[created]] AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), '') AS [[created]]`

func (r *announcementRow) announcement() *Announcement {
	return &Announcement{Id: r.Id, Title: r.Title, Body: r.Body, Level: r.Level, CreatedBy: r.CreatedBy, ExpiresAt: r.ExpiresAt, Created: r.Created, Read: r.Read}
}

// AnnounceInput is an announcement to publish.
type AnnounceInput struct {
	Title string
	Body  string
	Level string
	// ExpiresIn is how long the announcement stays active (0 = until it is deleted).
	ExpiresIn time.Duration
}

// Announce publishes a server wide announcement and pushes it to every connected user.
func (s *Service) Announce(actor string, in AnnounceInput) (*Announcement, error) {
	title := strings.TrimSpace(in.Title)
	body := strings.TrimSpace(in.Body)
	if body == "" || len(body) > MaxAnnouncementBody || !utf8.ValidString(body) {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("The announcement text is required (max %d bytes).", MaxAnnouncementBody))
	}
	if utf8.RuneCountInString(title) > MaxAnnouncementTitle {
		return nil, newErr(ErrBadRequest, fmt.Sprintf("The title is too long (max %d characters).", MaxAnnouncementTitle))
	}
	level := strings.ToLower(strings.TrimSpace(in.Level))
	switch level {
	case "":
		level = LevelInfo
	case LevelInfo, LevelWarning, LevelCritical:
	default:
		return nil, newErr(ErrBadRequest, "level must be info, warning or critical.")
	}
	if in.ExpiresIn < 0 {
		return nil, newErr(ErrBadRequest, "The expiry must be in the future.")
	}

	var id string
	expr := "NULL"
	params := dbx.Params{"t": title, "b": body, "l": level, "by": actor}
	if in.ExpiresIn > 0 {
		expr = "NOW() + ({:secs} * INTERVAL '1 second')"
		params["secs"] = int64(in.ExpiresIn.Seconds())
	}
	if err := s.db().NewQuery(`INSERT INTO {{_im_announcements}} ([[title]], [[body]], [[level]], [[createdBy]], [[expiresAt]])
		VALUES ({:t}, {:b}, {:l}, {:by}, ` + expr + `) RETURNING [[id]]`).Bind(params).Row(&id); err != nil {
		return nil, err
	}
	var row announcementRow
	if err := s.db().NewQuery(`SELECT ` + announcementColumns + `, FALSE AS [[read]] FROM {{_im_announcements}} a WHERE a.[[id]] = {:id}`).
		Bind(dbx.Params{"id": id}).One(&row); err != nil {
		return nil, err
	}
	a := row.announcement()
	s.Hub.Broadcast(Event{"type": "announcement", "announcement": a})
	return a, nil
}

// Announcements lists the active announcements (not expired), the newest first, with the read state of the user.
// all also lists the expired ones.
func (s *Service) Announcements(user string, all bool, limit int) ([]*Announcement, error) {
	if limit <= 0 || limit > MaxPageSize {
		limit = DefaultPageSize
	}
	where := `WHERE (a.[[expiresAt]] IS NULL OR a.[[expiresAt]] > NOW())`
	if all {
		where = ``
	}
	var rows []announcementRow
	err := s.db().NewQuery(`SELECT ` + announcementColumns + `,
		EXISTS (SELECT 1 FROM {{_im_announcement_reads}} r WHERE r.[[announcement]] = a.[[id]] AND r.[[user]] = {:u}) AS [[read]]
		FROM {{_im_announcements}} a ` + where + ` ORDER BY a.[[created]] DESC LIMIT {:limit}`).
		Bind(dbx.Params{"u": user, "limit": limit}).All(&rows)
	if err != nil {
		return nil, err
	}
	out := make([]*Announcement, len(rows))
	for i := range rows {
		out[i] = rows[i].announcement()
	}
	return out, nil
}

// AckAnnouncement marks an announcement as read by the user.
func (s *Service) AckAnnouncement(user, id string) error {
	var n int
	_ = s.db().NewQuery(`SELECT COUNT(*) FROM {{_im_announcements}} WHERE [[id]] = {:id}`).Bind(dbx.Params{"id": id}).Row(&n)
	if n == 0 {
		return newErr(ErrNotFound, "Announcement not found.")
	}
	_, err := s.db().NewQuery(`INSERT INTO {{_im_announcement_reads}} ([[announcement]], [[user]]) VALUES ({:id}, {:u}) ON CONFLICT DO NOTHING`).
		Bind(dbx.Params{"id": id, "u": user}).Execute()
	return err
}

// DeleteAnnouncement withdraws an announcement; the connected users are told to remove it.
func (s *Service) DeleteAnnouncement(id string) error {
	res, err := s.db().NewQuery(`DELETE FROM {{_im_announcements}} WHERE [[id]] = {:id}`).Bind(dbx.Params{"id": id}).Execute()
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return newErr(ErrNotFound, "Announcement not found.")
	}
	_, _ = s.db().NewQuery(`DELETE FROM {{_im_announcement_reads}} WHERE [[announcement]] = {:id}`).Bind(dbx.Params{"id": id}).Execute()
	s.Hub.Broadcast(Event{"type": "announcement_removed", "id": id})
	return nil
}

// pushUnreadAnnouncements hands the announcements a user didn't acknowledge to a session that just connected.
func (s *Service) pushUnreadAnnouncements(user string, sub Subscriber) {
	items, err := s.Announcements(user, false, 20)
	if err != nil {
		return
	}
	for i := len(items) - 1; i >= 0; i-- { // oldest first
		if !items[i].Read {
			sub.Push(Event{"type": "announcement", "announcement": items[i]})
		}
	}
}
