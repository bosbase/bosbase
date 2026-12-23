package imsvc

import (
	"encoding/json"
	"testing"
)

func TestCallMediaSwitches(t *testing.T) {
	for _, c := range []struct {
		cfg          CallConfig
		audio, video bool
	}{
		{CallConfig{}, false, false},
		{CallConfig{AudioEnabled: true}, true, false},
		{CallConfig{VideoEnabled: true}, false, true},
	} {
		if (c.cfg.allows("audio") == nil) != c.audio || (c.cfg.allows("video") == nil) != c.video {
			t.Fatalf("unexpected result for %+v", c.cfg)
		}
	}
}

func TestOffersVideo(t *testing.T) {
	for data, want := range map[string]bool{
		`{"sdp":"v=0\r\nm=audio 9 UDP/TLS/RTP/SAVPF 111\r\n"}`:                                   false,
		`{"sdp":"v=0\r\nm=audio 9 RTP 111\r\nm=video 9 UDP/TLS/RTP/SAVPF 96\r\n"}`:               true,
		`{"description":{"sdp":"v=0\nm=video 9 RTP 96\n"}}`:                                       true,
		`{"sdp":"v=0\r\n\u006d=video 9 RTP 96\r\n"}`:                                              true,
		`{"sdp":"v=0\r\nm=video 0 RTP 96\r\n"}`:                                                   false,
		`{"candidate":{"candidate":"candidate:1 1 udp 1 10.0.0.1 5000 typ host","sdpMid":"video"}}`: false,
	} {
		if got := offersVideo(json.RawMessage(data)); got != want {
			t.Fatalf("offersVideo(%s) = %v", data, got)
		}
	}
}
