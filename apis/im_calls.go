package apis

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/imsvc"
	"github.com/bosbase/bosbase-enterprise/tools/hook"
	"github.com/bosbase/bosbase-enterprise/tools/router"
)

const imTurnStoreKey = "__imTurnServer__"

// bindImCalls configures voice and video calls: the signaling routes, the ICE / TURN configuration and the optional
// embedded TURN server. See docs/im-calls.md.
func bindImCalls(app core.App, svc *imsvc.Service, sub *router.RouterGroup[*core.RequestEvent]) {
	imEnvInt("CALLS_RING_SECONDS", &imsvc.CallRingSeconds)
	imEnvInt("CALLS_MAX_MINUTES", &imsvc.CallMaxMinutes)
	imEnvInt("CALLS_GRACE_SECONDS", &imsvc.CallGraceSeconds)
	imEnvInt("CALLS_MESH_MAX", &imsvc.CallMeshMax)
	imEnvInt("CALLS_START_PER_MINUTE", &imsvc.CallStartPerMinute)

	// once per app (the store lock must not be held while the app is used, so no GetOrSet here)
	if !app.Store().Has(imTurnStoreKey) {
		app.Store().Set(imTurnStoreKey, true)
		cfg, turnCfg := imCallConfigFromEnv()
		if turnCfg != nil {
			t, err := imsvc.StartTURN(*turnCfg)
			if err != nil {
				app.Logger().Error("The embedded TURN server did not start, calls work only between peers that reach each other", slog.String("error", err.Error()))
				cfg.TURNURLs = nil
			} else {
				app.Logger().Info("Embedded TURN server started", slog.String("addr", t.Addr().String()), slog.String("publicIp", turnCfg.PublicIP))
				app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{
					Id:   "__imTurnShutdown__",
					Func: func(e *core.TerminateEvent) error { _ = t.Close(); return e.Next() },
				})
			}
		}
		svc.SetCallConfig(cfg)
	}

	sub.GET("/calls/config", func(e *core.RequestEvent) error {
		out, err := svc.CallSettings(e.Auth.Id)
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, out)
	})
	sub.GET("/calls", func(e *core.RequestEvent) error {
		return e.JSON(http.StatusOK, map[string]any{"items": svc.ActiveCalls(e.Auth.Id, e.Request.URL.Query().Get("conversation"))})
	})
	sub.POST("/calls", imCallHTTP("start"))
	sub.GET("/calls/{id}", func(e *core.RequestEvent) error {
		ci, err := svc.GetCall(e.Auth.Id, e.Request.PathValue("id"))
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, ci)
	})
	for _, a := range []string{"ringing", "accept", "reject", "end", "signal", "invite"} {
		sub.POST("/calls/{id}/"+a, imCallHTTP(a))
	}
	sub.GET("/calls/{id}/sfu", func(e *core.RequestEvent) error {
		out, err := svc.CallSFU(e.Auth.Id, e.Request.PathValue("id"))
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, out)
	})
}

// imCallReq is the body of the call routes and the fields of the websocket call frames.
type imCallReq struct {
	Id           string          `json:"id"`
	Conversation string          `json:"conversation"`
	Peer         string          `json:"peer"`
	Media        string          `json:"media"`
	Sid          string          `json:"sid"`
	To           string          `json:"to"`
	Users        []string        `json:"users"`
	Data         json.RawMessage `json:"data"`
}

func imCallHTTP(action string) func(e *core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		var r imCallReq
		if err := e.BindBody(&r); err != nil {
			return e.BadRequestError("Invalid request body.", err)
		}
		if id := e.Request.PathValue("id"); id != "" {
			r.Id = id
		}
		out, err := imCallDo(imsvc.For(e.App), e.Auth.Id, action, r)
		if err != nil {
			return imError(e, err)
		}
		return e.JSON(http.StatusOK, out)
	}
}

// imCallDo runs a call action for a user: the one entry point of the HTTP routes, the websocket frames and the MCP tool.
func imCallDo(svc *imsvc.Service, user, action string, r imCallReq) (any, error) {
	switch action {
	case "start":
		in := imsvc.StartCallInput{Conversation: r.Conversation, Media: r.Media, Sid: r.Sid}
		if in.Conversation == "" {
			peer, _, err := svc.ResolveUser(user, r.Peer)
			if err != nil {
				return nil, err
			}
			in.Peer = peer
		}
		return svc.StartCall(user, in)
	case "accept":
		return svc.AcceptCall(user, r.Id, r.Sid)
	case "invite":
		ids := make([]string, 0, len(r.Users))
		for _, u := range r.Users {
			id, _, err := svc.ResolveUser(user, u)
			if err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return svc.InviteToCall(user, r.Id, ids)
	case "ringing":
		return map[string]any{"ok": true}, svc.CallRinging(user, r.Id)
	case "reject":
		return map[string]any{"ok": true}, svc.RejectCall(user, r.Id)
	case "end":
		return map[string]any{"ok": true}, svc.EndCall(user, r.Id)
	case "signal":
		return map[string]any{"ok": true}, svc.CallSignal(user, r.Id, r.To, r.Data)
	}
	return nil, fmt.Errorf("unknown call action %q", action)
}

func envList(name, def string) []string {
	v, ok := os.LookupEnv(name)
	if !ok {
		v = def
	}
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" && !strings.EqualFold(s, "off") {
			out = append(out, s)
		}
	}
	return out
}

// imCallConfigFromEnv reads the ICE / TURN / SFU settings (CALLS_*, LIVEKIT_*).
func imCallConfigFromEnv() (imsvc.CallConfig, *imsvc.TURNConfig) {
	cfg := imsvc.CallConfig{
		STUNURLs:      envList("CALLS_STUN_URLS", "stun:stun.l.google.com:19302"),
		TURNURLs:      envList("CALLS_TURN_URLS", ""),
		TURNSecret:    os.Getenv("CALLS_TURN_SECRET"),
		LiveKitURL:    strings.TrimSpace(os.Getenv("LIVEKIT_URL")),
		LiveKitKey:    os.Getenv("LIVEKIT_API_KEY"),
		LiveKitSecret: os.Getenv("LIVEKIT_API_SECRET"),
	}
	cfg.AudioEnabled, _ = strconv.ParseBool(strings.TrimSpace(os.Getenv("CALLS_AUDIO_ENABLED")))
	cfg.VideoEnabled, _ = strconv.ParseBool(strings.TrimSpace(os.Getenv("CALLS_VIDEO_ENABLED")))
	if n, err := strconv.Atoi(os.Getenv("CALLS_TURN_TTL_SECONDS")); err == nil && n > 0 {
		cfg.TURNTTL = time.Duration(n) * time.Second
	}
	listen := strings.TrimSpace(os.Getenv("CALLS_TURN_LISTEN"))
	// no TURN server while both kinds of calls are off
	if listen == "" || (!cfg.AudioEnabled && !cfg.VideoEnabled) {
		return cfg, nil
	}
	if cfg.TURNSecret == "" { // no secret configured: random, valid for this process (a single node)
		b := make([]byte, 24)
		_, _ = rand.Read(b)
		cfg.TURNSecret = hex.EncodeToString(b)
	}
	t := &imsvc.TURNConfig{Listen: listen, PublicIP: os.Getenv("CALLS_TURN_PUBLIC_IP"), Secret: cfg.TURNSecret, Realm: os.Getenv("CALLS_TURN_REALM"),
		AllowLocal: os.Getenv("CALLS_TURN_ALLOW_PRIVATE") == "true"}
	if n, err := strconv.Atoi(os.Getenv("CALLS_TURN_MIN_PORT")); err == nil {
		t.MinPort = uint16(n)
	}
	if n, err := strconv.Atoi(os.Getenv("CALLS_TURN_MAX_PORT")); err == nil {
		t.MaxPort = uint16(n)
	}
	if len(cfg.TURNURLs) == 0 { // advertise the embedded server
		port := listen[strings.LastIndex(listen, ":")+1:]
		cfg.TURNURLs = []string{"turn:" + t.PublicIP + ":" + port + "?transport=udp"}
		cfg.STUNURLs = append(cfg.STUNURLs, "stun:"+t.PublicIP+":"+port)
	}
	return cfg, t
}
