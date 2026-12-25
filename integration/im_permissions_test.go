package integration

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bosbase/bosbase-enterprise/imsvc"
)

// recorder is a subscriber that keeps the events pushed to it.
type recorder struct{ events chan imsvc.Event }

func (r *recorder) Push(ev imsvc.Event) { r.events <- ev }

func (r *recorder) types() []string {
	out := []string{}
	for {
		select {
		case ev := <-r.events:
			out = append(out, fmt.Sprint(ev["type"]))
		default:
			return out
		}
	}
}

func TestIMPermissions(t *testing.T) {
	t.Setenv("IM_CHAT_APPROVAL", "false")
	env := newEnv(t, envOptions{})
	alice, bob, carol := env.newUser("alice"), env.newUser("bob"), env.newUser("carol")
	svc := imsvc.For(env.app)

	call := func(u *testUser, method, path string, body any, status int) *response {
		t.Helper()
		res := env.do(method, "/api/im"+path, u.Token, body)
		expectStatus(t, res, status)
		return res
	}

	t.Run("a late member does not receive changes of older messages", func(t *testing.T) {
		group := call(alice, "POST", "/groups", map[string]any{"name": "g", "members": []string{bob.Id}}, http.StatusOK).str("id")
		old := call(bob, "POST", "/conversations/"+group+"/messages", map[string]any{"body": "before"}, http.StatusOK).str("id")
		call(alice, "POST", "/conversations/"+group+"/members", map[string]any{"users": []string{carol.Id}}, http.StatusOK)

		late := &recorder{events: make(chan imsvc.Event, 100)}
		defer svc.Watch(carol.Id, late)()
		call(bob, "PATCH", "/messages/"+old, map[string]any{"body": "edited"}, http.StatusOK)
		call(alice, "PUT", "/messages/"+old+"/reaction", map[string]any{"emoji": "👍"}, http.StatusOK)
		call(bob, "DELETE", "/messages/"+old, nil, http.StatusOK)
		for _, event := range late.types() {
			expect(t, event != "edit" && event != "reaction" && event != "retract", "the late member received %q", event)
		}
	})

	t.Run("channels: no calls, id lookups and feed slugs can't be taken over", func(t *testing.T) {
		victim := call(alice, "POST", "/channels", map[string]any{"name": "news"}, http.StatusOK).str("id")
		call(bob, "POST", "/channels", map[string]any{"name": "evil", "slug": victim}, http.StatusOK)
		sub := call(carol, "POST", "/channels/"+victim+"/subscribe", map[string]any{}, http.StatusOK)
		expectEqual(t, sub.str("id"), victim, "the id wins over a slug")
		call(carol, "POST", "/calls", map[string]any{"conversation": victim, "media": "audio"}, http.StatusForbidden)
		call(bob, "POST", "/channels", map[string]any{"name": "squat", "slug": "u-" + carol.Id}, http.StatusConflict)
	})

	t.Run("no new text after a block", func(t *testing.T) {
		direct := call(alice, "POST", "/conversations", map[string]any{"peer": bob.Id}, http.StatusOK).str("id")
		msg := call(alice, "POST", "/conversations/"+direct+"/messages", map[string]any{"body": "hi"}, http.StatusOK).str("id")
		if _, err := env.app.DB().NewQuery("INSERT INTO {{_im_blocks}} ([[user]], [[blocked]]) VALUES ('" + bob.Id + "', '" + alice.Id + "')").Execute(); err != nil {
			t.Fatal(err)
		}
		call(alice, "PATCH", "/messages/"+msg, map[string]any{"body": "abuse"}, http.StatusForbidden)
	})

	t.Run("channel reaction events keep only the recipient's own id", func(t *testing.T) {
		channel := call(alice, "POST", "/channels", map[string]any{"name": "reactions"}, http.StatusOK).str("id")
		call(bob, "POST", "/channels/"+channel+"/subscribe", map[string]any{}, http.StatusOK)
		call(carol, "POST", "/channels/"+channel+"/subscribe", map[string]any{}, http.StatusOK)
		msg := call(alice, "POST", "/conversations/"+channel+"/messages", map[string]any{"body": "post"}, http.StatusOK).str("id")
		call(bob, "PUT", "/messages/"+msg+"/reaction", map[string]any{"emoji": "y"}, http.StatusOK)

		asBob := &recorder{events: make(chan imsvc.Event, 100)}
		asCarol := &recorder{events: make(chan imsvc.Event, 100)}
		defer svc.Watch(bob.Id, asBob)()
		defer svc.Watch(carol.Id, asCarol)()
		call(carol, "PUT", "/messages/"+msg+"/reaction", map[string]any{"emoji": "x"}, http.StatusOK)

		reactions := func(r *recorder) (string, string) {
			for {
				select {
				case ev := <-r.events:
					if ev["type"] == "reaction" {
						return fmt.Sprint(ev["user"]), fmt.Sprint(ev["reactions"])
					}
				case <-time.After(5 * time.Second):
					t.Fatal("no reaction event")
				}
			}
		}
		user, list := reactions(asBob)
		expectEqual(t, user, "", "bob does not learn who reacted")
		expectEqual(t, list, fmt.Sprintf("[{ x} {%s y}]", bob.Id), "bob keeps their own id only")
		user, list = reactions(asCarol)
		expectEqual(t, user, carol.Id, "the actor")
		expectEqual(t, list, fmt.Sprintf("[{%s x} { y}]", carol.Id), "the actor keeps their own id only")
	})
}
