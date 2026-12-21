package main

// A simulation of AIs having voice and video calls: every AI "speaks" a real Opus recording (a tone of its own
// frequency, so that its voice can be recognised) and "shows" a real VP8 video (a solid colour of its own), and records
// what it receives from each other participant into files. The analysis (analyze.py) decodes the recordings and checks
// that the audio of every sender arrives with its frequency and its picture with its colour.

import (
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/ivfreader"
	"github.com/pion/webrtc/v4/pkg/media/ivfwriter"
	"github.com/pion/webrtc/v4/pkg/media/oggreader"
	"github.com/pion/webrtc/v4/pkg/media/oggwriter"
)

type simCfg struct {
	audio, video string // the files this AI plays
	out          string // where the recordings go
}

func (p *peer) setupSim() {
	s, cfg := p.s, p.s.c.sim
	connected := make(chan struct{})
	var once = make(chan struct{}, 1)
	p.pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateConnected {
			select {
			case once <- struct{}{}:
				close(connected)
			default:
			}
		}
	})
	at, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "audio", "a-"+s.c.name)
	sender, _ := p.pc.AddTrack(at)
	go drain(sender)
	go func() { // the "voice": play the recording again and again while the call lasts
		select {
		case <-connected:
		case <-s.stop:
			return
		}
		playOgg(cfg.audio, at, s.stop)
	}()
	var vt *webrtc.TrackLocalStaticSample
	if s.video {
		vt, _ = webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}, "video", "v-"+s.c.name)
		vs, _ := p.pc.AddTrack(vt)
		go drain(vs)
		go func() {
			select {
			case <-connected:
			case <-s.stop:
				return
			}
			playIVF(cfg.video, vt, s.stop)
		}()
	}
	// record what the other AI sends
	p.pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		ctr := s.counter(p.user + "/" + remote.Kind().String())
		name := filepath.Join(cfg.out, fmt.Sprintf("%s_from_%s.%s", s.c.name, p.who(), map[bool]string{true: "ogg", false: "ivf"}[remote.Kind() == webrtc.RTPCodecTypeAudio]))
		if remote.Kind() == webrtc.RTPCodecTypeAudio {
			ow, err := oggwriter.New(name, 48000, 2)
			if err != nil {
				return
			}
			p.closers = append(p.closers, ow)
			for {
				pkt, _, err := remote.ReadRTP()
				if err != nil {
					return
				}
				_ = ow.WriteRTP(pkt)
				incr(ctr)
			}
		}
		iw, err := ivfwriter.New(name)
		if err != nil {
			return
		}
		p.closers = append(p.closers, iw)
		for {
			pkt, _, err := remote.ReadRTP()
			if err != nil {
				return
			}
			_ = iw.WriteRTP(pkt)
			incr(ctr)
		}
	})
}

func drain(r *webrtc.RTPSender) {
	buf := make([]byte, 1500)
	for {
		if _, _, err := r.Read(buf); err != nil {
			return
		}
	}
}

func playOgg(path string, tr *webrtc.TrackLocalStaticSample, stop <-chan struct{}) {
	for {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		rd, _, err := oggreader.NewWith(f)
		if err != nil {
			f.Close()
			return
		}
		var last uint64
		for {
			page, hdr, err := rd.ParseNextPage()
			if err != nil {
				break
			}
			if len(page) >= 8 && (string(page[:8]) == "OpusHead" || string(page[:8]) == "OpusTags") {
				continue
			}
			d := time.Duration(float64(hdr.GranulePosition-last)/48000*1000) * time.Millisecond
			last = hdr.GranulePosition
			if d <= 0 {
				d = 20 * time.Millisecond
			}
			_ = tr.WriteSample(media.Sample{Data: page, Duration: d})
			select {
			case <-stop:
				f.Close()
				return
			case <-time.After(d):
			}
		}
		f.Close()
	}
}

func playIVF(path string, tr *webrtc.TrackLocalStaticSample, stop <-chan struct{}) {
	for {
		f, err := os.Open(path)
		if err != nil {
			return
		}
		rd, hdr, err := ivfreader.NewWith(f)
		if err != nil {
			f.Close()
			return
		}
		d := time.Second * time.Duration(hdr.TimebaseNumerator) / time.Duration(hdr.TimebaseDenominator)
		for {
			frame, _, err := rd.ParseNextFrame()
			if err != nil {
				break
			}
			_ = tr.WriteSample(media.Sample{Data: frame, Duration: d})
			select {
			case <-stop:
				f.Close()
				return
			case <-time.After(d):
			}
		}
		f.Close()
	}
}

func incr(c *int64) { atomic.AddInt64(c, 1) }

var idNames = map[string]string{}

func (p *peer) who() string { return idNames[p.user] }

type persona struct{ name, role string }

// simulate runs the scenarios; dir holds <name>.ogg and <name>.ivf for every AI (made by simulate.sh).
func simulate(dir string) {
	team := []persona{{"alice", "Planner"}, {"bob", "Coder"}, {"carol", "Designer"}, {"dave", "Reviewer"}}
	cl := map[string]*client{}
	for _, t := range team {
		c := login(t.name)
		c.sim = &simCfg{audio: filepath.Join(dir, t.name+".ogg"), video: filepath.Join(dir, t.name+".ivf")}
		c.connect()
		cl[t.name] = c
		idNames[c.id] = t.name
	}
	setOut := func(scenario string, who ...string) {
		out := filepath.Join(dir, "rec", scenario)
		_ = os.MkdirAll(out, 0o755)
		for _, w := range who {
			cl[w].sim.out = out
		}
	}
	run := func(scenario, media string, caller string, callees ...string) {
		all := append([]string{caller}, callees...)
		setOut(scenario, all...)
		var parts []*client
		for _, n := range all {
			parts = append(parts, cl[n])
		}
		var id string
		var ci map[string]any
		if len(callees) == 1 {
			id, ci = cl[caller].start(callees[0]+"@example.com", media, false)
		} else {
			emails := []string{}
			for _, n := range callees {
				emails = append(emails, n+"@example.com")
			}
			_, g := call(cl[caller].token, "POST", "/api/im/groups", map[string]any{"name": scenario, "members": emails})
			time.Sleep(300 * time.Millisecond)
			id, ci = cl[caller].start(g["id"].(string), media, true)
		}
		check(id != "", scenario+": the call starts and rings "+fmt.Sprint(len(callees))+" AI(s)", fmt.Sprint(ci["message"]))
		if id == "" {
			return
		}
		for _, n := range callees {
			if cl[n].waitCall(id, "incoming", 4*time.Second) == nil {
				check(false, scenario+": "+n+" is rung")
				return
			}
			cl[n].accept(id)
		}
		kinds := []string{"audio"}
		if media == "video" {
			kinds = append(kinds, "video")
		}
		t0 := time.Now()
		ok, why := flows(id, kinds, 40*time.Second, parts...)
		fmt.Printf("INFO  %s: media flowing between all %d AIs after %.1f s\n", scenario, len(parts), time.Since(t0).Seconds())
		check(ok, scenario+": every AI receives the audio"+map[bool]string{true: " and video", false: ""}[media == "video"]+" of every other AI", why)
		time.Sleep(5 * time.Second) // talk for a while: this is what gets recorded
		for _, p := range parts {   // everybody hangs up: a group call goes on while two or more are in it
			p.act("end", id, nil)
		}
		for _, n := range callees {
			cl[n].waitCall(id, "ended", 5*time.Second)
		}
		for _, p := range parts {
			p.closeMedia(id)
		}
		time.Sleep(500 * time.Millisecond)
	}
	run("voice-1to1", "audio", "alice", "bob")
	run("video-1to1", "video", "carol", "dave")
	run("voice-group4", "audio", "alice", "bob", "carol", "dave")
	run("video-group3", "video", "carol", "alice", "bob")
	fmt.Println("recordings in", filepath.Join(dir, "rec"))
}
