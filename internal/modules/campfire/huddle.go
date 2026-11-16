package campfire

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/webrtc/v4"
)

// Huddles are drop-in voice calls, one per room. The server is a Selective
// Forwarding Unit (SFU): every participant has one WebRTC connection to the
// server, sends its microphone and receives everyone else's audio, which
// the server forwards without decoding.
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
}

type clientKey struct {
	user   int64
	client string
}

type huddle struct {
	room    int64
	since   int64 // unix ms
	peers   map[*peer]bool
	tracks  map[string]*fwdTrack
	started bool
}

type peer struct {
	h       *huddle
	key     clientKey
	pc      *webrtc.PeerConnection
	muted   bool
	joined  int64
	offered bool // an offer was sent at least once
	dirty   bool // needs a new offer once the current one is answered
	closed  bool
}

type fwdTrack struct {
	owner *peer
	local *webrtc.TrackLocalStaticRTP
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
		st.Participants = append(st.Participants, Participant{User: p.key.user, Muted: p.muted, Joined: p.joined})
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
	if _, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		pc.Close()
		s.mu.Unlock()
		s.afterRemove(left)
		return err
	}
	created := h == nil
	if created {
		h = &huddle{room: room.ID, since: nowMS(), peers: map[*peer]bool{}, tracks: map[string]*fwdTrack{}}
		s.huddles[room.ID] = h
	}
	p := &peer{h: h, key: key, pc: pc, joined: nowMS()}
	h.peers[p] = true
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
	pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if remote.Kind() != webrtc.RTPCodecTypeAudio {
			return
		}
		s.forward(p, remote)
	})
	s.signalLocked(h)
	st := h.state()
	s.mu.Unlock()
	s.afterRemove(left)
	s.publish(room.ID, st)
	if created {
		go s.m.notifyHuddle(room, uid)
	}
	return nil
}

// forward copies a participant's microphone to everyone else.
func (s *sfu) forward(p *peer, remote *webrtc.TrackRemote) {
	id := "a" + strconv.FormatInt(p.key.user, 10) + "-" + p.key.client
	local, err := webrtc.NewTrackLocalStaticRTP(remote.Codec().RTPCodecCapability, id, "u"+strconv.FormatInt(p.key.user, 10))
	if err != nil {
		return
	}
	s.mu.Lock()
	if p.closed {
		s.mu.Unlock()
		return
	}
	p.h.tracks[id] = &fwdTrack{owner: p, local: local}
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
		changed := !p.offered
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
			if _, err := p.pc.AddTrack(ft.local); err == nil {
				changed = true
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
		p.offered, p.dirty = true, false
		s.m.hub.sendClient(p.key.user, p.key.client, "huddle-offer", map[string]any{"room": h.room, "sdp": offer})
	}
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
			s.m.hub.sendClient(uid, client, "huddle-offer", map[string]any{"room": room, "sdp": d})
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
	} else {
		s.signalLocked(h)
	}
}

func (s *sfu) afterRemove(ps []*peer) {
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
	s.mu.Unlock()
	for _, p := range gone {
		go p.pc.Close()
		s.m.hub.sendClient(p.key.user, p.key.client, "huddle-left", map[string]any{"room": room, "reason": "removed"})
	}
}

// notifyHuddle tells the members of private rooms and direct conversations
// who are not looking at the app that a huddle started.
func (m *Module) notifyHuddle(room *Room, starter int64) {
	if room.Kind == kindOpen {
		return // everyone: the room list shows it, no push for all
	}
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
	for _, uid := range room.Members {
		if uid != starter && m.hub.presence(uid) != presenceOnline {
			m.push.notify(uid, payload)
		}
	}
}
