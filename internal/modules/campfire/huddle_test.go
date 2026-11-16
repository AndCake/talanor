package campfire

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

// postQuiet is post for goroutines (no t.Fatal).
func (c *client) postQuiet(p string, in any) {
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(http.MethodPost, c.e.url+"/index.php/apps/campfire/api/"+p, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("requesttoken", c.csrf)
	if resp, err := c.c.Do(req); err == nil {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

func testPC(t *testing.T) *webrtc.PeerConnection {
	t.Helper()
	se := webrtc.SettingEngine{}
	se.SetIncludeLoopbackCandidate(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	return pc
}

// signal answers the server's offers like a browser; other events go to the
// returned channel.
func signal(c *client, events <-chan string, pc *webrtc.PeerConnection, room int64, tab string) <-chan string {
	rest := make(chan string, 100)
	pc.OnICECandidate(func(cand *webrtc.ICECandidate) {
		if cand != nil {
			c.postQuiet("huddle/ice", map[string]any{"room": room, "client": tab, "candidate": cand.ToJSON()})
		}
	})
	go func() {
		for ev := range events {
			name, data, _ := strings.Cut(ev, " ")
			switch name {
			case "huddle-offer":
				var d struct {
					SDP webrtc.SessionDescription `json:"sdp"`
				}
				json.Unmarshal([]byte(data), &d)
				if pc.SetRemoteDescription(d.SDP) != nil {
					continue
				}
				answer, err := pc.CreateAnswer(nil)
				if err != nil || pc.SetLocalDescription(answer) != nil {
					continue
				}
				c.postQuiet("huddle/answer", map[string]any{"room": room, "client": tab, "sdp": answer})
			case "huddle-ice":
				var d struct {
					Candidate webrtc.ICECandidateInit `json:"candidate"`
				}
				json.Unmarshal([]byte(data), &d)
				pc.AddICECandidate(d.Candidate)
			default:
				rest <- ev
			}
		}
		close(rest)
	}()
	return rest
}

func TestHuddleForwardsAudio(t *testing.T) {
	e := newEnv(t, Options{HuddleListen: "127.0.0.1:0", AllowLoopback: true})
	alice, bob := e.login("alice", "secret-alice"), e.login("bob", "secret-bob")
	room := lobby(t, alice)
	if !alice.boot()["huddleOn"].(bool) {
		t.Fatal("huddles off")
	}
	aEv, bEv := alice.stream("atab"), bob.stream("btab")
	waitFor(t, aEv, "hello ")
	waitFor(t, bEv, "hello ")

	// alice sends a microphone (Opus silence frames), bob only listens.
	aPC, bPC := testPC(t), testPC(t)
	mic, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2}, "mic", "alice")
	if _, err := aPC.AddTrack(mic); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				mic.WriteSample(media.Sample{Data: []byte{0xf8, 0xff, 0xfe}, Duration: 20 * time.Millisecond})
			}
		}
	}()
	heard := make(chan string, 1)
	bPC.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if _, _, err := tr.ReadRTP(); err == nil {
			select {
			case heard <- tr.StreamID():
			default:
			}
		}
	})
	aRest := signal(alice, aEv, aPC, room, "atab")
	bRest := signal(bob, bEv, bPC, room, "btab")

	// Not ready without the tab's event stream; a stranger to a private room is refused.
	if st := alice.post("huddle/join", map[string]any{"room": room, "client": "nostream"}, nil); st != http.StatusConflict {
		t.Fatalf("join without stream: %d", st)
	}
	if st := alice.post("huddle/join", map[string]any{"room": room, "client": "atab"}, nil); st != 200 {
		t.Fatalf("alice join: %d", st)
	}
	waitFor(t, bRest, fmt.Sprintf(`huddle {"room":%d`, room))
	if st := bob.post("huddle/join", map[string]any{"room": room, "client": "btab"}, nil); st != 200 {
		t.Fatalf("bob join: %d", st)
	}
	select {
	case id := <-heard:
		if id != fmt.Sprintf("u%d", alice.me.ID) {
			t.Fatalf("stream id %q", id)
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("bob heard nothing (alice %s, bob %s)", aPC.ConnectionState(), bPC.ConnectionState())
	}

	// State: both in, then mute and leave.
	var boot map[string]any
	bob.get("/index.php/apps/campfire/api/bootstrap", &boot)
	if hs := boot["huddles"].([]any); len(hs) != 1 || len(hs[0].(map[string]any)["participants"].([]any)) != 2 {
		t.Fatalf("huddles %v", boot["huddles"])
	}
	alice.post("huddle/mute", map[string]any{"room": room, "client": "atab", "muted": true}, nil)
	waitFor(t, bRest, `huddle {"room":`)
	bob.post("huddle/leave", map[string]any{"client": "btab"}, nil)
	ev := waitFor(t, aRest, fmt.Sprintf(`huddle {"room":%d`, room))
	for !strings.Contains(ev, `"participants":[{"user":`+fmt.Sprint(alice.me.ID)+`,"muted":true`) || strings.Count(ev, `"user"`) != 1 {
		ev = waitFor(t, aRest, fmt.Sprintf(`huddle {"room":%d`, room))
	}
	alice.post("huddle/leave", map[string]any{"client": "atab"}, nil)
	waitFor(t, bRest, fmt.Sprintf(`huddle {"room":%d,"participants":[]}`, room))
}

func TestHuddlesOffAndAccess(t *testing.T) {
	e := newEnv(t)
	alice := e.login("alice", "secret-alice")
	if alice.boot()["huddleOn"].(bool) {
		t.Fatal("huddles on without a port")
	}
	if st := alice.post("huddle/join", map[string]any{"room": lobby(t, alice), "client": "x"}, nil); st != http.StatusNotFound {
		t.Fatalf("join with huddles off: %d", st)
	}

	e2 := newEnv(t, Options{HuddleListen: "127.0.0.1:0", AllowLoopback: true})
	a2, b2 := e2.login("alice", "secret-alice"), e2.login("bob", "secret-bob")
	var room Room
	a2.post("rooms/create", map[string]any{"name": "Private", "closed": true}, &room)
	waitFor(t, b2.stream("b"), "hello ")
	if st := b2.post("huddle/join", map[string]any{"room": room.ID, "client": "b"}, nil); st != http.StatusNotFound {
		t.Fatalf("bob joined a private room's huddle: %d", st)
	}
}
