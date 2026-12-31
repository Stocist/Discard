package websocket

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/google/uuid"
)

// ChannelAudience returns the members allowed to see activity in a channel.
// Unlike a chat subscription this also includes windows viewing other channels.
type ChannelAudience func(context.Context, uuid.UUID) ([]uuid.UUID, error)

func (h *Hub) SetChannelAudience(fn ChannelAudience) {
	h.audience = fn
}

// RevokeChannel drops all open chat subscriptions for a departing user, or
// everyone when the channel itself has been deleted.
func (h *Hub) RevokeChannel(channelID, userID uuid.UUID) {
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := h.channels[channelID]
	for c := range subs {
		if userID == uuid.Nil || c.UserID == userID {
			delete(subs, c)
		}
	}
	if len(subs) == 0 {
		delete(h.channels, channelID)
	}
}

// HasCall checks the particular socket that owns the media connection.
// An idle tab under the same account should not keep a dead call alive.
func (h *Hub) HasCall(userID uuid.UUID, callID string) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for c := range h.allClients {
		if c.UserID == userID && c.holdsVoiceCall(callID) {
			return true
		}
	}
	return false
}

func (h *Hub) sendToMembers(channelID uuid.UUID, data []byte) {
	if h.audience == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ids, err := h.audience(ctx, channelID)
	if err != nil {
		log.Printf("ws: cannot resolve audience for %s: %v", channelID, err)
		return
	}
	for _, id := range ids {
		h.SendToUser(id, data)
	}
}

// BroadcastVoice is for roster and status updates only. Media signalling
// continues to use SendToCall. Serialize snapshots with live updates so a
// slower membership check cannot cause old state to overtake a new event.
func (h *Hub) BroadcastVoice(data []byte) {
	var event struct {
		ChannelID uuid.UUID `json:"channel_id"`
	}
	if err := json.Unmarshal(data, &event); err != nil || event.ChannelID == uuid.Nil {
		return
	}
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	h.sendToMembers(event.ChannelID, data)
}

// Activity invalidates unread counts. Message bodies, edits and attachments
// only travel to channel subscribers.
func (h *Hub) ChannelActivity(channelID uuid.UUID) {
	data, _ := json.Marshal(map[string]string{"type": "channel_activity", "channel_id": channelID.String()})
	h.sendToMembers(channelID, data)
}
