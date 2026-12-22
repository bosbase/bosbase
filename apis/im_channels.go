package apis

import (
	"net/http"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/imsvc"
)

// Channels: publish / subscribe topics on top of the instant messaging conversations (see imsvc/channel.go).

func imChannelCreate(e *core.RequestEvent) error {
	body := struct {
		Name        string `json:"name"`
		Slug        string `json:"slug"`
		Description string `json:"description"`
		Public      *bool  `json:"public"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	c, err := imsvc.For(e.App).CreateChannel(e.Auth.Id, imsvc.ChannelInput{Name: body.Name, Slug: body.Slug, Description: body.Description, Public: body.Public})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imChannelDiscover(e *core.RequestEvent) error {
	q := e.Request.URL.Query()
	svc := imsvc.For(e.App)
	opts := imsvc.DiscoverOptions{Query: q.Get("q"), Limit: int(imQueryInt(e, "limit")), Offset: int(imQueryInt(e, "offset")), Popular: q.Get("sort") == "popular"}
	if owner := q.Get("owner"); owner != "" {
		id, _, err := svc.ResolveUser(e.Auth.Id, owner)
		if err != nil {
			return imError(e, err)
		}
		opts.Owner = id
	}
	items, err := svc.Discover(e.Auth.Id, opts)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imChannelView(e *core.RequestEvent) error {
	c, err := imsvc.For(e.App).Channel(e.Auth.Id, e.Request.PathValue("ref"))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imChannelUpdate(e *core.RequestEvent) error {
	body := struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Slug        *string `json:"slug"`
		Public      *bool   `json:"public"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	c, err := imsvc.For(e.App).UpdateChannel(e.Auth.Id, e.Request.PathValue("ref"), imsvc.ChannelUpdate{Name: body.Name, Description: body.Description, Slug: body.Slug, Public: body.Public})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imChannelDelete(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).DeleteChannel(e.Auth.Id, e.Request.PathValue("ref")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imChannelSubscribe(e *core.RequestEvent) error {
	body := struct {
		Code string `json:"code"`
	}{}
	if e.Request.ContentLength != 0 {
		if err := e.BindBody(&body); err != nil {
			return e.BadRequestError("Invalid request body.", err)
		}
	}
	c, err := imsvc.For(e.App).Subscribe(e.Auth.Id, e.Request.PathValue("ref"), body.Code)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imChannelUnsubscribe(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).Unsubscribe(e.Auth.Id, e.Request.PathValue("ref")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imChannelPublish(e *core.RequestEvent) error {
	var body imSendBody
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	m, err := imsvc.For(e.App).Publish(e.Auth.Id, e.Request.PathValue("ref"), imsvc.SendInput{ClientId: body.ClientId, Body: body.Body, ReplyTo: body.ReplyTo, Metadata: body.Metadata})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, m)
}

func imChannelSubscribers(e *core.RequestEvent) error {
	items, total, err := imsvc.For(e.App).Subscribers(e.Auth.Id, e.Request.PathValue("ref"), int(imQueryInt(e, "limit")), int(imQueryInt(e, "offset")))
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items, "total": total})
}

func imChannelInvite(e *core.RequestEvent) error {
	code, err := imsvc.For(e.App).RotateInvite(e.Auth.Id, e.Request.PathValue("ref"), false)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"code": code})
}

func imChannelInviteRevoke(e *core.RequestEvent) error {
	if _, err := imsvc.For(e.App).RotateInvite(e.Auth.Id, e.Request.PathValue("ref"), true); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imFeed(e *core.RequestEvent) error {
	c, err := imsvc.For(e.App).Feed(e.Auth.Id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imFollow(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	c, err := svc.Follow(e.Auth.Id, target)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, c)
}

func imUnfollow(e *core.RequestEvent) error {
	svc := imsvc.For(e.App)
	target, _, err := svc.ResolveUser(e.Auth.Id, e.Request.PathValue("user"))
	if err != nil {
		return imError(e, err)
	}
	if err := svc.Unfollow(e.Auth.Id, target); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}
