package apis

import (
	"net/http"
	"os"
	"strings"

	"github.com/bosbase/bosbase-enterprise/core"
	"github.com/bosbase/bosbase-enterprise/imsvc"
)

// Offline push of the instant messaging service (see imsvc/push.go).

// imPushEnv reads the push settings of the environment.
func imPushEnv() {
	flag := func(name string) (bool, bool) {
		switch strings.ToLower(strings.TrimSpace(os.Getenv(name))) {
		case "1", "true", "on", "yes":
			return true, true
		case "0", "false", "off", "no":
			return false, true
		}
		return false, false
	}
	if v, ok := flag("IM_PUSH"); ok {
		imsvc.PushEnabled = v
	}
	if v, ok := flag("IM_PUSH_PREVIEW"); ok {
		imsvc.PushPreview = v
	}
	if v, ok := flag("IM_PUSH_ALLOW_PRIVATE"); ok {
		imsvc.PushAllowPrivate = v
	}
	if v := strings.TrimSpace(os.Getenv("IM_VAPID_SUBJECT")); v != "" {
		imsvc.PushSubject = v
	}
	imEnvInt("IM_PUSH_DEVICES_PER_USER", &imsvc.PushDevicesPerUser)
}

func imPushConfig(e *core.RequestEvent) error {
	cfg, err := imsvc.For(e.App).PushSettings()
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, cfg)
}

func imPushDevices(e *core.RequestEvent) error {
	items, err := imsvc.For(e.App).PushDevices(e.Auth.Id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": items})
}

func imPushRegister(e *core.RequestEvent) error {
	body := struct {
		Kind     string `json:"kind"`
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Secret  string `json:"secret"`
		Format  string `json:"format"`
		Label   string `json:"label"`
		Preview *bool  `json:"preview"`
	}{}
	if err := e.BindBody(&body); err != nil {
		return e.BadRequestError("Invalid request body.", err)
	}
	d, err := imsvc.For(e.App).RegisterPushDevice(e.Auth.Id, imsvc.PushDeviceInput{Kind: body.Kind, Endpoint: body.Endpoint, P256dh: body.Keys.P256dh, Auth: body.Keys.Auth,
		Secret: body.Secret, Format: body.Format, Label: body.Label, Preview: body.Preview})
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, d)
}

func imPushRemove(e *core.RequestEvent) error {
	if err := imsvc.For(e.App).RemovePushDevice(e.Auth.Id, e.Request.PathValue("id")); err != nil {
		return imError(e, err)
	}
	return e.NoContent(http.StatusNoContent)
}

func imPushTest(e *core.RequestEvent) error {
	res, err := imsvc.For(e.App).TestPush(e.Auth.Id)
	if err != nil {
		return imError(e, err)
	}
	return e.JSON(http.StatusOK, map[string]any{"items": res})
}
