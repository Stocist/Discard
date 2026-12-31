package voice

import (
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
)

// Manager manages all active voice sessions across channels.
type Manager struct {
	// Serialize joins by the same user without holding mu during ICE gathering.
	joining       map[uuid.UUID]*pendingJoin
	mu            sync.RWMutex
	broadcastMu   sync.Mutex
	sessions      map[uuid.UUID]*VoiceSession
	onEvent       func(data []byte) // broadcasts to all WS clients
	sendToCall    SendToCallFunc
	callConnected func(uuid.UUID, string) bool
	callChanged   func(uuid.UUID)
	stopSweep     chan struct{}
	stopOnce      sync.Once
}

type pendingJoin struct {
	channel uuid.UUID
	done    chan struct{}
	revoked bool // guarded by Manager.mu
}

var errAccessRevoked = errors.New("voice channel access revoked")

// NewManager creates a voice manager.
// onEvent is called to broadcast voice state updates to all connected clients.
// sendToCall sends data to the one WebSocket connection that holds a call.
func NewManager(onEvent func([]byte), sendToCall SendToCallFunc) *Manager {
	return &Manager{
		sessions:   make(map[uuid.UUID]*VoiceSession),
		joining:    make(map[uuid.UUID]*pendingJoin),
		onEvent:    onEvent,
		sendToCall: sendToCall,
		stopSweep:  make(chan struct{}),
	}
}

// SetCallConnected supplies a socket ownership check for new sessions.
// Install it before accepting calls. A lost socket alone never ends a call.
func (m *Manager) SetCallConnected(fn func(uuid.UUID, string) bool) {
	m.mu.Lock()
	m.callConnected = fn
	m.mu.Unlock()
}

// SetCallChanged installs the account session notifier for new voice rooms.
// It is called after adding or removing a participant, outside voice locks.
func (m *Manager) SetCallChanged(fn func(uuid.UUID)) {
	m.mu.Lock()
	m.callChanged = fn
	m.mu.Unlock()
}

// StartSweeper runs a periodic goroutine that evicts participants whose
// PeerConnection is in failed/closed/disconnected state.
func (m *Manager) StartSweeper() {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.sweepStale()
			case <-m.stopSweep:
				return
			}
		}
	}()
}

// StopSweeper stops the periodic stale session sweeper.
func (m *Manager) StopSweeper() {
	m.stopOnce.Do(func() {
		close(m.stopSweep)
	})
}

// A tab may close before its first answer. Such a PC never enters ICE
// checking and will otherwise stay in the participant list indefinitely.
func staleParticipant(p *participant) bool {
	switch p.PC.ConnectionState() {
	case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
		return true
	case webrtc.PeerConnectionStateNew:
		return time.Since(p.joinedAt) > 2*time.Minute
	default:
		return false
	}
}

func (m *Manager) sweepStale() {
	m.mu.RLock()
	sessions := make(map[uuid.UUID]*VoiceSession, len(m.sessions))
	for id, s := range m.sessions {
		sessions[id] = s
	}
	m.mu.RUnlock()

	for channelID, session := range sessions {
		session.mu.RLock()
		var stale []*participant
		for _, p := range session.participants {
			if staleParticipant(p) {
				stale = append(stale, p)
			}
		}
		session.mu.RUnlock()

		for _, p := range stale {
			if session.removeWhere(p.UserID, func(current *participant) bool { return current == p && staleParticipant(current) }, EndReasonConnectionLost) {
				m.broadcastVoiceState(channelID)
			}
		}

		m.removeSessionIfEmpty(channelID, session)
	}
}

// removeSessionIfEmpty drops a channel's session once nobody is left in it.
// It only ever removes the session it was handed: callers hold a reference
// they looked up earlier (or, for a PeerConnection's "closed" callback, the
// session that connection belonged to), and by now the channel may already
// have a newer session that must be left alone.
func (m *Manager) removeSessionIfEmpty(channelID uuid.UUID, session *VoiceSession) {
	if !session.IsEmpty() {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// An incoming participant may already have a reference to this session.
	for _, join := range m.joining {
		if join.channel == channelID {
			return
		}
	}
	if m.sessions[channelID] == session && session.IsEmpty() {
		delete(m.sessions, channelID)
	}
}

// Join adds a user to a voice channel, creating the session if needed.
// callID names the browser tab that is joining. Returns the voice_offer event
// to send to that browser.
//
// A person is in one call at a time. Any call they already have, in this
// channel or another, on this tab or another device, is ended first, and the
// browser that held it is told so it can drop its side.
func (m *Manager) Join(channelID, userID uuid.UUID, callID, username, avatarPath string) ([]byte, error) {
	offer, _, err := m.join(channelID, userID, callID, username, avatarPath, "", "", nil)
	return offer, err
}

// JoinSession starts a call only if the account is idle (empty replaceRef)
// or the caller confirms the exact live call that will be replaced.
func (m *Manager) JoinSession(channelID, userID uuid.UUID, callID, username, avatarPath, sessionID, device, replaceRef string) ([]byte, bool, error) {
	return m.join(channelID, userID, callID, username, avatarPath, sessionID, device, &replaceRef)
}

func (m *Manager) join(channelID, userID uuid.UUID, callID, username, avatarPath, sessionID, device string, replaceRef *string) ([]byte, bool, error) {
	log.Printf("voice: Manager.Join called for %s (%s) in channel %s", userID, username, channelID)
	m.mu.Lock()
	for m.joining[userID] != nil {
		done := m.joining[userID].done
		m.mu.Unlock()
		<-done
		m.mu.Lock()
	}
	join := &pendingJoin{channel: channelID, done: make(chan struct{})}
	m.joining[userID] = join
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.joining, userID)
		close(join.done)
		m.mu.Unlock()
		if session, ok := m.session(channelID); ok {
			m.removeSessionIfEmpty(channelID, session)
		}
	}()

	// Serialize the ownership comparison with other joins, including joins
	// in a different channel. A stale request may never displace a newer call.
	if replaceRef == nil {
		m.replaceCalls(userID, callID)
	} else if *replaceRef != "" {
		if !m.endSessionCall(userID, *replaceRef, EndReasonReplaced) {
			return nil, true, nil
		}
	} else if _, p := m.currentParticipant(userID); p != nil {
		return nil, true, nil
	}

	m.mu.Lock()
	if join.revoked {
		m.mu.Unlock()
		return nil, false, errAccessRevoked
	}
	session, ok := m.sessions[channelID]
	if !ok {
		session = NewVoiceSession(channelID, m.sendToCall, m.onEvent, func(removedUserID uuid.UUID) {
			m.broadcastVoiceState(channelID)
			m.removeSessionIfEmpty(channelID, session)
		})
		session.callConnected = m.callConnected
		session.callChanged = m.callChanged
		m.sessions[channelID] = session
	}
	m.mu.Unlock()

	result, err := session.addParticipant(userID, callID, username, avatarPath, sessionID, device)
	if err != nil {
		return nil, false, err
	}

	// Revocation may have raced participant setup and ICE gathering.
	m.mu.RLock()
	revoked := join.revoked
	m.mu.RUnlock()
	if revoked {
		session.removeWhere(userID, nil, EndReasonRevoked)
		m.broadcastVoiceState(channelID)
		return nil, false, errAccessRevoked
	}
	session.notifyCallChanged(userID)
	m.broadcastVoiceState(channelID)
	return result.Message, false, nil
}

// replaceCalls removes the previous session before a fresh join.
func (m *Manager) replaceCalls(userID uuid.UUID, newCallID string) {
	m.mu.RLock()
	sessions := make(map[uuid.UUID]*VoiceSession, len(m.sessions))
	for id, s := range m.sessions {
		sessions[id] = s
	}
	m.mu.RUnlock()

	for channelID, session := range sessions {
		if !session.ReplaceCall(userID, newCallID) {
			continue
		}
		m.broadcastVoiceState(channelID)
		m.removeSessionIfEmpty(channelID, session)
	}
}

// currentParticipant uses the media session, which survives signalling
// reconnects. Only the immutable identity fields may be read after unlocking.
func (m *Manager) currentParticipant(userID uuid.UUID) (*VoiceSession, *participant) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, session := range m.sessions {
		session.mu.RLock()
		p := session.participants[userID]
		session.mu.RUnlock()
		if p != nil {
			return session, p
		}
	}
	return nil, nil
}

func (m *Manager) EndSessionCall(userID uuid.UUID, ref string) bool {
	return m.endSessionCall(userID, ref, EndReasonEndedRemotely)
}

func (m *Manager) endSessionCall(userID uuid.UUID, ref, reason string) bool {
	if ref == "" {
		return false
	}
	session, _ := m.currentParticipant(userID)
	// Compare under the same lock as removal. A leave or remote end can
	// otherwise race an approved takeover after the lookup above.
	if session == nil || !session.removeWhere(userID, func(p *participant) bool { return p.ref == ref }, reason) {
		return false
	}
	m.broadcastVoiceState(session.ChannelID)
	m.removeSessionIfEmpty(session.ChannelID, session)
	return true
}

// session returns the channel's session, if it has one.
func (m *Manager) session(channelID uuid.UUID) (*VoiceSession, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	session, ok := m.sessions[channelID]
	return session, ok
}

// InCall reports whether the user is in the channel's call under callID.
func (m *Manager) InCall(channelID, userID uuid.UUID, callID string) bool {
	session, ok := m.session(channelID)
	return ok && session.InCall(userID, callID)
}

// RevokeChannel ends calls after membership loss or, for uuid.Nil, deletion
// of the entire channel. A removed participant cannot depend on receiving a
// channel update to stop their own media.
func (m *Manager) RevokeChannel(channelID, userID uuid.UUID) {
	m.mu.Lock()
	for id, join := range m.joining {
		if join.channel == channelID && (userID == uuid.Nil || id == userID) {
			join.revoked = true
		}
	}
	session := m.sessions[channelID]
	m.mu.Unlock()
	if session == nil {
		return
	}
	if userID == uuid.Nil {
		session.revokeAll()
	} else if !session.removeWhere(userID, nil, EndReasonRevoked) {
		return
	}
	m.broadcastVoiceState(channelID)
	m.removeSessionIfEmpty(channelID, session)
}

// Resume is called when the browser holding a call reconnects its WebSocket.
// It reports whether the call still exists, see VoiceSession.Resume.
func (m *Manager) Resume(channelID, userID uuid.UUID, callID string) bool {
	session, ok := m.session(channelID)
	return ok && session.Resume(userID, callID)
}

// Leave removes a user from a voice channel, if callID is the call they are
// in. Another tab or device of the same person cannot end it.
func (m *Manager) Leave(channelID, userID uuid.UUID, callID string) {
	session, ok := m.session(channelID)
	if !ok {
		return
	}

	if !session.RemoveCall(userID, callID) {
		return
	}
	m.broadcastVoiceState(channelID)

	// Clean up empty sessions
	m.removeSessionIfEmpty(channelID, session)
}

// HandleAnswer passes an SDP answer to the correct session.
func (m *Manager) HandleAnswer(channelID, userID uuid.UUID, callID string, offerID uint64, sdp json.RawMessage) error {
	session, ok := m.session(channelID)
	if !ok {
		return nil
	}
	return session.HandleAnswer(userID, callID, offerID, sdp)
}

// HandleICE passes an ICE candidate to the correct session.
func (m *Manager) HandleICE(channelID, userID uuid.UUID, callID string, candidate json.RawMessage) error {
	session, ok := m.session(channelID)
	if !ok {
		return nil
	}
	return session.HandleICE(userID, callID, candidate)
}

// SetMuted sets the muted state for a user in a channel.
func (m *Manager) SetMuted(channelID, userID uuid.UUID, callID string, muted bool) {
	session, ok := m.session(channelID)
	if !ok {
		return
	}
	if session.SetMuted(userID, callID, muted) {
		// Other devices need the manual preference for a handoff, even if
		// deafen keeps the publicly visible microphone state unchanged.
		session.notifyCallChanged(userID)
		m.broadcastVoiceState(channelID)
	}
}

// SetSpeaking stores the last speaking transition for late or reconnecting
// listeners. The WebSocket handler sends the lightweight transition itself.
func (m *Manager) SetSpeaking(channelID, userID uuid.UUID, callID string, speaking bool) bool {
	// Finish any earlier roster delivery before sending a new transition.
	m.broadcastMu.Lock()
	defer m.broadcastMu.Unlock()
	session, ok := m.session(channelID)
	return ok && session.SetSpeaking(userID, callID, speaking)
}

// SetDeafened sets the deafened state for a user in a channel.
func (m *Manager) SetDeafened(channelID, userID uuid.UUID, callID string, deafened bool) {
	session, ok := m.session(channelID)
	if !ok {
		return
	}
	if session.SetDeafened(userID, callID, deafened) {
		session.notifyCallChanged(userID)
		m.broadcastVoiceState(channelID)
	}
}

// DisconnectUser force-removes a user. A socket disconnect alone must not do this.
func (m *Manager) DisconnectUser(userID uuid.UUID) {
	log.Printf("voice: DisconnectUser called for %s", userID)
	m.mu.RLock()
	sessions := make(map[uuid.UUID]*VoiceSession, len(m.sessions))
	for id, s := range m.sessions {
		sessions[id] = s
	}
	m.mu.RUnlock()

	for channelID, session := range sessions {
		session.RemoveParticipant(userID)
		m.broadcastVoiceState(channelID)
		m.removeSessionIfEmpty(channelID, session)
	}
}

// GetAllVoiceStates returns the current voice state for all active channels.
func (m *Manager) GetAllVoiceStates() map[uuid.UUID][]ParticipantState {
	m.mu.RLock()
	defer m.mu.RUnlock()

	states := make(map[uuid.UUID][]ParticipantState, len(m.sessions))
	for channelID, session := range m.sessions {
		participants := session.Participants()
		if len(participants) > 0 {
			states[channelID] = participants
		}
	}
	return states
}

// StartScreenShare starts screen sharing for a user in a channel.
// Returns true if successful, false if someone else is already sharing.
func (m *Manager) StartScreenShare(channelID, userID uuid.UUID, callID string, hasAudio bool) bool {
	session, ok := m.session(channelID)
	if !ok {
		return false
	}
	if session.StartScreenShare(userID, callID, hasAudio) {
		m.broadcastVoiceState(channelID)
		return true
	}
	return false
}

// SetScreenAudio changes sharing sound without stopping video or the microphone.
func (m *Manager) SetScreenAudio(channelID, userID uuid.UUID, callID string, hasAudio bool) bool {
	session, ok := m.session(channelID)
	if !ok || !session.SetScreenAudio(userID, callID, hasAudio) {
		return false
	}
	m.broadcastVoiceState(channelID)
	return true
}

// StopScreenShare stops screen sharing for a user in a channel.
// Reports whether a share was stopped.
func (m *Manager) StopScreenShare(channelID, userID uuid.UUID, callID string) bool {
	session, ok := m.session(channelID)
	if !ok {
		return false
	}
	if !session.StopScreenShare(userID, callID) {
		return false
	}
	m.broadcastVoiceState(channelID)
	return true
}

// StartCamera starts camera for a user in a channel.
func (m *Manager) StartCamera(channelID, userID uuid.UUID, callID string) {
	session, ok := m.session(channelID)
	if !ok {
		return
	}
	if session.StartCamera(userID, callID) {
		m.broadcastVoiceState(channelID)
	}
}

// StopCamera stops camera for a user in a channel.
func (m *Manager) StopCamera(channelID, userID uuid.UUID, callID string) {
	session, ok := m.session(channelID)
	if !ok {
		return
	}
	if session.StopCamera(userID, callID) {
		m.broadcastVoiceState(channelID)
	}
}

// broadcastVoiceState sends the current voice state for a channel to all clients.
func (m *Manager) broadcastVoiceState(channelID uuid.UUID) {
	// A join, leave or peer callback can run concurrently. Keep snapshot and
	// delivery ordered so an older roster never arrives after a newer one.
	m.broadcastMu.Lock()
	defer m.broadcastMu.Unlock()
	session, ok := m.session(channelID)

	var participants []ParticipantState
	if ok {
		participants = session.Participants()
	}
	if participants == nil {
		participants = []ParticipantState{}
	}

	data, err := json.Marshal(map[string]interface{}{
		"type":         "voice_state",
		"channel_id":   channelID.String(),
		"participants": participants,
	})
	if err != nil {
		log.Printf("voice: broadcast state marshal error: %v", err)
		return
	}
	m.onEvent(data)
}
