package voice

import (
	"encoding/json"
	"log"
	"net"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/stats"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
)

// ParticipantState is the public view of a voice participant.
type ParticipantState struct {
	UserID        uuid.UUID `json:"user_id"`
	Username      string    `json:"username"`
	AvatarPath    string    `json:"avatar_path,omitempty"`
	Muted         bool      `json:"muted"`
	Deafened      bool      `json:"deafened"`
	Speaking      bool      `json:"speaking"`
	ScreenSharing bool      `json:"screen_sharing"`
	ScreenAudio   bool      `json:"screen_audio"`
	CameraOn      bool      `json:"camera_on"`
}

// JoinResult is returned from AddParticipant with the SDP offer and transceiver MIDs.
type JoinResult struct {
	SDP             json.RawMessage
	TransceiverMIDs map[string]string // mic_audio, camera_video, screen_video, screen_audio → MID strings
	OfferID         uint64            // the answer must name this offer, see HandleAnswer
	// Message is the complete voice_offer event for the browser.
	Message []byte
}

// SendToCallFunc delivers signalling to the one connection that holds a call.
// A user can have the app open in several tabs or on several devices, and only
// the one that joined may see the call's offers and network candidates.
type SendToCallFunc func(userID uuid.UUID, callID string, data []byte)

// Reasons a browser is given when the server ends its call (voice_ended).
const (
	// EndReasonReplaced: the same person joined a call from another tab or device.
	EndReasonReplaced = "replaced"
	// EndReasonConnectionLost: the call's media connection failed.
	EndReasonConnectionLost = "connection_lost"
	// EndReasonRevoked: the channel disappeared or the user lost membership.
	EndReasonRevoked       = "access_revoked"
	EndReasonEndedRemotely = "ended_remotely"
)

// participant is the internal state for one user in a voice session.
type participant struct {
	UserID   uuid.UUID
	joinedAt time.Time
	// CallID is chosen by the browser tab that joined. It ties this participant
	// to that one tab, across WebSocket reconnects, and tells its signalling
	// apart from anything the same person's other tabs or devices send.
	CallID string
	// Account-only metadata. Unlike CallID, the reference can be shown to
	// another device to let it end or replace this particular call.
	ref           string
	sessionID     string
	device        string
	Username      string
	AvatarPath    string
	PC            *webrtc.PeerConnection
	Muted         bool // Manual preference, retained while deafened.
	Deafened      bool
	Speaking      bool
	ScreenSharing bool
	ScreenAudio   bool
	CameraOn      bool
	outputTracks  map[uuid.UUID]*webrtc.TrackLocalStaticRTP // keyed by source user ID
	// Screen share output tracks forwarded to this participant from the sharer
	screenVideoTracks map[uuid.UUID]*webrtc.TrackLocalStaticRTP
	screenAudioTracks map[uuid.UUID]*webrtc.TrackLocalStaticRTP
	// Camera output tracks forwarded to this participant from other users
	cameraVideoTracks map[uuid.UUID]*webrtc.TrackLocalStaticRTP
	// Pre-allocated recv transceivers (created at join, never removed)
	audioRecvTransceiver       *webrtc.RTPTransceiver
	cameraRecvTransceiver      *webrtc.RTPTransceiver
	screenVideoRecvTransceiver *webrtc.RTPTransceiver
	screenAudioRecvTransceiver *webrtc.RTPTransceiver
	renego                     sync.Mutex  // serializes renegotiation per participant
	needsRenegotiation         atomic.Bool // set when renegotiation was deferred
	// When this participant's browser was last asked for a keyframe (Unix
	// nanoseconds), per video stream. See requestKeyframeFrom.
	lastCameraKeyframeRequest atomic.Int64
	lastScreenKeyframeRequest atomic.Int64
	disconnectEpoch           atomic.Uint64

	// Offers are numbered so an answer can be matched to the offer it is for.
	// pendingOfferID is the offer still waiting for its answer (0 = none). An
	// offer can be sent twice (see Resume), so the browser can answer it twice,
	// and the second answer must not be applied to a later offer.
	offerMu        sync.Mutex
	offerSeq       uint64
	pendingOfferID uint64
	pendingMessage []byte
}

// VoiceSession manages a single voice channel's WebRTC connections.
type VoiceSession struct {
	ChannelID      uuid.UUID
	mu             sync.RWMutex
	participants   map[uuid.UUID]*participant
	screenSharerID *uuid.UUID // who is currently screen sharing (nil = nobody)
	sendToCall     SendToCallFunc
	callConnected  func(uuid.UUID, string) bool
	callChanged    func(uuid.UUID)
	onEvent        func(data []byte)
	onRemove       func(userID uuid.UUID) // called when a participant is removed (ICE failure, etc.)
}

// NewVoiceSession creates a voice session for the given channel.
func NewVoiceSession(channelID uuid.UUID, sendToCall SendToCallFunc, onEvent func([]byte), onRemove func(uuid.UUID)) *VoiceSession {
	return &VoiceSession{
		ChannelID:    channelID,
		participants: make(map[uuid.UUID]*participant),
		sendToCall:   sendToCall,
		onEvent:      onEvent,
		onRemove:     onRemove,
	}
}

func newMediaEngine() (*webrtc.MediaEngine, error) {
	m := &webrtc.MediaEngine{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeOpus,
			ClockRate:   48000,
			Channels:    2,
			SDPFmtpLine: "minptime=10;useinbandfec=1",
		},
		PayloadType: 111,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	// VP8 for screen sharing video
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeVP8,
			ClockRate: 90000,
		},
		PayloadType: 96,
	}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	return m, nil
}

// gatherHostIPs returns non-loopback IPv4 addresses from all interfaces,
// including POINTOPOINT (tailscale0) which Pion normally skips.
func gatherHostIPs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ips []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipNet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipNet.IP.To4()
			if ip == nil {
				continue
			}
			ips = append(ips, ip.String())
		}
	}
	return ips
}

func newPeerConnection(me *webrtc.MediaEngine) (*webrtc.PeerConnection, error) {
	i := &interceptor.Registry{}
	statsFactory, err := stats.NewInterceptor()
	if err != nil {
		return nil, err
	}
	i.Add(statsFactory)
	if err := webrtc.RegisterDefaultInterceptors(me, i); err != nil {
		return nil, err
	}

	se := webrtc.SettingEngine{}
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)

	// Include all interface IPs (including POINTOPOINT like tailscale0)
	// so browsers can reach the server via Tailscale.
	if ips := gatherHostIPs(); len(ips) > 0 {
		se.SetNAT1To1IPs(ips, webrtc.ICECandidateTypeHost)
	}

	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(me),
		webrtc.WithInterceptorRegistry(i),
		webrtc.WithSettingEngine(se),
	)
	return api.NewPeerConnection(webrtc.Configuration{})
}

// AddParticipant creates a PeerConnection for the user, pre-allocates all 4 recv
// transceivers (mic, camera, screen video, screen audio), sets up track forwarding,
// and returns a JoinResult with the SDP offer and transceiver MIDs.
// callID names the browser tab that is joining. If the user is already in this
// session under another call (another tab or device), that call is ended and
// its browser is told.
func (s *VoiceSession) AddParticipant(userID uuid.UUID, callID, username, avatarPath string) (*JoinResult, error) {
	return s.addParticipant(userID, callID, username, avatarPath, "", "")
}

func (s *VoiceSession) addParticipant(userID uuid.UUID, callID, username, avatarPath, sessionID, device string) (*JoinResult, error) {
	s.mu.Lock()

	// If already present, remove first
	if existing, ok := s.participants[userID]; ok {
		s.removeParticipantLocked(existing)
		if existing.CallID != callID {
			defer s.notifyCallEnded(existing, EndReasonReplaced)
		}
	}

	me, err := newMediaEngine()
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}
	pc, err := newPeerConnection(me)
	if err != nil {
		s.mu.Unlock()
		return nil, err
	}

	p := &participant{
		UserID:            userID,
		joinedAt:          time.Now(),
		CallID:            callID,
		ref:               uuid.NewString(),
		sessionID:         sessionID,
		device:            device,
		Username:          username,
		AvatarPath:        avatarPath,
		PC:                pc,
		outputTracks:      make(map[uuid.UUID]*webrtc.TrackLocalStaticRTP),
		screenVideoTracks: make(map[uuid.UUID]*webrtc.TrackLocalStaticRTP),
		screenAudioTracks: make(map[uuid.UUID]*webrtc.TrackLocalStaticRTP),
		cameraVideoTracks: make(map[uuid.UUID]*webrtc.TrackLocalStaticRTP),
	}

	// Pre-allocate all 4 recv-only transceivers so the client can send media
	// without renegotiation. Order: mic audio, camera video, screen video, screen audio.
	audioRecvTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	if err != nil {
		pc.Close()
		s.mu.Unlock()
		return nil, err
	}
	p.audioRecvTransceiver = audioRecvTr

	cameraRecvTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	if err != nil {
		pc.Close()
		s.mu.Unlock()
		return nil, err
	}
	p.cameraRecvTransceiver = cameraRecvTr

	screenVideoRecvTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	if err != nil {
		pc.Close()
		s.mu.Unlock()
		return nil, err
	}
	p.screenVideoRecvTransceiver = screenVideoRecvTr

	screenAudioRecvTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionRecvonly,
	})
	if err != nil {
		pc.Close()
		s.mu.Unlock()
		return nil, err
	}
	p.screenAudioRecvTransceiver = screenAudioRecvTr

	// Create output tracks on the NEW participant's PC for each existing participant.
	// We do NOT touch existing participants' PCs here — their output tracks for
	// the new user are added during renegotiation (addOutputTracksForUser) to avoid
	// corrupting their signaling state.
	for otherID, _ := range s.participants {
		if err := s.addOutputTracksForUser(p, otherID); err != nil {
			pc.Close()
			s.mu.Unlock()
			return nil, err
		}
	}

	// OnTrack: match incoming tracks to pre-allocated recv transceivers
	pc.OnTrack(func(remote *webrtc.TrackRemote, receiver *webrtc.RTPReceiver) {
		codec := remote.Codec().MimeType
		log.Printf("voice: OnTrack fired for user %s, codec=%s, streamID=%s, kind=%s", userID, codec, remote.StreamID(), remote.Kind())

		// Use the negotiated receiver, never the label supplied by a client.
		switch receiver {
		case p.audioRecvTransceiver.Receiver():
			go s.forwardTrack(p, remote, microphone)
		case p.cameraRecvTransceiver.Receiver():
			go s.forwardTrack(p, remote, cameraVideo)
		case p.screenVideoRecvTransceiver.Receiver():
			go s.forwardTrack(p, remote, screenVideo)
		case p.screenAudioRecvTransceiver.Receiver():
			go s.forwardTrack(p, remote, screenAudio)
		}
	})

	// OnICECandidate: send candidates to client
	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		data, err := json.Marshal(map[string]interface{}{
			"type":       "voice_ice_candidate",
			"channel_id": s.ChannelID.String(),
			"call_id":    callID,
			"candidate":  c.ToJSON(),
		})
		if err != nil {
			log.Printf("voice: marshal ICE candidate error: %v", err)
			return
		}
		s.sendToCall(userID, callID, data)
	})

	// Pion reports a disconnected peer well before its terminal failure.
	// Distinguish a temporary media interruption from a vanished tab.
	pc.OnConnectionStateChange(func(state webrtc.PeerConnectionState) {
		log.Printf("voice: user %s PC state → %s (trigger: OnConnectionStateChange)", userID, state)
		switch state {
		case webrtc.PeerConnectionStateConnected:
			// If renegotiation was deferred waiting for ICE to connect, run it now
			if p.needsRenegotiation.CompareAndSwap(true, false) {
				log.Printf("voice: user %s now connected, running deferred renegotiate", userID)
				go s.renegotiate(userID, p, uuid.Nil)
			}
		case webrtc.PeerConnectionStateDisconnected:
			if s.callConnected != nil {
				epoch := p.disconnectEpoch.Add(1)
				go s.watchDisconnected(p, func() bool {
					return p.disconnectEpoch.Load() == epoch && pc.ConnectionState() == webrtc.PeerConnectionStateDisconnected
				})
			}
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			s.removeLostPeer(p, nil)
		}
	})

	s.participants[userID] = p
	log.Printf("voice: added participant %s (%s), total=%d", userID, username, len(s.participants))

	// Collect participants that need renegotiation before releasing the lock
	othersToRenegotiate := make(map[uuid.UUID]*participant)
	for id, op := range s.participants {
		if id != userID {
			othersToRenegotiate[id] = op
		}
	}

	s.mu.Unlock()

	// cleanupOnFailure removes the partially-added participant and renegotiates others
	// to remove the output tracks that were added to their PCs.
	cleanupOnFailure := func() {
		s.mu.Lock()
		if s.participants[userID] != p {
			s.mu.Unlock()
			return
		}
		s.removeParticipantLocked(p)
		remaining := make(map[uuid.UUID]*participant, len(s.participants))
		for id, op := range s.participants {
			remaining[id] = op
		}
		s.mu.Unlock()
		s.notifyCallChanged(userID)
		for id, op := range remaining {
			s.renegotiate(id, op, uuid.Nil)
		}
	}

	// Create SDP offer outside the lock — ICE gathering needs signaling to work
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		cleanupOnFailure()
		return nil, err
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		cleanupOnFailure()
		return nil, err
	}

	// Wait for ICE gathering outside the lock
	gatherComplete := webrtc.GatheringCompletePromise(pc)
	select {
	case <-gatherComplete:
	case <-time.After(5 * time.Second):
		log.Printf("voice: ICE gathering timed out for user %s", userID)
	}

	sdp, err := json.Marshal(pc.LocalDescription())
	if err != nil {
		cleanupOnFailure()
		return nil, err
	}

	// Extract MIDs from the pre-allocated recv transceivers
	mids := map[string]string{
		"mic_audio":    audioRecvTr.Mid(),
		"camera_video": cameraRecvTr.Mid(),
		"screen_video": screenVideoRecvTr.Mid(),
		"screen_audio": screenAudioRecvTr.Mid(),
	}

	message, offerID, err := s.prepareOffer(p, sdp, mids)
	if err != nil {
		cleanupOnFailure()
		return nil, err
	}

	// Renegotiate existing participants so they get the new output tracks.
	// This is where output tracks for the new user get added to existing PCs
	// (inside renegotiate, once their signaling state is stable).
	//
	// MUST run off the caller's goroutine: AddParticipant is called from the
	// joining user's WebSocket ReadPump, which is strictly sequential per
	// connection. renegotiate blocks on ICE gathering, so doing it inline
	// stalls the joiner's ReadPump AND delays the joiner's own offer (sent
	// only after Join returns) — which deadlocks the whole signaling exchange.
	// Each renegotiate is independently serialized by p.renego, so a detached
	// goroutine here is safe.
	go func() {
		for id, op := range othersToRenegotiate {
			s.renegotiate(id, op, userID)
		}
	}()

	return &JoinResult{SDP: sdp, TransceiverMIDs: mids, OfferID: offerID, Message: message}, nil
}

// Retain the exact offer sent, so a concurrent answer or new offer cannot
// pair a stale offer ID with a different SDP on resume.
func (s *VoiceSession) prepareOffer(p *participant, sdp json.RawMessage, mids map[string]string) ([]byte, uint64, error) {
	p.offerMu.Lock()
	defer p.offerMu.Unlock()
	p.offerSeq++
	offerID := p.offerSeq
	out := map[string]interface{}{
		"type":       "voice_offer",
		"channel_id": s.ChannelID.String(),
		"call_id":    p.CallID,
		"offer_id":   offerID,
		"sdp":        sdp,
	}
	if mids != nil {
		out["transceiver_mids"] = mids
	}
	message, err := json.Marshal(out)
	if err == nil {
		p.pendingOfferID = offerID
		p.pendingMessage = message
	}
	return message, offerID, err
}

// Account subscribers also need removals that have no client request, such
// as a stale sweep, an ICE failure, or deleting a channel while disconnected.
func (s *VoiceSession) notifyCallChanged(userID uuid.UUID) {
	if s.callChanged != nil {
		s.callChanged(userID)
	}
}

// notifyCallEnded tells the browser that holds a call that the server has
// ended it, so the tab can drop its side instead of showing a dead call.
func (s *VoiceSession) notifyCallEnded(p *participant, reason string) {
	data, err := json.Marshal(map[string]interface{}{
		"type":       "voice_ended",
		"channel_id": s.ChannelID.String(),
		"call_id":    p.CallID,
		"reason":     reason,
	})
	if err != nil {
		return
	}
	s.sendToCall(p.UserID, p.CallID, data)
}

// participantForCall returns the user's participant if it belongs to callID.
// Signalling from any other tab or device of the same person finds nothing.
func (s *VoiceSession) participantForCall(userID uuid.UUID, callID string) *participant {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, ok := s.participants[userID]
	if !ok || p.CallID != callID {
		return nil
	}
	return p
}

// InCall reports whether the user is in this session under callID.
func (s *VoiceSession) InCall(userID uuid.UUID, callID string) bool {
	return s.participantForCall(userID, callID) != nil
}

// Resume is called when the browser that holds a call comes back on a new
// WebSocket. It reports whether the call still exists. An offer that is still
// waiting for its answer is sent again: it, or its answer, may have been lost
// with the old connection, and until it is answered this participant cannot
// be given anyone who joins later.
func (s *VoiceSession) Resume(userID uuid.UUID, callID string) bool {
	p := s.participantForCall(userID, callID)
	if p == nil {
		return false
	}
	p.offerMu.Lock()
	message := p.pendingMessage
	p.offerMu.Unlock()
	if message != nil {
		s.sendToCall(userID, callID, message)
	}
	return true
}

// addOutputTracksForUser creates 4 sendonly output tracks (audio, camera, screen video,
// screen audio) on viewer's PC for sourceID. Caller must hold s.mu.
func (s *VoiceSession) addOutputTracksForUser(viewer *participant, sourceID uuid.UUID) error {
	pc := viewer.PC

	// Audio
	audioTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"audio-"+sourceID.String(),
		"voice-"+s.ChannelID.String(),
	)
	if err != nil {
		return err
	}
	tr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	if err != nil {
		return err
	}
	if err := tr.Sender().ReplaceTrack(audioTrack); err != nil {
		return err
	}
	viewer.outputTracks[sourceID] = audioTrack

	// Camera video
	camTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		"camera-video-"+sourceID.String(),
		"camera-"+sourceID.String(),
	)
	if err != nil {
		return err
	}
	camTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	if err != nil {
		return err
	}
	if err := camTr.Sender().ReplaceTrack(camTrack); err != nil {
		return err
	}
	viewer.cameraVideoTracks[sourceID] = camTrack
	go s.relayKeyframeRequests(camTr.Sender(), sourceID, false)

	// Screen video
	svTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: 90000},
		"screen-video-"+sourceID.String(),
		"screen-"+sourceID.String(),
	)
	if err != nil {
		return err
	}
	svTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	if err != nil {
		return err
	}
	if err := svTr.Sender().ReplaceTrack(svTrack); err != nil {
		return err
	}
	viewer.screenVideoTracks[sourceID] = svTrack
	go s.relayKeyframeRequests(svTr.Sender(), sourceID, true)

	// Screen audio
	saTrack, err := webrtc.NewTrackLocalStaticRTP(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: 48000, Channels: 2},
		"screen-audio-"+sourceID.String(),
		"screen-"+sourceID.String(),
	)
	if err != nil {
		return err
	}
	saTr, err := pc.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio, webrtc.RTPTransceiverInit{
		Direction: webrtc.RTPTransceiverDirectionSendonly,
	})
	if err != nil {
		return err
	}
	if err := saTr.Sender().ReplaceTrack(saTrack); err != nil {
		return err
	}
	viewer.screenAudioTracks[sourceID] = saTrack

	return nil
}

type mediaSource string

const (
	microphone  mediaSource = "microphone"
	cameraVideo mediaSource = "camera"
	screenVideo mediaSource = "screen-video"
	screenAudio mediaSource = "screen-audio"
)

// Keep reading preallocated tracks during mute, denial or a pause. A later
// replaceTrack can reuse the same receiver without another OnTrack callback.
func (s *VoiceSession) forwardTrack(p *participant, remote *webrtc.TrackRemote, source mediaSource) {
	size := 1500
	if source == cameraVideo || source == screenVideo {
		size = 4096
		requestKeyframe(p.PC, remote)
	}
	buf := make([]byte, size)
	for {
		n, _, err := remote.Read(buf)
		if err != nil {
			log.Printf("voice: %s track ended for user %s: %v", source, p.UserID, err)
			return
		}
		if !s.forwardPacket(p, source, buf[:n]) {
			return
		}
	}
}

// Authorize each packet while holding the same lock as stop, deafen and
// takeover. Return false only when this receiver no longer belongs to a call.
func (s *VoiceSession) forwardPacket(p *participant, source mediaSource, packet []byte) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.participants[p.UserID] != p {
		return false
	}
	switch source {
	case microphone:
		if p.micMuted() {
			return true
		}
	case screenVideo, screenAudio:
		if !s.ownsScreen(p) || (source == screenAudio && !p.ScreenAudio) {
			return true
		}
	}
	for id, other := range s.participants {
		if id == p.UserID {
			continue
		}
		var track *webrtc.TrackLocalStaticRTP
		switch source {
		case microphone:
			if other.Deafened {
				continue
			}
			track = other.outputTracks[p.UserID]
		case cameraVideo:
			track = other.cameraVideoTracks[p.UserID]
		case screenVideo:
			track = other.screenVideoTracks[p.UserID]
		case screenAudio:
			track = other.screenAudioTracks[p.UserID]
		}
		if track != nil {
			if _, err := track.Write(packet); err != nil {
				log.Printf("voice: write %s track error: %v", source, err)
			}
		}
	}
	return true
}

// HandleAnswer sets the remote SDP answer on a participant's PeerConnection.
// If a renegotiation was deferred while this answer was pending, it retries.
// offerID names the offer being answered. An answer to anything but the offer
// that is waiting is dropped: it is a repeat, or it is for an offer that has
// since been replaced. Only legacy pages omit both call and offer IDs.
func (s *VoiceSession) HandleAnswer(userID uuid.UUID, callID string, offerID uint64, sdpRaw json.RawMessage) error {
	p := s.participantForCall(userID, callID)
	if p == nil {
		return nil
	}

	var answer webrtc.SessionDescription
	if err := json.Unmarshal(sdpRaw, &answer); err != nil {
		log.Printf("voice: HandleAnswer unmarshal error for %s: %v", userID, err)
		return err
	}
	log.Printf("voice: HandleAnswer for %s, offer=%d, SDP type=%s, len=%d", userID, offerID, answer.Type, len(answer.SDP))

	p.offerMu.Lock()
	if p.pendingOfferID == 0 || (offerID != p.pendingOfferID && !(callID == "" && offerID == 0)) {
		pending := p.pendingOfferID
		p.offerMu.Unlock()
		log.Printf("voice: ignoring answer from %s to offer %d (waiting for %d)", userID, offerID, pending)
		return nil
	}
	if err := p.PC.SetRemoteDescription(answer); err != nil {
		p.offerMu.Unlock()
		return err
	}
	p.pendingOfferID = 0
	p.pendingMessage = nil
	p.offerMu.Unlock()

	// If renegotiation was deferred, retry now that signaling is stable.
	if p.needsRenegotiation.CompareAndSwap(true, false) {
		go s.renegotiate(userID, p, uuid.Nil)
	}
	return nil
}

// HandleICE adds an ICE candidate to a participant's PeerConnection.
func (s *VoiceSession) HandleICE(userID uuid.UUID, callID string, candidateRaw json.RawMessage) error {
	p := s.participantForCall(userID, callID)
	if p == nil {
		return nil
	}

	var candidate webrtc.ICECandidateInit
	if err := json.Unmarshal(candidateRaw, &candidate); err != nil {
		return err
	}
	return p.PC.AddICECandidate(candidate)
}

// Wait for a short reconnect window after ICE detects a media outage. Keep
// watching only while the peer is disconnected. Pion handles terminal failure.
const disconnectGrace = 2 * time.Second

func (s *VoiceSession) watchDisconnected(p *participant, stillDisconnected func() bool) {
	for {
		time.Sleep(disconnectGrace)
		if !stillDisconnected() {
			return
		}
		// Never call into the hub under a session lock.
		if !s.callConnected(p.UserID, p.CallID) {
			s.removeLostPeer(p, stillDisconnected)
			return
		}
	}
}

func (s *VoiceSession) removeLostPeer(p *participant, stillDisconnected func() bool) {
	// A replacement call may already occupy this user's slot, or the media
	// connection may have recovered while we were checking its socket.
	removed := s.removeWhere(p.UserID, func(current *participant) bool {
		return current == p && (stillDisconnected == nil || stillDisconnected())
	}, EndReasonConnectionLost)
	if removed && s.onRemove != nil {
		s.onRemove(p.UserID)
	}
}

// RemoveParticipant removes a user from the voice session, whichever tab or
// device their call is on, without telling that browser.
func (s *VoiceSession) RemoveParticipant(userID uuid.UUID) {
	s.removeWhere(userID, nil, "")
}

// RemoveCall removes the user only if they are here under callID: a browser
// leaving its own call. A "leave" from another tab or device of the same
// person is for a call that tab no longer has, and must not end this one.
// Reports whether anyone was removed.
func (s *VoiceSession) RemoveCall(userID uuid.UUID, callID string) bool {
	return s.removeWhere(userID, func(p *participant) bool { return p.CallID == callID }, "")
}

// ReplaceCall makes room for the user joining a call as newCallID: a call
// they have here under any other ID is ended and its browser is told. A
// participant that already has newCallID is removed quietly, because that is
// the same tab joining again and it must not be told its new call is over.
// Reports whether anyone was removed.
func (s *VoiceSession) ReplaceCall(userID uuid.UUID, newCallID string) bool {
	if s.removeWhere(userID, func(p *participant) bool { return p.CallID != newCallID }, EndReasonReplaced) {
		return true
	}
	return s.removeWhere(userID, nil, "")
}

// Drop a deleted channel in one step. No participants remain to renegotiate
// with, and no more RTP may be forwarded between the peers.
func (s *VoiceSession) revokeAll() {
	s.mu.Lock()
	removed := s.participants
	s.participants = make(map[uuid.UUID]*participant)
	s.screenSharerID = nil
	s.mu.Unlock()
	for _, p := range removed {
		s.notifyCallChanged(p.UserID)
		s.notifyCallEnded(p, EndReasonRevoked)
		p.PC.Close()
	}
}

// removeWhere removes the user's participant if match accepts it (nil accepts
// any). With a reason, the browser holding that call is told it has ended.
func (s *VoiceSession) removeWhere(userID uuid.UUID, match func(*participant) bool, reason string) bool {
	s.mu.Lock()

	p, ok := s.participants[userID]
	if !ok || (match != nil && !match(p)) {
		s.mu.Unlock()
		return false
	}
	log.Printf("voice: removing %s (%s), reason=%q", userID, p.Username, reason)
	s.removeParticipantLocked(p)

	// Collect remaining participants for renegotiation
	remaining := make(map[uuid.UUID]*participant, len(s.participants))
	for id, other := range s.participants {
		remaining[id] = other
	}
	s.mu.Unlock()

	s.notifyCallChanged(userID)
	if reason != "" {
		s.notifyCallEnded(p, reason)
	}

	// Publish the leave without waiting for the remaining peers to gather ICE.
	for id, other := range remaining {
		go s.renegotiate(id, other, uuid.Nil)
	}
	return true
}

// removeParticipantLocked closes a participant's PC and cleans up. Caller holds s.mu.
func (s *VoiceSession) removeParticipantLocked(p *participant) {
	// If this participant was the screen sharer, clear it
	if s.screenSharerID != nil && *s.screenSharerID == p.UserID {
		s.screenSharerID = nil
	}
	log.Printf("voice: removeParticipantLocked closing PC for %s (%s), PC state=%s", p.UserID, p.Username, p.PC.ConnectionState())
	p.PC.Close()
	// Remove all output tracks that other participants have for this user
	for _, other := range s.participants {
		removeAndCleanTrack(other, other.outputTracks, p.UserID)
		removeAndCleanTrack(other, other.cameraVideoTracks, p.UserID)
		removeAndCleanTrack(other, other.screenVideoTracks, p.UserID)
		removeAndCleanTrack(other, other.screenAudioTracks, p.UserID)
	}
	delete(s.participants, p.UserID)
}

// removeAndCleanTrack removes a track for sourceID from the viewer's track map
// and removes the corresponding RTP sender from the viewer's PeerConnection.
func removeAndCleanTrack(viewer *participant, tracks map[uuid.UUID]*webrtc.TrackLocalStaticRTP, sourceID uuid.UUID) {
	if track, has := tracks[sourceID]; has {
		for _, sender := range viewer.PC.GetSenders() {
			if sender.Track() == track {
				viewer.PC.RemoveTrack(sender)
				break
			}
		}
		delete(tracks, sourceID)
	}
}

// renegotiate creates a new offer and sends it to the participant.
// Before creating the offer it adds output tracks for every participant this
// PC does not carry yet. newUserID names the user whose join triggered the
// call (uuid.Nil for a removal or a deferred retry) and is only logged: a
// deferred renegotiation can stand for several joins, so the set of tracks to
// add is always worked out from the session's current participants.
// Must NOT be called while holding s.mu — ICE gathering needs the lock free.
// Uses per-participant mutex to prevent concurrent renegotiation race conditions.
func (s *VoiceSession) renegotiate(userID uuid.UUID, p *participant, newUserID uuid.UUID) {
	p.renego.Lock()
	defer p.renego.Unlock()

	// Arm the retry before checking either state. An answer or the ICE
	// connected callback may arrive between that check and returning.
	p.needsRenegotiation.Store(true)
	if p.PC.SignalingState() != webrtc.SignalingStateStable {
		log.Printf("voice: deferring renegotiate for %s, signaling state=%s", userID, p.PC.SignalingState())
		return
	}

	// Defer if ICE hasn't finished connecting yet — a new offer would restart ICE
	// and kill the in-progress connection attempt.
	pcState := p.PC.ConnectionState()
	if pcState != webrtc.PeerConnectionStateConnected {
		log.Printf("voice: deferring renegotiate for %s, PC state=%s (waiting for connected)", userID, pcState)
		return
	}

	p.needsRenegotiation.Store(false)
	log.Printf("voice: renegotiate START for %s, PC state=%s, signaling=%s, newUser=%s", userID, p.PC.ConnectionState(), p.PC.SignalingState(), newUserID)

	// Add output tracks on this participant's PC for everyone it is missing
	// (we couldn't do this during AddParticipant because the PC wasn't in stable state).
	s.mu.Lock()
	if s.participants[userID] != p {
		// Removed (or replaced by a rejoin) while this call was waiting.
		s.mu.Unlock()
		return
	}
	for otherID := range s.participants {
		if otherID == userID {
			continue
		}
		if _, already := p.outputTracks[otherID]; already {
			continue
		}
		if err := s.addOutputTracksForUser(p, otherID); err != nil {
			s.mu.Unlock()
			log.Printf("voice: renegotiate add tracks error for %s: %v", userID, err)
			return
		}
		log.Printf("voice: renegotiate added output tracks for %s on %s's PC", otherID, userID)
	}
	s.mu.Unlock()

	log.Printf("voice: renegotiate creating offer for %s, PC state=%s, senders=%d, receivers=%d",
		userID, p.PC.ConnectionState(), len(p.PC.GetSenders()), len(p.PC.GetReceivers()))

	// Log current vs new transceiver count
	transceivers := p.PC.GetTransceivers()
	log.Printf("voice: renegotiate %s has %d transceivers before offer", userID, len(transceivers))
	for i, t := range transceivers {
		log.Printf("voice:   transceiver[%d] mid=%s dir=%s kind=%s", i, t.Mid(), t.Direction(), t.Kind())
	}

	offer, err := p.PC.CreateOffer(nil)
	if err != nil {
		log.Printf("voice: renegotiate CreateOffer error for %s: %v", userID, err)
		return
	}
	log.Printf("voice: renegotiate CreateOffer OK for %s, SDP len=%d, PC state=%s", userID, len(offer.SDP), p.PC.ConnectionState())

	if err := p.PC.SetLocalDescription(offer); err != nil {
		log.Printf("voice: renegotiate SetLocalDescription error for %s: %v", userID, err)
		return
	}
	log.Printf("voice: renegotiate SetLocalDescription OK for %s, PC state=%s", userID, p.PC.ConnectionState())

	// Wait for ICE gathering (outside any lock)
	gatherComplete := webrtc.GatheringCompletePromise(p.PC)
	select {
	case <-gatherComplete:
	case <-time.After(3 * time.Second):
	}

	sdp, err := json.Marshal(p.PC.LocalDescription())
	if err != nil {
		log.Printf("voice: renegotiate marshal error for %s: %v", userID, err)
		return
	}

	data, _, err := s.prepareOffer(p, sdp, nil)
	if err != nil {
		return
	}
	s.sendToCall(userID, p.CallID, data)
}

// SetMuted sets the muted state for a participant.
// Like every change a browser asks for, it applies only to the call that
// browser holds (callID), and reports whether it did.
func (s *VoiceSession) SetMuted(userID uuid.UUID, callID string, muted bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.participants[userID]
	if !ok || p.CallID != callID {
		return false
	}
	p.Muted = muted
	if muted {
		p.Speaking = false
	}
	return true
}

func (s *VoiceSession) SetSpeaking(userID uuid.UUID, callID string, speaking bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.participants[userID]
	if p == nil || p.CallID != callID || (speaking && p.micMuted()) {
		return false
	}
	p.Speaking = speaking
	return true
}

// SetDeafened sets the deafened state for a participant.
func (s *VoiceSession) SetDeafened(userID uuid.UUID, callID string, deafened bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.participants[userID]
	if !ok || p.CallID != callID {
		return false
	}
	p.Deafened = deafened
	if deafened {
		p.Speaking = false
	}
	return true
}

// Deafen mutes both sides of voice chat without changing the manual mute or
// affecting sound from a shared screen. The caller holds the session lock.
func (p *participant) micMuted() bool {
	return p.Muted || p.Deafened
}

// Participants returns the current participant states.
func (s *VoiceSession) Participants() []ParticipantState {
	s.mu.RLock()
	defer s.mu.RUnlock()

	states := make([]ParticipantState, 0, len(s.participants))
	for _, p := range s.participants {
		states = append(states, ParticipantState{
			UserID:        p.UserID,
			Username:      p.Username,
			AvatarPath:    p.AvatarPath,
			Muted:         p.micMuted(),
			Deafened:      p.Deafened,
			Speaking:      p.Speaking,
			ScreenSharing: p.ScreenSharing,
			ScreenAudio:   p.ScreenAudio,
			CameraOn:      p.CameraOn,
		})
	}
	// Keep rows in place as users mute, share or switch cameras.
	sort.Slice(states, func(i, j int) bool {
		if states[i].Username == states[j].Username {
			return states[i].UserID.String() < states[j].UserID.String()
		}
		return states[i].Username < states[j].Username
	})
	return states
}

// IsEmpty returns true if the session has no participants.
func (s *VoiceSession) IsEmpty() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.participants) == 0
}

// ScreenSharerID returns the user ID of the current screen sharer, or nil.
func (s *VoiceSession) ScreenSharerID() *uuid.UUID {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.screenSharerID
}

// StartScreenShare marks a user as screen sharing. Transceivers are pre-allocated,
// so no renegotiation is needed — the client just calls replaceTrack.
// Returns true if successful, false if someone else is already sharing.
func (s *VoiceSession) StartScreenShare(userID uuid.UUID, callID string, hasAudio bool) bool {
	s.mu.Lock()
	p := s.participants[userID]
	if p == nil || p.CallID != callID || (s.screenSharerID != nil && *s.screenSharerID != userID) {
		s.mu.Unlock()
		return false
	}
	id := userID
	s.screenSharerID = &id
	p.ScreenSharing = true
	p.ScreenAudio = hasAudio
	s.mu.Unlock()

	// replaceTrack can deliver the first keyframe before permission is granted.
	// Ask for another one on start and when resuming an existing transceiver.
	if tr := p.screenVideoRecvTransceiver; tr != nil {
		if receiver := tr.Receiver(); receiver != nil {
			if track := receiver.Track(); track != nil {
				requestKeyframe(p.PC, track)
			}
		}
	}
	return true
}

// Caller holds the session lock and verifies p is the current participant.
func (s *VoiceSession) ownsScreen(p *participant) bool {
	return p.ScreenSharing && s.screenSharerID != nil && *s.screenSharerID == p.UserID
}

func (s *VoiceSession) SetScreenAudio(userID uuid.UUID, callID string, hasAudio bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.participants[userID]
	if p == nil || p.CallID != callID || !s.ownsScreen(p) {
		return false
	}
	p.ScreenAudio = hasAudio
	return true
}

// StopScreenShare stops screen sharing for a user. No renegotiation needed.
// Reports whether a share was stopped.
func (s *VoiceSession) StopScreenShare(userID uuid.UUID, callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.participants[userID]
	if p == nil || p.CallID != callID || !s.ownsScreen(p) {
		return false
	}
	p.ScreenSharing = false
	p.ScreenAudio = false
	s.screenSharerID = nil
	return true
}

// StartCamera marks a user as camera-on. Transceivers are pre-allocated,
// so no renegotiation is needed — the client just calls replaceTrack.
func (s *VoiceSession) StartCamera(userID uuid.UUID, callID string) bool {
	s.mu.Lock()
	p, ok := s.participants[userID]
	if !ok || p.CallID != callID {
		s.mu.Unlock()
		return false
	}
	p.CameraOn = true
	// Send PLI for keyframe when camera resumes
	if p.cameraRecvTransceiver != nil {
		if recv := p.cameraRecvTransceiver.Receiver(); recv != nil {
			if track := recv.Track(); track != nil {
				requestKeyframe(p.PC, track)
			}
		}
	}
	s.mu.Unlock()
	return true
}

// StopCamera stops camera for a user. No renegotiation needed.
func (s *VoiceSession) StopCamera(userID uuid.UUID, callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.participants[userID]
	if !ok || p.CallID != callID {
		return false
	}
	p.CameraOn = false
	return true
}

// requestKeyframe sends an RTCP PLI to the sender so the encoder generates a keyframe.
func requestKeyframe(pc *webrtc.PeerConnection, remote *webrtc.TrackRemote) {
	if err := pc.WriteRTCP([]rtcp.Packet{
		&rtcp.PictureLossIndication{MediaSSRC: uint32(remote.SSRC())},
	}); err != nil {
		log.Printf("voice: PLI send error: %v", err)
	}
}

// keyframeRequestGap is the least time between two keyframe requests sent to
// one participant for one video stream. Several viewers asking at once, or one
// viewer asking again and again, cost the sender a single keyframe.
const keyframeRequestGap = 500 * time.Millisecond

// relayKeyframeRequests reads the RTCP a viewer sends back about one of its
// output video tracks and passes requests for a keyframe on to the participant
// the video comes from. Without this, someone who joins while a camera or a
// screen share is already running never receives a frame they can start
// decoding from, and someone who loses packets stays frozen: the only
// keyframe was the one requested when the stream started.
// Returns when the sender is stopped (track removed or PeerConnection closed).
func (s *VoiceSession) relayKeyframeRequests(sender *webrtc.RTPSender, sourceID uuid.UUID, screen bool) {
	for {
		packets, _, err := sender.ReadRTCP()
		if err != nil {
			return
		}
		for _, packet := range packets {
			switch packet.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				s.requestKeyframeFrom(sourceID, screen)
			}
		}
	}
}

// requestKeyframeFrom asks a participant's browser for a new keyframe on its
// camera or screen video, at most once per keyframeRequestGap.
func (s *VoiceSession) requestKeyframeFrom(sourceID uuid.UUID, screen bool) {
	s.mu.RLock()
	src, ok := s.participants[sourceID]
	var transceiver *webrtc.RTPTransceiver
	if ok {
		transceiver = src.cameraRecvTransceiver
		if screen {
			transceiver = src.screenVideoRecvTransceiver
		}
	}
	s.mu.RUnlock()
	if transceiver == nil {
		return
	}
	receiver := transceiver.Receiver()
	if receiver == nil {
		return
	}
	track := receiver.Track()
	if track == nil {
		return // nothing has been received on this stream yet
	}
	last := &src.lastCameraKeyframeRequest
	if screen {
		last = &src.lastScreenKeyframeRequest
	}
	now := time.Now().UnixNano()
	previous := last.Load()
	if now-previous < int64(keyframeRequestGap) || !last.CompareAndSwap(previous, now) {
		return
	}
	requestKeyframe(src.PC, track)
}
