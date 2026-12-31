package voice

import (
	"encoding/json"

	"github.com/google/uuid"

	ws "github.com/Stocist/discard/internal/websocket"
)

// Adapter wraps Manager to satisfy the ws.VoiceHandler interface.
type Adapter struct {
	mgr *Manager
}

// NewAdapter creates an Adapter that bridges voice.Manager to ws.VoiceHandler.
func NewAdapter(mgr *Manager) *Adapter {
	return &Adapter{mgr: mgr}
}

func (a *Adapter) Join(channelID, userID uuid.UUID, callID, username, avatarPath string) ([]byte, error) {
	return a.mgr.Join(channelID, userID, callID, username, avatarPath)
}

func (a *Adapter) CurrentCall(userID uuid.UUID) (ws.ActiveCall, bool) {
	session, p := a.mgr.currentParticipant(userID)
	if p == nil {
		return ws.ActiveCall{}, false
	}
	// Unlike the identifiers, the user's manual preference can change
	// between finding the call and publishing this account-only snapshot.
	session.mu.RLock()
	defer session.mu.RUnlock()
	if session.participants[userID] != p {
		return ws.ActiveCall{}, false
	}
	return ws.ActiveCall{
		ManualMute: p.Muted,
		Deafened:   p.Deafened,
		ChannelID:  session.ChannelID,
		SessionID:  p.sessionID,
		Device:     p.device,
		Ref:        p.ref,
		CallID:     p.CallID,
	}, true
}

func (a *Adapter) JoinSession(channelID, userID uuid.UUID, callID, username, avatarPath, sessionID, device, replaceRef string) ([]byte, bool, error) {
	return a.mgr.JoinSession(channelID, userID, callID, username, avatarPath, sessionID, device, replaceRef)
}

func (a *Adapter) EndSessionCall(userID uuid.UUID, ref string) bool {
	return a.mgr.EndSessionCall(userID, ref)
}

func (a *Adapter) Resume(channelID, userID uuid.UUID, callID string) bool {
	return a.mgr.Resume(channelID, userID, callID)
}

func (a *Adapter) InCall(channelID, userID uuid.UUID, callID string) bool {
	return a.mgr.InCall(channelID, userID, callID)
}

func (a *Adapter) Leave(channelID, userID uuid.UUID, callID string) {
	a.mgr.Leave(channelID, userID, callID)
}

func (a *Adapter) RevokeChannel(channelID, userID uuid.UUID) {
	a.mgr.RevokeChannel(channelID, userID)
}

func (a *Adapter) HandleAnswer(channelID, userID uuid.UUID, callID string, offerID uint64, sdp json.RawMessage) error {
	return a.mgr.HandleAnswer(channelID, userID, callID, offerID, sdp)
}

func (a *Adapter) HandleICE(channelID, userID uuid.UUID, callID string, candidate json.RawMessage) error {
	return a.mgr.HandleICE(channelID, userID, callID, candidate)
}

func (a *Adapter) SetMuted(channelID, userID uuid.UUID, callID string, muted bool) {
	a.mgr.SetMuted(channelID, userID, callID, muted)
}

func (a *Adapter) SetSpeaking(channelID, userID uuid.UUID, callID string, speaking bool) bool {
	return a.mgr.SetSpeaking(channelID, userID, callID, speaking)
}

func (a *Adapter) SetDeafened(channelID, userID uuid.UUID, callID string, deafened bool) {
	a.mgr.SetDeafened(channelID, userID, callID, deafened)
}

func (a *Adapter) DisconnectUser(userID uuid.UUID) {
	a.mgr.DisconnectUser(userID)
}

func (a *Adapter) StartScreenShare(channelID, userID uuid.UUID, callID string, hasAudio bool) bool {
	return a.mgr.StartScreenShare(channelID, userID, callID, hasAudio)
}

func (a *Adapter) SetScreenAudio(channelID, userID uuid.UUID, callID string, hasAudio bool) bool {
	return a.mgr.SetScreenAudio(channelID, userID, callID, hasAudio)
}

func (a *Adapter) StopScreenShare(channelID, userID uuid.UUID, callID string) bool {
	return a.mgr.StopScreenShare(channelID, userID, callID)
}

func (a *Adapter) StartCamera(channelID, userID uuid.UUID, callID string) {
	a.mgr.StartCamera(channelID, userID, callID)
}

func (a *Adapter) StopCamera(channelID, userID uuid.UUID, callID string) {
	a.mgr.StopCamera(channelID, userID, callID)
}

func (a *Adapter) GetAllVoiceStates() map[uuid.UUID][]ws.VoiceParticipantState {
	raw := a.mgr.GetAllVoiceStates()
	result := make(map[uuid.UUID][]ws.VoiceParticipantState, len(raw))
	for channelID, participants := range raw {
		wsParticipants := make([]ws.VoiceParticipantState, len(participants))
		for i, p := range participants {
			wsParticipants[i] = ws.VoiceParticipantState{
				UserID:        p.UserID,
				Username:      p.Username,
				AvatarPath:    p.AvatarPath,
				Muted:         p.Muted,
				Deafened:      p.Deafened,
				Speaking:      p.Speaking,
				ScreenSharing: p.ScreenSharing,
				ScreenAudio:   p.ScreenAudio,
				CameraOn:      p.CameraOn,
			}
		}
		result[channelID] = wsParticipants
	}
	return result
}
