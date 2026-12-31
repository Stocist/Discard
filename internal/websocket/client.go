package websocket

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/Stocist/discard/internal/models"
)

var ErrMessageForbidden = errors.New("message forbidden")

const (
	writeWait  = 10 * time.Second
	pongWait   = 60 * time.Second
	pingPeriod = (pongWait * 9) / 10
	// WebRTC offer/answer SDPs carry one m-line per pre-allocated transceiver
	// per participant, so signaling messages grow well past a few KB with
	// multiple users (an 8-m-line answer is ~5-6 KB). Gorilla closes the
	// connection if an inbound message exceeds this, so it must comfortably
	// fit the largest SDP for a full voice channel.
	maxMessageSize = 1 << 20 // 1 MiB
	sendBufSize    = 256
)

// MessageHandler persists a chat message and returns the saved model.
type MessageHandler func(ctx context.Context, channelID uuid.UUID, authorID uuid.UUID, content string) (*models.Message, error)

// MembershipChecker verifies a user belongs to a channel before subscribing.
type MembershipChecker func(ctx context.Context, userID uuid.UUID, channelID uuid.UUID) (bool, error)

// MessagePermissionChecker verifies that a member may currently send to a channel.
type MessagePermissionChecker func(ctx context.Context, userID uuid.UUID, channelID uuid.UUID) (bool, error)

// Client is a middleman between a WebSocket connection and the Hub.
type Client struct {
	hub        *Hub
	conn       *websocket.Conn
	send       chan []byte
	closeSend  sync.Once
	UserID     uuid.UUID
	Device     string
	generation uint64
	instanceID string
	sessionID  string
	Username   string
	AvatarPath string

	// OnMessage is called to persist incoming chat messages.
	OnMessage MessageHandler

	// CheckMembership is called before subscribing to a channel.
	CheckMembership      MembershipChecker
	CheckVoiceMembership MembershipChecker
	CanSendMessage       MessagePermissionChecker

	// OnVoice handles voice channel signaling.
	OnVoice VoiceHandler

	// The voice call this connection holds, if any. A call belongs to the
	// browser tab that joined it, named by an ID the tab chose. The tab keeps
	// the ID when its WebSocket is replaced and claims the call again on the
	// new one, so the server can tell that tab from the same person's other
	// tabs and devices.
	callMu      sync.Mutex
	inVoiceCall bool
	voiceCallID string
}

// holdVoiceCall records that this connection holds the call.
func (c *Client) holdVoiceCall(callID string) {
	c.callMu.Lock()
	c.inVoiceCall, c.voiceCallID = true, callID
	c.callMu.Unlock()
}

// releaseVoiceCall forgets the call if it is the one this connection holds.
func (c *Client) releaseVoiceCall(callID string) {
	c.callMu.Lock()
	if c.inVoiceCall && c.voiceCallID == callID {
		c.inVoiceCall, c.voiceCallID = false, ""
	}
	c.callMu.Unlock()
}

// holdsVoiceCall reports whether this connection holds the call.
func (c *Client) holdsVoiceCall(callID string) bool {
	c.callMu.Lock()
	defer c.callMu.Unlock()
	return c.inVoiceCall && c.voiceCallID == callID
}

// CloseSend safely closes the send channel exactly once.
func (c *Client) CloseSend() {
	c.closeSend.Do(func() {
		close(c.send)
	})
}

// NewClient creates a Client. Call Hub.Register(client) after creation.
func NewClient(conn *websocket.Conn, userID uuid.UUID, handler MessageHandler, checker MembershipChecker) *Client {
	return &Client{
		conn:            conn,
		send:            make(chan []byte, sendBufSize),
		UserID:          userID,
		OnMessage:       handler,
		CheckMembership: checker,
	}
}

// ActiveCall is visible only to other sessions of the same account. The
// signalling ID remains private even within that list. Ref lets a caller
// condition a handoff or disconnect on the exact call they were shown.
type ActiveCall struct {
	ChannelID  uuid.UUID `json:"channel_id"`
	SessionID  string    `json:"session_id"`
	Device     string    `json:"device"`
	Ref        string    `json:"ref"`
	CallID     string    `json:"-"`
	ManualMute bool      `json:"manual_mute"`
	Deafened   bool      `json:"deafened"`
}

// VoiceHandler handles voice signaling without importing the voice package.
//
// callID is the ID the joining browser tab chose for its call. Everything a
// browser asks for after joining applies only if it names the call the user
// is in, so a second tab or device of the same person cannot answer, change
// or end a call it does not hold.
type VoiceHandler interface {
	CurrentCall(userID uuid.UUID) (ActiveCall, bool)
	JoinSession(channelID, userID uuid.UUID, callID, username, avatarPath, sessionID, device, replaceRef string) ([]byte, bool, error)
	EndSessionCall(userID uuid.UUID, ref string) bool
	// Join returns the voice_offer event for the joining browser.
	Join(channelID, userID uuid.UUID, callID, username, avatarPath string) (offer []byte, err error)
	// Resume reports whether the call still exists, and sends again an offer
	// that was still waiting for its answer.
	Resume(channelID, userID uuid.UUID, callID string) bool
	InCall(channelID, userID uuid.UUID, callID string) bool
	Leave(channelID, userID uuid.UUID, callID string)
	HandleAnswer(channelID, userID uuid.UUID, callID string, offerID uint64, sdp json.RawMessage) error
	HandleICE(channelID, userID uuid.UUID, callID string, candidate json.RawMessage) error
	SetMuted(channelID, userID uuid.UUID, callID string, muted bool)
	SetDeafened(channelID, userID uuid.UUID, callID string, deafened bool)
	SetSpeaking(channelID, userID uuid.UUID, callID string, speaking bool) bool
	RevokeChannel(channelID, userID uuid.UUID)
	DisconnectUser(userID uuid.UUID)
	GetAllVoiceStates() map[uuid.UUID][]VoiceParticipantState
	StartScreenShare(channelID, userID uuid.UUID, callID string, hasAudio bool) bool
	SetScreenAudio(channelID, userID uuid.UUID, callID string, hasAudio bool) bool
	// StopScreenShare reports whether a share was stopped.
	StopScreenShare(channelID, userID uuid.UUID, callID string) bool
	StartCamera(channelID, userID uuid.UUID, callID string)
	StopCamera(channelID, userID uuid.UUID, callID string)
}

// VoiceParticipantState is the WS-package view of a voice participant.
type VoiceParticipantState struct {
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

// incomingMessage is the envelope for messages from the browser.
type incomingMessage struct {
	ExpectedUserID string          `json:"expected_user_id,omitempty"`
	Type           string          `json:"type"`
	ChannelID      string          `json:"channel_id,omitempty"`
	CallID         string          `json:"call_id,omitempty"`
	OfferID        uint64          `json:"offer_id,omitempty"`
	InstanceID     string          `json:"instance_id,omitempty"`
	ReplaceRef     string          `json:"replace_ref,omitempty"`
	Content        string          `json:"content,omitempty"`
	SDP            json.RawMessage `json:"sdp,omitempty"`
	Candidate      json.RawMessage `json:"candidate,omitempty"`
	Muted          *bool           `json:"muted,omitempty"`
	Deafened       *bool           `json:"deafened,omitempty"`
	Speaking       *bool           `json:"speaking,omitempty"`
	HasAudio       bool            `json:"has_audio,omitempty"`
}

// outgoingMessage is the envelope for messages sent to the browser.
type outgoingMessage struct {
	Type    string          `json:"type"`
	Message *models.Message `json:"message,omitempty"`
}

// ReadPump pumps messages from the WebSocket to the hub.
// Must be called in its own goroutine — one per connection.
func (c *Client) ReadPump() {
	defer func() {
		// Voice cleanup is NOT done here. It's handled by:
		// 1. Manager.Join → replaceCalls (cleans stale sessions before new join)
		// 2. OnConnectionStateChange → RemoveParticipant (handles failed PCs)
		// 3. Sweeper (catches dead connections every 30s)
		// Calling DisconnectUser here races with async hub registration and
		// kills voice sessions that a replacement WS connection just created.
		c.hub.UnsubscribeAll(c)
		// WritePump drains queued terminal events and closes the connection.
	}()

	c.conn.SetReadLimit(maxMessageSize)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})

	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseNormalClosure) {
				log.Printf("ws read error: %v", err)
			}
			break
		}

		if !c.hub.registered(c) {
			return
		}
		var msg incomingMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			log.Printf("ws unmarshal error: %v", err)
			continue
		}

		// When a tab reconnects, frames still in flight on its old socket
		// cannot modify the call, even if they name the right ID.
		switch msg.Type {
		case "voice_leave", "voice_answer", "voice_ice_candidate", "voice_mute", "voice_deafen",
			"voice_speaking", "screen_share_start", "screen_share_audio", "screen_share_stop", "voice_camera_start", "voice_camera_stop":
			if !c.holdsVoiceCall(msg.CallID) {
				continue
			}
		}

		switch msg.Type {
		case "subscribe":
			channelID, err := uuid.Parse(msg.ChannelID)
			if err != nil {
				c.sendError("invalid channel_id")
				continue
			}
			if c.CheckMembership != nil {
				ok, err := c.CheckMembership(context.Background(), c.UserID, channelID)
				if err != nil {
					log.Printf("ws membership check error: %v", err)
					c.sendError("failed to verify channel membership")
					continue
				}
				if !ok {
					c.sendError("not a member of this channel")
					continue
				}
			}
			c.hub.Subscribe(c, channelID)
			// A leave or deletion can race the initial access check. Confirm
			// after admission, then let the browser fetch overlapping history.
			if !c.canAccess(channelID) {
				c.hub.Unsubscribe(c, channelID)
				c.sendError("no longer a member of this channel")
				continue
			}
			data, _ := json.Marshal(map[string]string{"type": "subscribed", "channel_id": channelID.String()})
			c.hub.SendToClient(c, data)

		case "unsubscribe":
			channelID, err := uuid.Parse(msg.ChannelID)
			if err != nil {
				continue
			}
			c.hub.Unsubscribe(c, channelID)

		case "message":
			c.handleChatMessage(msg)

		case "session_hello":
			// A Tailscale identity can change while the old tab is offline.
			// Reject the stale tab before it resumes voice or enters chat.
			if msg.ExpectedUserID != "" && msg.ExpectedUserID != c.UserID.String() {
				c.hub.SendToClient(c, []byte(`{"type":"identity_changed"}`))
				return
			}
			if !c.hub.IdentifySession(c, msg.InstanceID) {
				return
			}
		case "session_request":
			c.hub.NotifySessions(c.UserID)
		case "session_end_voice":
			c.handleEndVoice(msg)
		case "ping":
			// Browser JavaScript cannot observe WebSocket control frames.
			c.hub.SendToClient(c, []byte(`{"type":"pong"}`))

		case "presence_request":
			c.handlePresenceRequest()

		case "voice_join":
			c.handleVoiceJoin(msg)
		case "voice_resume":
			c.handleVoiceResume(msg)
		case "voice_leave":
			c.handleVoiceLeave(msg)
		case "voice_answer":
			c.handleVoiceAnswer(msg)
		case "voice_ice_candidate":
			c.handleVoiceICE(msg)
		case "voice_mute":
			c.handleVoiceMute(msg)
		case "voice_deafen":
			c.handleVoiceDeafen(msg)
		case "voice_speaking":
			c.handleVoiceSpeaking(msg)
		case "voice_state_request":
			c.handleVoiceStateRequest()
		case "screen_share_start":
			c.handleScreenShareStart(msg)
		case "screen_share_audio":
			c.handleScreenShareAudio(msg)
		case "screen_share_stop":
			c.handleScreenShareStop(msg)
		case "voice_camera_start":
			c.handleCameraStart(msg)
		case "voice_camera_stop":
			c.handleCameraStop(msg)

		default:
			log.Printf("ws unknown message type: %s", msg.Type)
		}
	}
}

// WritePump pumps messages from the hub to the WebSocket connection.
// Must be called in its own goroutine — one per connection.
func (c *Client) WritePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.conn.Close()
	}()

	for {
		select {
		case data, ok := <-c.send:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if !ok {
				c.conn.WriteMessage(websocket.CloseMessage, nil)
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, data); err != nil {
				return
			}

		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// sendError writes a JSON error message to the client's WebSocket.
func (c *Client) sendError(message string) {
	out, err := json.Marshal(map[string]string{"type": "error", "message": message})
	if err != nil {
		log.Printf("ws marshal error: %v", err)
		return
	}
	// Go through the hub rather than writing to c.send directly: the hub
	// closes c.send when it unregisters the client, and this ReadPump may
	// still be handling a frame at that moment. A direct send would panic.
	c.hub.SendToClient(c, out)
}

func (c *Client) handlePresenceRequest() {
	c.hub.presenceMu.Lock()
	defer c.hub.presenceMu.Unlock()
	ids := c.hub.OnlineUserIDsFor(context.Background(), c.UserID)
	strs := make([]string, 0, len(ids))
	devices := make(map[string][]string, len(ids))
	for _, id := range ids {
		if kinds := c.hub.presence.deviceKinds(id); len(kinds) > 0 {
			strs = append(strs, id.String())
			devices[id.String()] = kinds
		}
	}
	data, err := json.Marshal(map[string]interface{}{
		"type":     "presence_list",
		"user_ids": strs,
		"devices":  devices,
	})
	if err != nil {
		log.Printf("presence list marshal error: %v", err)
		return
	}
	c.hub.SendToClient(c, data)
}

func (c *Client) sendCallEvent(msg incomingMessage, event, reason string) {
	data, _ := json.Marshal(map[string]string{
		"type": event, "channel_id": msg.ChannelID, "call_id": msg.CallID, "reason": reason,
	})
	c.hub.SendToClient(c, data)
}

func (c *Client) canAccess(channelID uuid.UUID) bool {
	if c.CheckMembership == nil {
		return true
	}
	ok, err := c.CheckMembership(context.Background(), c.UserID, channelID)
	return err == nil && ok
}

// Apply the same channel-type and membership rules to a new call, a resumed
// call and a roster snapshot. A specialized checker supersedes the default.
func (c *Client) voiceAccess(channelID uuid.UUID) (bool, error) {
	check := c.CheckVoiceMembership
	if check == nil {
		check = c.CheckMembership
	}
	if check == nil {
		return true, nil
	}
	return check(context.Background(), c.UserID, channelID)
}

func (c *Client) handleVoiceJoin(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	fail := func(reason string) {
		c.sendError(reason)
		if msg.CallID != "" {
			c.sendCallEvent(msg, "voice_ended", "join_failed")
		}
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		fail("invalid channel_id")
		return
	}
	if len(msg.CallID) > 128 {
		c.sendError("invalid call_id")
		return
	}
	ok, err := c.voiceAccess(channelID)
	if err != nil {
		log.Printf("ws membership check error: %v", err)
		fail("failed to verify channel membership")
		return
	}
	if !ok {
		fail("not a member of this channel")
		return
	}
	if !c.hub.registered(c) {
		return
	}
	sessionID := c.hub.SessionID(c)
	var offer []byte
	if sessionID != "" {
		if msg.CallID == "" || len(msg.ReplaceRef) > 128 {
			fail("invalid voice join")
			return
		}
		// Route trickled candidates while gathering the initial offer.
		// Never claim the existing call's private ID on a fresh join.
		if active, ok := c.OnVoice.CurrentCall(c.UserID); ok && (active.CallID == msg.CallID || active.SessionID == sessionID) {
			c.sendCallEvent(msg, "voice_ended", "call_changed")
			c.hub.NotifySessions(c.UserID)
			return
		}
		if !c.hub.ClaimVoiceCall(c, msg.CallID) {
			return
		}
		// The manager compares the confirmed call reference atomically
		// with admission. A stale prompt cannot replace a new owner.
		var conflict bool
		offer, conflict, err = c.OnVoice.JoinSession(channelID, c.UserID, msg.CallID, c.Username, c.AvatarPath, sessionID, c.Device, msg.ReplaceRef)
		if conflict {
			c.releaseVoiceCall(msg.CallID)
			c.sendCallEvent(msg, "voice_ended", "call_changed")
			c.hub.NotifySessions(c.UserID)
			return
		}
		if err == nil && !c.hub.registered(c) {
			// A socket vanished during admission. Leave an already resumed
			// call alone, but never strand an unanswered participant.
			if !c.hub.HasCall(c.UserID, msg.CallID) {
				c.OnVoice.Leave(channelID, c.UserID, msg.CallID)
			}
			c.hub.NotifySessions(c.UserID)
			return
		}
		if err == nil && !c.OnVoice.InCall(channelID, c.UserID, msg.CallID) {
			c.releaseVoiceCall(msg.CallID)
			c.sendCallEvent(msg, "voice_ended", "call_changed")
			c.hub.NotifySessions(c.UserID)
			return
		}
	} else {
		// Compatibility with tabs opened before session discovery.
		if !c.hub.registered(c) {
			return
		}
		if owner, ok := c.OnVoice.CurrentCall(c.UserID); ok && owner.SessionID != "" {
			fail("reload to move an active voice call")
			return
		}
		if !c.hub.ClaimVoiceCall(c, msg.CallID) {
			return
		}
		offer, err = c.OnVoice.Join(channelID, c.UserID, msg.CallID, c.Username, c.AvatarPath)
	}
	if err != nil {
		c.releaseVoiceCall(msg.CallID)
		log.Printf("voice join error: %v", err)
		fail("failed to join voice channel")
		return
	}
	if ok, err := c.voiceAccess(channelID); err != nil || !ok {
		c.OnVoice.Leave(channelID, c.UserID, msg.CallID)
		c.releaseVoiceCall(msg.CallID)
		fail("no longer a member of this channel")
		return
	}
	// The tab may have changed sockets while ICE candidates were gathered.
	c.hub.SendToCall(c.UserID, msg.CallID, offer)
}

// handleVoiceResume is sent by a tab that is in a call and has just opened a
// new WebSocket in place of a dropped one. The new connection takes the call
// over, so signalling reaches the tab again. If the server no longer has the
// call (it restarted, or the call ended meanwhile), the tab is told to drop
// its side.
func (c *Client) handleVoiceResume(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		c.sendError("invalid channel_id")
		return
	}
	if msg.CallID == "" || len(msg.CallID) > 128 || !c.OnVoice.InCall(channelID, c.UserID, msg.CallID) {
		c.sendCallEvent(msg, "voice_ended", "not_found")
		return
	}
	if sessionID := c.hub.SessionID(c); sessionID != "" {
		active, ok := c.OnVoice.CurrentCall(c.UserID)
		if !ok || active.SessionID != sessionID || active.CallID != msg.CallID {
			c.sendCallEvent(msg, "voice_ended", "not_found")
			return
		}
	}
	ok, err := c.voiceAccess(channelID)
	if err != nil {
		// Fail closed without tearing down a healthy peer on a transient
		// database error. Reconnect will recheck authorization.
		if c.conn != nil {
			c.conn.Close()
		}
		return
	}
	if !ok {
		c.OnVoice.Leave(channelID, c.UserID, msg.CallID)
		c.sendCallEvent(msg, "voice_ended", "access_revoked")
		c.hub.NotifySessions(c.UserID)
		return
	}
	if !c.hub.ClaimVoiceCall(c, msg.CallID) {
		return
	}
	if !c.OnVoice.Resume(channelID, c.UserID, msg.CallID) {
		c.releaseVoiceCall(msg.CallID)
		c.sendCallEvent(msg, "voice_ended", "not_found")
		return
	}
	c.sendCallEvent(msg, "voice_resumed", "")
	c.hub.NotifySessions(c.UserID)
}

func (c *Client) handleVoiceLeave(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	c.OnVoice.Leave(channelID, c.UserID, msg.CallID)
	c.releaseVoiceCall(msg.CallID)
}

// A public call reference can only end a call of this authenticated account.
// It cannot be used to resume or signal media on someone else's socket.
func (c *Client) handleEndVoice(msg incomingMessage) {
	if c.OnVoice == nil || c.hub.SessionID(c) == "" || msg.ReplaceRef == "" || len(msg.ReplaceRef) > 128 {
		return
	}
	if !c.OnVoice.EndSessionCall(c.UserID, msg.ReplaceRef) {
		c.sendError("that voice call has already changed")
		c.hub.NotifySessions(c.UserID)
	}
}

func (c *Client) handleVoiceAnswer(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		c.sendError("invalid channel_id")
		return
	}
	if err := c.OnVoice.HandleAnswer(channelID, c.UserID, msg.CallID, msg.OfferID, msg.SDP); err != nil {
		log.Printf("voice answer error: %v", err)
	}
}

func (c *Client) handleVoiceICE(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		c.sendError("invalid channel_id")
		return
	}
	if err := c.OnVoice.HandleICE(channelID, c.UserID, msg.CallID, msg.Candidate); err != nil {
		log.Printf("voice ICE error: %v", err)
	}
}

func (c *Client) handleVoiceMute(msg incomingMessage) {
	if c.OnVoice == nil || msg.Muted == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	c.OnVoice.SetMuted(channelID, c.UserID, msg.CallID, *msg.Muted)
}

func (c *Client) handleVoiceDeafen(msg incomingMessage) {
	if c.OnVoice == nil || msg.Deafened == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	c.OnVoice.SetDeafened(channelID, c.UserID, msg.CallID, *msg.Deafened)
}

func (c *Client) handleVoiceSpeaking(msg incomingMessage) {
	if c.OnVoice == nil || msg.Speaking == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	if !c.OnVoice.SetSpeaking(channelID, c.UserID, msg.CallID, *msg.Speaking) {
		return
	}
	data, _ := json.Marshal(map[string]interface{}{
		"type":       "voice_speaking",
		"channel_id": channelID.String(),
		"user_id":    c.UserID.String(),
		"speaking":   *msg.Speaking,
	})
	c.hub.BroadcastVoice(data)
}

func (c *Client) handleVoiceStateRequest() {
	if c.OnVoice == nil {
		return
	}
	c.hub.voiceMu.Lock()
	defer c.hub.voiceMu.Unlock()
	states := c.OnVoice.GetAllVoiceStates()

	// Convert uuid keys to strings for JSON
	out := make(map[string]interface{}, len(states))
	for channelID, participants := range states {
		if ok, err := c.voiceAccess(channelID); err == nil && ok {
			out[channelID.String()] = participants
		}
	}

	data, err := json.Marshal(map[string]interface{}{
		"type":     "voice_state_all",
		"channels": out,
	})
	if err != nil {
		log.Printf("voice state marshal error: %v", err)
		return
	}
	c.hub.SendToClient(c, data)
}

func (c *Client) handleScreenShareStart(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		c.sendError("invalid channel_id")
		return
	}
	ok := c.OnVoice.StartScreenShare(channelID, c.UserID, msg.CallID, msg.HasAudio)
	if !ok {
		c.sendCallEvent(msg, "screen_share_denied", "already_sharing")
		return
	}
	data, _ := json.Marshal(map[string]interface{}{
		"type":       "screen_share_started",
		"has_audio":  msg.HasAudio,
		"channel_id": channelID.String(),
		"user_id":    c.UserID.String(),
		"username":   c.Username,
	})
	c.hub.BroadcastVoice(data)
}

func (c *Client) handleScreenShareAudio(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	// Only the current owner may change the sound. Its updated roster is
	// authoritative for existing viewers and anyone who joins later.
	c.OnVoice.SetScreenAudio(channelID, c.UserID, msg.CallID, msg.HasAudio)
}

func (c *Client) handleScreenShareStop(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	// Tell everyone only if a share really stopped. The event makes every
	// viewer close the share on show, so a "stop" from a tab that is not the
	// one sharing must not be passed on.
	if !c.OnVoice.StopScreenShare(channelID, c.UserID, msg.CallID) {
		return
	}
	data, _ := json.Marshal(map[string]interface{}{
		"type":       "screen_share_stopped",
		"channel_id": channelID.String(),
		"user_id":    c.UserID.String(),
	})
	c.hub.BroadcastVoice(data)
}

func (c *Client) handleCameraStart(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		c.sendError("invalid channel_id")
		return
	}
	c.OnVoice.StartCamera(channelID, c.UserID, msg.CallID)
}

func (c *Client) handleCameraStop(msg incomingMessage) {
	if c.OnVoice == nil {
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		return
	}
	c.OnVoice.StopCamera(channelID, c.UserID, msg.CallID)
}

func (c *Client) handleChatMessage(msg incomingMessage) {
	if msg.Content == "" || c.OnMessage == nil {
		return
	}
	if len(msg.Content) > 4000 {
		log.Printf("ws message too long from user %s: %d chars", c.UserID, len(msg.Content))
		return
	}
	channelID, err := uuid.Parse(msg.ChannelID)
	if err != nil {
		c.sendError("invalid channel_id")
		return
	}

	if c.CheckMembership != nil {
		ok, err := c.CheckMembership(context.Background(), c.UserID, channelID)
		if err != nil {
			log.Printf("ws membership check error: %v", err)
			c.sendError("failed to verify channel membership")
			return
		}
		if !ok {
			c.sendError("not a member of this channel")
			return
		}
	}
	if c.CanSendMessage != nil {
		ok, err := c.CanSendMessage(context.Background(), c.UserID, channelID)
		if err != nil {
			log.Printf("ws message permission check error: %v", err)
			c.sendError("failed to verify message permission")
			return
		}
		if !ok {
			c.sendError("messaging is disabled for this conversation")
			return
		}
	}

	saved, err := c.OnMessage(context.Background(), channelID, c.UserID, msg.Content)
	if err != nil {
		if errors.Is(err, ErrMessageForbidden) {
			c.sendError("messaging is disabled for this conversation")
			return
		}
		log.Printf("ws message handler error: %v", err)
		return
	}

	out, err := json.Marshal(outgoingMessage{
		Type:    "message",
		Message: saved,
	})
	if err != nil {
		log.Printf("ws marshal error: %v", err)
		return
	}

	c.hub.BroadcastToChannel(channelID, out)
	c.hub.ChannelActivity(channelID)
}
