package campfire

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

func TestHuddleCamera(t *testing.T) {
	e := newEnv(t, Options{HuddleListen: "127.0.0.1:0", AllowLoopback: true})
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	room := lobby(t, alice)
	aEv, bEv := alice.stream("atab"), bob.stream("btab")
	waitFor(t, aEv, "hello ")
	waitFor(t, bEv, "hello ")
	if st := alice.post("huddle/camera", map[string]any{"room": room, "client": "atab", "on": true}, nil); st != http.StatusBadRequest {
		t.Fatalf("camera outside a huddle: %d", st)
	}

	aPC, bPC := testPC(t), testPC(t)
	vp8 := webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000}
	// The first video transceiver is for the screen (left silent here), the
	// second for the camera: like the browser, which uses the offered mids.
	idle, _ := webrtc.NewTrackLocalStaticSample(vp8, "idle", "alice")
	camera, _ := webrtc.NewTrackLocalStaticSample(vp8, "camera", "alice")
	sending := make(chan struct{})
	var once sync.Once
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-sending:
		case <-stop:
			return
		}
		tick := time.NewTicker(33 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				camera.WriteSample(media.Sample{Data: []byte{0x10, 0x02, 0x00, 0x9d, 0x01, 0x2a}, Duration: 33 * time.Millisecond})
			}
		}
	}()
	cameraNow := make(chan bool, 1)
	aRest := signal(alice, aEv, aPC, room, "atab", func() {
		select {
		case <-cameraNow:
			if _, err := aPC.AddTrack(idle); err != nil {
				t.Errorf("add idle: %v", err)
			}
			if _, err := aPC.AddTrack(camera); err != nil {
				t.Errorf("add camera: %v", err)
			}
			once.Do(func() { close(sending) })
		default:
		}
	})
	seen := make(chan string, 4)
	bPC.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() != webrtc.RTPCodecTypeVideo {
			return
		}
		if _, _, err := tr.ReadRTP(); err == nil {
			seen <- tr.StreamID()
		}
	})
	bRest := signal(bob, bEv, bPC, room, "btab")
	alice.post("huddle/join", map[string]any{"room": room, "client": "atab"}, nil)
	bob.post("huddle/join", map[string]any{"room": room, "client": "btab"}, nil)
	waitFor(t, aRest, fmt.Sprintf(`huddle {"room":%d`, room))
	time.Sleep(300 * time.Millisecond)
	cameraNow <- true
	if st := alice.post("huddle/camera", map[string]any{"room": room, "client": "atab", "on": true}, nil); st != 200 {
		t.Fatalf("camera on: %d", st)
	}
	for ev := waitFor(t, bRest, "huddle {"); !strings.Contains(ev, `"camera":true`); ev = waitFor(t, bRest, "huddle {") {
	}
	select {
	case id := <-seen:
		if id != fmt.Sprintf("c%d", alice.me.ID) {
			t.Fatalf("stream id %q (want the camera's)", id)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("bob saw no camera (alice %s, bob %s)", aPC.ConnectionState(), bPC.ConnectionState())
	}
	alice.post("huddle/camera", map[string]any{"room": room, "client": "atab", "on": false}, nil)
	for ev := waitFor(t, bRest, "huddle {"); strings.Contains(ev, `"camera":true`); ev = waitFor(t, bRest, "huddle {") {
	}
}
