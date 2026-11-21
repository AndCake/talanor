package campfire

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// Huddles are drop-in voice calls, one per room. The server is a Selective
// Forwarding Unit (SFU): every participant has one WebRTC connection to the
// server, sends its microphone (and, while sharing, the screen as VP8 video)
// and receives everyone else's, which the server forwards without decoding.
// Each connection has one receive-only video transceiver from the start for
// the screen; the browser fills it when sharing begins and the server makes
// a new offer so that the browser can answer "send".
//
// All media uses one UDP port (and the same port number over TCP when UDP
// is blocked). Signalling uses the chat's event stream: the server always
// makes the offers ("huddle-offer", also after people join or leave), the
// browser answers (POST huddle/answer); ICE candidates go both ways.

// Options configure the Campfire module.
type Options struct {
	// HuddleListen is the address for huddle media, e.g. ":7882" (UDP and
	// TCP). Empty disables huddles.
	HuddleListen string
	// HuddleIPs are public addresses announced to browsers, for servers
	// behind NAT (port forwarding the huddle port).
	HuddleIPs []string
	// STUN servers given to browsers and used by the server to learn its
	// public address ("stun:stun.l.google.com:19302").
	STUN []string
	// AllowLoopback announces 127.0.0.1 (tests).
	AllowLoopback bool
}

const (
	maxHuddle   = 25
	reconnectIn = 20 * time.Second // grace period for a tab whose event stream dropped
)

var errHuddlesOff = errors.New("voice huddles are not set up on this server")

type sfu struct {
	m    *Module
	opts Options

	startOnce sync.Once
	startErr  error
	api       *webrtc.API

	mu       sync.Mutex
	huddles  map[int64]*huddle
	byClient map[clientKey]*peer
	ended    []endedHuddle // waiting for their note (written outside the lock)
}

type clientKey struct {
	user   int64
	client string
}

type huddle struct {
	room     int64
	since    int64 // unix ms
	peers    map[*peer]bool
	tracks   map[string]*fwdTrack
	people   map[int64]bool // everyone who took part
	startMsg int64          // the note "… started a huddle"
}

// endedHuddle is what the note about a finished huddle needs.
type endedHuddle struct {
	room, since, ended, startMsg int64
	people                       []int64
}

type peer struct {
	h       *huddle
	key     clientKey
	pc      *webrtc.PeerConnection
	up      *webrtc.RTPTransceiver // receives the screen
	cam     *webrtc.RTPTransceiver // receives the camera
	muted   bool
	screen  bool // sharing the screen
	camera  bool // camera on
	joined  int64
	offered bool // an offer was sent at least once
	force   bool // make an offer even without track changes (the browser changed direction)
	dirty   bool // needs a new offer once the current one is answered
	closed  bool
}

type fwdTrack struct {
	owner *peer
	local *webrtc.TrackLocalStaticRTP
	video bool        // screen or camera
	ssrc  webrtc.SSRC // of the owner's incoming track (for key frame requests)
}

func newSFU(m *Module, opts Options) *sfu {
	return &sfu{m: m, opts: opts, huddles: map[int64]*huddle{}, byClient: map[clientKey]*peer{}}
}

func (s *sfu) enabled() bool { return s.opts.HuddleListen != "" }

// iceServers are given to browsers.
func (s *sfu) iceServers() []webrtc.ICEServer {
	if len(s.opts.STUN) == 0 {
		return []webrtc.ICEServer{}
	}
	return []webrtc.ICEServer{{URLs: s.opts.STUN}}
}

// start opens the media ports on first use (so that command line tools
// sharing the module setup never bind them).
func (s *sfu) start() error {
	if !s.enabled() {
		return errHuddlesOff
	}
	s.startOnce.Do(func() {
		s.startErr = s.listen()
		if s.startErr != nil {
			s.m.h.Logf("huddles: %v", s.startErr)
		} else {
			s.m.h.Logf("huddles: media on %s (UDP, TCP fallback)", s.opts.HuddleListen)
		}
	})
	if s.startErr != nil {
		return fmt.Errorf("voice huddles are not available: %w", s.startErr)
	}
	return nil
}

func (s *sfu) listen() error {
	udp, err := net.ListenPacket("udp", s.opts.HuddleListen)
	if err != nil {
		return err
	}
	tcpAddr := s.opts.HuddleListen
	if _, port, err := net.SplitHostPort(udp.LocalAddr().String()); err == nil && strings.HasSuffix(tcpAddr, ":0") {
		tcpAddr = strings.TrimSuffix(tcpAddr, "0") + port // tests: same random port
	}
	tcp, tcpErr := net.Listen("tcp", tcpAddr)

	se := webrtc.SettingEngine{}
	mux := ice.NewUniversalUDPMuxDefault(ice.UniversalUDPMuxParams{UDPConn: udp})
	se.SetICEUDPMux(mux)
	networks := []webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6}
	if tcpErr == nil {
		se.SetICETCPMux(webrtc.NewICETCPMux(nil, tcp, 64))
		networks = append(networks, webrtc.NetworkTypeTCP4, webrtc.NetworkTypeTCP6)
	} else {
		s.m.h.Logf("huddles: no TCP fallback: %v", tcpErr)
	}
	se.SetNetworkTypes(networks)
	// Browsers hide their local addresses behind mDNS names; the server
	// learns their real address from the connectivity checks instead.
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetIncludeLoopbackCandidate(s.opts.AllowLoopback)
	if len(s.opts.HuddleIPs) > 0 {
		if err := se.SetICEAddressRewriteRules(webrtc.ICEAddressRewriteRule{
			External: s.opts.HuddleIPs, AsCandidateType: webrtc.ICECandidateTypeHost, Mode: webrtc.ICEAddressRewriteAppend,
		}); err != nil {
			return err
		}
	}
	se.SetICETimeouts(10*time.Second, 30*time.Second, 2*time.Second)

	me := &webrtc.MediaEngine{}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2,
			SDPFmtpLine: "minptime=10;useinbandfec=1"},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return err
	}
	// Screens: VP8 works in every browser.
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000,
			RTCPFeedback: []webrtc.RTCPFeedback{{Type: "goog-remb"}, {Type: "ccm", Parameter: "fir"}, {Type: "nack"}, {Type: "nack", Parameter: "pli"}}},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return err
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		return err
	}
	s.api = webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se))
	return nil
}

// Participant is someone in a huddle.
type Participant struct {
	User   int64 `json:"user"`
	Muted  bool  `json:"muted,omitempty"`
	Screen bool  `json:"screen,omitempty"`
	Camera bool  `json:"camera,omitempty"`
	Joined int64 `json:"joined"`
}

// HuddleState is sent to everyone who can see the room.
type HuddleState struct {
	Room         int64         `json:"room"`
	Since        int64         `json:"since,omitempty"`
	Participants []Participant `json:"participants"`
}

func (h *huddle) state() HuddleState {
	st := HuddleState{Room: h.room, Since: h.since, Participants: []Participant{}}
	for p := range h.peers {
		st.Participants = append(st.Participants, Participant{User: p.key.user, Muted: p.muted, Screen: p.screen, Camera: p.camera, Joined: p.joined})
	}
	sortParticipants(st.Participants)
	return st
}

func sortParticipants(ps []Participant) {
	for i := 1; i < len(ps); i++ {
		for j := i; j > 0 && ps[j].Joined < ps[j-1].Joined; j-- {
			ps[j], ps[j-1] = ps[j-1], ps[j]
		}
	}
}

// states lists the active huddles in the given rooms.
func (s *sfu) states(visible func(room int64) bool) []HuddleState {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []HuddleState{}
	for _, h := range s.huddles {
		if visible(h.room) {
			out = append(out, h.state())
		}
	}
	return out
}

// publish tells the room's audience who is in its huddle (after s.mu).
func (s *sfu) publish(room int64, st HuddleState) {
	r, err := s.m.st.room(room)
	if err != nil {
		return
	}
	s.m.hub.send(audience(r), "huddle", st, nil)
}

// join adds a browser tab to the room's huddle. Its offer arrives on the
// tab's event stream.
func (s *sfu) join(uid int64, client string, room *Room) error {
	if err := s.start(); err != nil {
		return err
	}
	key := clientKey{uid, client}
	s.mu.Lock()
	// One huddle per person: leave any other one first (also from other tabs).
	var left []*peer
	for k, p := range s.byClient {
		if k.user == uid {
			left = append(left, p)
		}
	}
	for _, p := range left {
		s.removeLocked(p)
		if p.key != key {
			s.m.hub.sendClient(p.key.user, p.key.client, "huddle-left", map[string]any{"room": p.h.room, "reason": "elsewhere"})
		}
	}
	h := s.huddles[room.ID]
	if h != nil && len(h.peers) >= maxHuddle {
		s.mu.Unlock()
		s.afterRemove(left)
		return fmt.Errorf("the huddle is full (%d people)", maxHuddle)
	}
	pc, err := s.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		s.mu.Unlock()
		s.afterRemove(left)
		return err
	}
	recv := webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}
	_, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, recv)
	var up, cam *webrtc.RTPTransceiver
	if err == nil {
		up, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, recv)
	}
	if err == nil {
		cam, err = pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, recv)
	}
	if err != nil {
		pc.Close()
		s.mu.Unlock()
		s.afterRemove(left)
		return err
	}
	created := h == nil
	if created {
		h = &huddle{room: room.ID, since: nowMS(), peers: map[*peer]bool{}, tracks: map[string]*fwdTrack{}, people: map[int64]bool{}}
		s.huddles[room.ID] = h
	}
	p := &peer{h: h, key: key, pc: pc, up: up, cam: cam, joined: nowMS()}
	h.peers[p] = true
	h.people[uid] = true
	s.byClient[key] = p

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c != nil {
			s.m.hub.sendClient(uid, client, "huddle-ice", map[string]any{"room": room.ID, "candidate": c.ToJSON()})
		}
	})
	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			go s.leavePeer(p, "connection")
		}
	})
	pc.OnTrack(func(remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		s.forward(p, remote, receiver)
	})
	s.signalLocked(h)
	st := h.state()
	s.mu.Unlock()
	s.afterRemove(left)
	if created {
		s.m.huddleStarted(h, room, uid)
	}
	s.publish(room.ID, st)
	if created {
		go s.m.notifyHuddle(room, uid)
	}
	return nil
}

// forward copies a participant's microphone, camera or screen to everyone
// else. The stream id tells the browsers what it is: u<user> for the
// microphone, c<user> for the camera, s<user> for the screen.
func (s *sfu) forward(p *peer, remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
	video := remote.Kind() == webrtc.RTPCodecTypeVideo
	id, stream := "a", "u"
	if video {
		id, stream = "v", "s"
		if p.cam != nil && p.cam.Receiver() == receiver {
			id, stream = "c", "c"
		}
	}
	uid := strconv.FormatInt(p.key.user, 10)
	id += uid + "-" + p.key.client
	local, err := webrtc.NewTrackLocalStaticRTP(remote.Codec().RTPCodecCapability, id, stream+uid)
	if err != nil {
		return
	}
	s.mu.Lock()
	if p.closed {
		s.mu.Unlock()
		return
	}
	p.h.tracks[id] = &fwdTrack{owner: p, local: local, video: video, ssrc: remote.SSRC()}
	s.signalLocked(p.h)
	s.mu.Unlock()

	for {
		pkt, _, err := remote.ReadRTP()
		if err != nil {
			break
		}
		if err := local.WriteRTP(pkt); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			break
		}
	}
	s.mu.Lock()
	if t := p.h.tracks[id]; t != nil && t.local == local {
		delete(p.h.tracks, id)
		s.signalLocked(p.h)
	}
	s.mu.Unlock()
}

// signalLocked brings every connection of the huddle up to date with the
// forwarded tracks and sends new offers. Connections still waiting for an
// answer are marked and updated when it arrives.
func (s *sfu) signalLocked(h *huddle) {
	for p := range h.peers {
		if p.closed {
			continue
		}
		if p.pc.SignalingState() != webrtc.SignalingStateStable {
			p.dirty = true
			continue
		}
		changed := !p.offered || p.force
		have := map[string]bool{}
		for _, sender := range p.pc.GetSenders() {
			t := sender.Track()
			if t == nil {
				continue
			}
			if ft := h.tracks[t.ID()]; ft == nil || ft.owner == p {
				if err := p.pc.RemoveTrack(sender); err == nil {
					changed = true
				}
				continue
			}
			have[t.ID()] = true
		}
		for id, ft := range h.tracks {
			if ft.owner == p || have[id] {
				continue
			}
			if sender, err := p.pc.AddTrack(ft.local); err == nil {
				changed = true
				go readRTCP(sender, ft)
				if ft.video {
					ft.keyFrame() // the new viewer needs a picture to start from
				}
			}
		}
		if !changed {
			continue
		}
		offer, err := p.pc.CreateOffer(nil)
		if err != nil {
			p.dirty = true
			continue
		}
		if err := p.pc.SetLocalDescription(offer); err != nil {
			p.dirty = true
			continue
		}
		p.offered, p.dirty, p.force = true, false, false
		s.m.hub.sendClient(p.key.user, p.key.client, "huddle-offer", p.offerEvent(offer))
	}
}

// offerEvent tells the browser which transceivers take its screen and
// its camera.
func (p *peer) offerEvent(sdp any) map[string]any {
	return map[string]any{"room": p.h.room, "sdp": sdp, "video": p.up.Mid(), "camera": p.cam.Mid()}
}

// readRTCP handles the viewers' feedback on a forwarded track: requests
// for a key frame go to the person who shares the screen.
func readRTCP(sender *webrtc.RTPSender, ft *fwdTrack) {
	for {
		pkts, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		if !ft.video {
			continue
		}
		for _, pk := range pkts {
			switch pk.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				ft.keyFrame()
			}
		}
	}
}

func (ft *fwdTrack) keyFrame() {
	ft.owner.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(ft.ssrc)}})
}

func (s *sfu) peer(uid int64, client string, room int64) (*peer, error) {
	p := s.byClient[clientKey{uid, client}]
	if p == nil || p.closed || p.h.room != room {
		return nil, errors.New("you are not in this huddle")
	}
	return p, nil
}

func (s *sfu) answer(uid int64, client string, room int64, sdp webrtc.SessionDescription) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.peer(uid, client, room)
	if err != nil {
		return err
	}
	if sdp.Type != webrtc.SDPTypeAnswer {
		return errors.New("expected an answer")
	}
	if err := p.pc.SetRemoteDescription(sdp); err != nil {
		return err
	}
	if p.dirty {
		s.signalLocked(p.h)
	}
	return nil
}

func (s *sfu) candidate(uid int64, client string, room int64, c webrtc.ICECandidateInit) error {
	s.mu.Lock()
	p, err := s.peer(uid, client, room)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return p.pc.AddICECandidate(c)
}

// resync re-sends an offer that may have been lost while the tab's event
// stream was reconnecting.
func (s *sfu) resync(uid int64, client string, room int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.peer(uid, client, room)
	if err != nil {
		return err
	}
	if p.pc.SignalingState() == webrtc.SignalingStateHaveLocalOffer {
		if d := p.pc.LocalDescription(); d != nil {
			s.m.hub.sendClient(uid, client, "huddle-offer", p.offerEvent(d))
		}
		return nil
	}
	s.signalLocked(p.h)
	return nil
}

func (s *sfu) mute(uid int64, client string, room int64, muted bool) error {
	s.mu.Lock()
	p, err := s.peer(uid, client, room)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	p.muted = muted
	st := p.h.state()
	s.mu.Unlock()
	s.publish(room, st)
	return nil
}

// screen records that a participant started or stopped sharing the
// screen. Starting needs a new offer: the browser now sends video.
func (s *sfu) screen(uid int64, client string, room int64, on bool) error {
	return s.video(uid, client, room, on, false)
}

// camera records that a participant turned the camera on or off.
func (s *sfu) camera(uid int64, client string, room int64, on bool) error {
	return s.video(uid, client, room, on, true)
}

func (s *sfu) video(uid int64, client string, room int64, on, camera bool) error {
	s.mu.Lock()
	p, err := s.peer(uid, client, room)
	if err != nil {
		s.mu.Unlock()
		if camera {
			return errors.New("join the huddle to turn on your camera")
		}
		return errors.New("join the huddle to share your screen")
	}
	if camera {
		p.camera = on
	} else {
		p.screen = on
	}
	if on {
		p.force = true
		s.signalLocked(p.h)
		prefix := "v"
		if camera {
			prefix = "c"
		}
		for id, t := range p.h.tracks {
			if t.owner == p && t.video && strings.HasPrefix(id, prefix) {
				t.keyFrame() // on again on the same track
			}
		}
	}
	st := p.h.state()
	s.mu.Unlock()
	s.publish(room, st)
	return nil
}

// leave removes a tab from its huddle.
func (s *sfu) leave(uid int64, client string) {
	s.mu.Lock()
	p := s.byClient[clientKey{uid, client}]
	s.mu.Unlock()
	if p != nil {
		s.leavePeer(p, "")
	}
}

func (s *sfu) leavePeer(p *peer, reason string) {
	s.mu.Lock()
	if p.closed {
		s.mu.Unlock()
		return
	}
	s.removeLocked(p)
	s.mu.Unlock()
	if reason != "" {
		s.m.hub.sendClient(p.key.user, p.key.client, "huddle-left", map[string]any{"room": p.h.room, "reason": reason})
	}
	s.afterRemove([]*peer{p})
}

// removeLocked drops a peer and its tracks; afterRemove closes it and
// publishes the new state (both outside the lock).
func (s *sfu) removeLocked(p *peer) {
	p.closed = true
	h := p.h
	delete(h.peers, p)
	if s.byClient[p.key] == p {
		delete(s.byClient, p.key)
	}
	for id, t := range h.tracks {
		if t.owner == p {
			delete(h.tracks, id)
		}
	}
	if len(h.peers) == 0 {
		delete(s.huddles, h.room)
		e := endedHuddle{room: h.room, since: h.since, ended: nowMS(), startMsg: h.startMsg}
		for uid := range h.people {
			e.people = append(e.people, uid)
		}
		s.ended = append(s.ended, e)
	} else {
		s.signalLocked(h)
	}
}

func (s *sfu) afterRemove(ps []*peer) {
	s.mu.Lock()
	ended := s.ended
	s.ended = nil
	s.mu.Unlock()
	for _, e := range ended {
		s.m.huddleEnded(e)
	}
	rooms := map[int64]bool{}
	for _, p := range ps {
		go p.pc.Close()
		rooms[p.h.room] = true
	}
	for room := range rooms {
		s.mu.Lock()
		st := HuddleState{Room: room, Participants: []Participant{}}
		if h := s.huddles[room]; h != nil {
			st = h.state()
		}
		s.mu.Unlock()
		s.publish(room, st)
	}
}

// clientGone is called when a tab's event stream ends. The tab may just be
// reconnecting, so it keeps its place for a while.
func (s *sfu) clientGone(uid int64, client string) {
	s.mu.Lock()
	_, in := s.byClient[clientKey{uid, client}]
	s.mu.Unlock()
	if !in {
		return
	}
	time.AfterFunc(reconnectIn, func() {
		if !s.m.hub.hasClient(uid, client) {
			s.leave(uid, client)
		}
	})
}

// dropUsers removes people from a room's huddle (they lost access).
func (s *sfu) dropUsers(room int64, users []int64) {
	s.mu.Lock()
	h := s.huddles[room]
	var gone []*peer
	if h != nil {
		for p := range h.peers {
			for _, u := range users {
				if p.key.user == u {
					gone = append(gone, p)
				}
			}
		}
	}
	for _, p := range gone {
		s.removeLocked(p)
	}
	s.mu.Unlock()
	for _, p := range gone {
		s.m.hub.sendClient(p.key.user, p.key.client, "huddle-left", map[string]any{"room": room, "reason": "removed"})
	}
	if len(gone) > 0 {
		s.afterRemove(gone)
	}
}

// endRoom closes the huddle of a deleted room.
func (s *sfu) endRoom(room int64) {
	s.mu.Lock()
	h := s.huddles[room]
	var gone []*peer
	if h != nil {
		for p := range h.peers {
			gone = append(gone, p)
		}
		for _, p := range gone {
			s.removeLocked(p)
		}
	}
	// The room is gone, and with it the place for a note.
	kept := s.ended[:0]
	for _, e := range s.ended {
		if e.room != room {
			kept = append(kept, e)
		}
	}
	s.ended = kept
	s.mu.Unlock()
	for _, p := range gone {
		go p.pc.Close()
		s.m.hub.sendClient(p.key.user, p.key.client, "huddle-left", map[string]any{"room": room, "reason": "removed"})
	}
}

// huddleNote is the body of the notes about a huddle (JSON).
type huddleNote struct {
	Since  int64   `json:"since"`
	Ended  int64   `json:"ended,omitempty"`
	People []int64 `json:"people,omitempty"`
}

func (n huddleNote) String() string {
	b, _ := json.Marshal(n)
	return string(b)
}

// huddleStarted writes "… started a huddle" into the room.
func (m *Module) huddleStarted(h *huddle, room *Room, starter int64) {
	u, err := m.h.UserByID(starter)
	if err != nil {
		return
	}
	msg, err := m.st.note(room.ID, u, noteHuddle, huddleNote{Since: h.since}.String())
	if err != nil {
		m.h.Logf("huddle note: %v", err)
		return
	}
	m.sfu.mu.Lock()
	h.startMsg = msg.ID
	m.sfu.mu.Unlock()
	m.hub.send(audience(room), "message", msg, nil)
}

// huddleEnded notes the end of a huddle: in the start note when nothing
// was written since (one line for a short call), otherwise as a new note.
func (m *Module) huddleEnded(e endedHuddle) {
	room, err := m.st.room(e.room)
	if err != nil {
		return
	}
	sort.Slice(e.people, func(i, j int) bool { return e.people[i] < e.people[j] })
	body := huddleNote{Since: e.since, Ended: e.ended, People: e.people}.String()
	if e.startMsg > 0 && room.LastMessage == e.startMsg {
		if _, err := m.st.db.Exec(`UPDATE campfire_messages SET body=? WHERE id=? AND kind=?`, body, e.startMsg, noteHuddle); err == nil {
			if msg, err := m.st.message(e.startMsg); err == nil {
				m.hub.send(audience(room), "message-edit", msg, nil)
			}
			return
		}
	}
	msg, err := m.st.note(room.ID, nil, noteHuddleEnd, body)
	if err != nil {
		m.h.Logf("huddle note: %v", err)
		return
	}
	m.hub.send(audience(room), "message", msg, nil)
}

// notifyHuddle tells the people who get every notification of the room
// (by default: direct conversations) and are not looking at the app that
// a huddle started.
func (m *Module) notifyHuddle(room *Room, starter int64) {
	from, err := m.h.UserByID(starter)
	if err != nil {
		return
	}
	where := ""
	if room.Kind != kindDirect {
		where = " in " + room.Name
	}
	payload := map[string]any{
		"title": from.DisplayName + " started a huddle" + where, "body": "Tap to join the call.", "room": room.ID,
		"tag": "huddle-" + strconv.FormatInt(room.ID, 10), "url": m.h.URL(appPath) + "#room=" + strconv.FormatInt(room.ID, 10),
	}
	members := room.Members
	if room.Kind == kindOpen {
		users, err := m.h.Users()
		if err != nil {
			return
		}
		for _, u := range users {
			members = append(members, u.ID)
		}
	}
	levels := m.st.notifyLevels(room)
	for _, uid := range members {
		level := levels[uid]
		if level == "" {
			level = defaultNotify(room.Kind)
		}
		if uid != starter && level == notifyEverything {
			m.push.notify(uid, payload)
		}
	}
}
