package websocket

import (
	"context"
	"encoding/json"
	"log"
	"sync"

	"github.com/google/uuid"
)

// Hub maintains channel-scoped client subscriptions and broadcasts messages
// to subscribers of specific channels.
type Hub struct {
	// channels maps channelID -> set of subscribed clients
	channels map[uuid.UUID]map[*Client]struct{}

	// allClients tracks every connected client for global broadcasts (e.g. presence).
	allClients       map[*Client]struct{}
	generation       uint64
	sessionNamespace uuid.UUID
	sessionUpdates   map[uuid.UUID]bool // account currently notifying; true if another update is pending

	presence       *PresenceTracker
	presenceMu     sync.Mutex // order snapshots, device changes and block updates
	canSeePresence PresenceVisibilityChecker
	audience       ChannelAudience
	voiceMu        sync.Mutex

	register   chan registration
	unregister chan *Client

	subscribe   chan subscribeRequest
	unsubscribe chan subscribeRequest

	broadcast chan broadcastRequest

	mu sync.RWMutex
}

// PresenceVisibilityChecker returns whether viewer may see subject's presence.
type PresenceVisibilityChecker func(ctx context.Context, viewerID, subjectID uuid.UUID) (bool, error)

type registration struct {
	client *Client
	ready  chan struct{}
}

type subscribeRequest struct {
	ready     chan struct{}
	client    *Client
	channelID uuid.UUID
}

type broadcastRequest struct {
	channelID uuid.UUID
	data      []byte
}

func NewHub() *Hub {
	return &Hub{
		channels:         make(map[uuid.UUID]map[*Client]struct{}),
		allClients:       make(map[*Client]struct{}),
		sessionNamespace: uuid.New(),
		sessionUpdates:   make(map[uuid.UUID]bool),
		presence:         NewPresenceTracker(),
		register:         make(chan registration),
		unregister:       make(chan *Client),
		subscribe:        make(chan subscribeRequest),
		unsubscribe:      make(chan subscribeRequest),
		broadcast:        make(chan broadcastRequest, 256),
	}
}

// Presence returns the hub's presence tracker (used by REST handlers).
func (h *Hub) Presence() *PresenceTracker {
	return h.presence
}

func (h *Hub) SetPresenceVisibilityChecker(checker PresenceVisibilityChecker) {
	h.canSeePresence = checker
}

func (h *Hub) OnlineUserIDsFor(ctx context.Context, viewerID uuid.UUID) []uuid.UUID {
	ids := h.presence.OnlineUserIDs()
	if h.canSeePresence == nil {
		return ids
	}
	visible := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		ok, err := h.canSeePresence(ctx, viewerID, id)
		if err != nil {
			log.Printf("presence visibility check error: %v", err)
			continue
		}
		if ok {
			visible = append(visible, id)
		}
	}
	return visible
}

// Run starts the hub event loop. Should be called in its own goroutine.
func (h *Hub) Run() {
	for {
		select {
		case req := <-h.register:
			client := req.client
			h.mu.Lock()
			h.generation++
			client.generation = h.generation
			h.allClients[client] = struct{}{}
			h.mu.Unlock()
			_, changed := h.presence.update(client.UserID, client, true)
			close(req.ready)
			if changed {
				h.broadcastPresence(client.UserID)
			}

		case client := <-h.unregister:
			h.mu.Lock()
			if _, registered := h.allClients[client]; !registered {
				h.mu.Unlock()
				continue // a newer socket already retired this client
			}
			identified := client.sessionID != ""
			h.removeClientLocked(client)
			delete(h.allClients, client)
			h.mu.Unlock()
			offline, changed := h.presence.update(client.UserID, client, false)
			if changed {
				h.broadcastPresence(client.UserID)
			}
			if !offline && identified {
				go h.NotifySessions(client.UserID)
			}

		case req := <-h.subscribe:
			h.mu.Lock()
			// Ignore clients that are no longer registered: their send channel
			// is closed, so the next broadcast to this channel would panic.
			if _, registered := h.allClients[req.client]; registered {
				subs, ok := h.channels[req.channelID]
				if !ok {
					subs = make(map[*Client]struct{})
					h.channels[req.channelID] = subs
				}
				subs[req.client] = struct{}{}
			}
			h.mu.Unlock()
			close(req.ready)

		case req := <-h.unsubscribe:
			h.mu.Lock()
			if subs, ok := h.channels[req.channelID]; ok {
				delete(subs, req.client)
				if len(subs) == 0 {
					delete(h.channels, req.channelID)
				}
			}
			h.mu.Unlock()

		case req := <-h.broadcast:
			h.mu.RLock()
			subs := h.channels[req.channelID]
			for client := range subs {
				select {
				case client.send <- req.data:
				default:
					// slow client — drop and clean up
					go func(c *Client) {
						h.unregister <- c
					}(client)
				}
			}
			h.mu.RUnlock()
		}
	}
}

// Subscribe adds a client to a channel's subscriber set.
func (h *Hub) Subscribe(client *Client, channelID uuid.UUID) {
	ready := make(chan struct{})
	h.subscribe <- subscribeRequest{client: client, channelID: channelID, ready: ready}
	<-ready
}

// Unsubscribe removes a client from a channel's subscriber set.
func (h *Hub) Unsubscribe(client *Client, channelID uuid.UUID) {
	h.unsubscribe <- subscribeRequest{client: client, channelID: channelID}
}

// UnsubscribeAll removes a client from every channel and closes its send buffer.
func (h *Hub) UnsubscribeAll(client *Client) {
	h.unregister <- client
}

// BroadcastToChannel sends data to all clients subscribed to the given channel.
func (h *Hub) BroadcastToChannel(channelID uuid.UUID, data []byte) {
	h.broadcast <- broadcastRequest{channelID: channelID, data: data}
}

// Register adds a client to the hub.
func (h *Hub) Register(client *Client) {
	// Attach the hub here, before the hub loop or the connection's pumps can
	// see the client. Setting it from the hub loop raced with the ReadPump,
	// which starts as soon as this returns and dereferences client.hub.
	client.hub = h
	// Do not start the read pump until snapshot and ping replies can be
	// delivered. Sending to an unregistered client is intentionally a no-op.
	ready := make(chan struct{})
	h.register <- registration{client: client, ready: ready}
	<-ready
}

// Hide both presence and device metadata when blocked.
func (h *Hub) presenceUpdate(userID uuid.UUID, hidden bool) []byte {
	devices := []string{}
	if !hidden {
		devices = h.presence.deviceKinds(userID)
	}
	status := "offline"
	if len(devices) != 0 {
		status = "online"
	}
	data, _ := json.Marshal(map[string]any{
		"type":    "presence_update",
		"user_id": userID.String(),
		"status":  status,
		"devices": devices,
	})
	return data
}

// broadcastPresence sends the user's current device set to allowed viewers.
func (h *Hub) broadcastPresence(userID uuid.UUID) {
	h.presenceMu.Lock()
	defer h.presenceMu.Unlock()
	data := h.presenceUpdate(userID, false)
	h.mu.RLock()
	clients := make([]*Client, 0, len(h.allClients))
	for client := range h.allClients {
		clients = append(clients, client)
	}
	h.mu.RUnlock()
	for _, client := range clients {
		if h.canSeePresence != nil {
			ok, checkErr := h.canSeePresence(context.Background(), client.UserID, userID)
			if checkErr != nil {
				log.Printf("presence visibility check error: %v", checkErr)
				continue
			}
			if !ok {
				continue
			}
		}
		h.SendToClient(client, data)
	}
}

// NotifyBlockState synchronizes block and presence state for both users.
func (h *Hub) NotifyBlockState(userA, userB uuid.UUID, aBlockedB, bBlockedA bool) {
	h.presenceMu.Lock()
	defer h.presenceMu.Unlock()
	blockedEither := aBlockedB || bBlockedA
	h.sendBlockState(userA, userB, blockedEither, aBlockedB)
	h.sendBlockState(userB, userA, blockedEither, bBlockedA)

	for _, pair := range [][2]uuid.UUID{{userA, userB}, {userB, userA}} {
		hide := blockedEither
		if !hide && h.canSeePresence != nil {
			ok, err := h.canSeePresence(context.Background(), pair[0], pair[1])
			hide = err != nil || !ok
		}
		h.SendToUser(pair[0], h.presenceUpdate(pair[1], hide))
	}
}

func (h *Hub) sendBlockState(recipientID, otherID uuid.UUID, blockedEither, blockedByMe bool) {
	data, err := json.Marshal(map[string]any{
		"type":           "block_state",
		"user_id":        otherID.String(),
		"blocked_either": blockedEither,
		"blocked_by_me":  blockedByMe,
	})
	if err == nil {
		h.SendToUser(recipientID, data)
	}
}

// BroadcastAll sends data to every connected client.
func (h *Hub) BroadcastAll(data []byte) {
	h.mu.RLock()
	for client := range h.allClients {
		select {
		case client.send <- data:
		default:
		}
	}
	h.mu.RUnlock()
}

// SendToClient sends raw JSON data to a single client.
func (h *Hub) SendToClient(client *Client, data []byte) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if _, ok := h.allClients[client]; !ok {
		return
	}
	select {
	case client.send <- data:
	default:
	}
}

// HasOtherConnections returns true if any client besides `exclude` belongs to the given user.
func (h *Hub) HasOtherConnections(userID uuid.UUID, exclude *Client) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for client := range h.allClients {
		if client != exclude && client.UserID == userID {
			return true
		}
	}
	return false
}

// SendToUser sends raw JSON data to all connections for a specific user.
func (h *Hub) SendToUser(userID uuid.UUID, data []byte) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for client := range h.allClients {
		if client.UserID == userID {
			select {
			case client.send <- data:
			default:
				log.Printf("ws: SendToUser %s: send buffer full, dropped message", userID)
			}
		}
	}
}

// SendToCall sends voice signalling to the connection that holds a call.
// Someone can have the app open in several tabs or on several devices. Only
// the connection that joined the call, or took it over after a reconnect, may
// see its offers and network candidates: any other one answering them would
// break the call.
func (h *Hub) SendToCall(userID uuid.UUID, callID string, data []byte) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	sent := 0
	for client := range h.allClients {
		if client.UserID != userID || !client.holdsVoiceCall(callID) {
			continue
		}
		select {
		case client.send <- data:
			sent++
		default:
			// A silently lost offer stalls future renegotiations. A replacement
			// socket will claim the call and receive its outstanding offer.
			if client.conn != nil {
				go client.conn.Close()
			}
		}
	}
	if sent == 0 {
		// Normal while the call's browser is between two connections. It asks
		// to resume when it is back, and a waiting offer is sent again then.
		log.Printf("ws: SendToCall %s: no connection holds the call, dropped message", userID)
	}
}

// ClaimVoiceCall makes client the one connection that holds callID. Any other
// connection of the same user that held it, such as the old socket of a tab
// that has just reconnected, gives it up.
func (h *Hub) ClaimVoiceCall(client *Client, callID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.allClients[client]; !ok {
		return false
	}
	for other := range h.allClients {
		if other.UserID == client.UserID && other.generation > client.generation && other.holdsVoiceCall(callID) {
			return false
		}
	}
	for other := range h.allClients {
		if other != client && other.UserID == client.UserID {
			other.releaseVoiceCall(callID)
		}
	}
	client.holdVoiceCall(callID)
	return true
}

func (h *Hub) registered(c *Client) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	_, ok := h.allClients[c]
	return ok
}

// removeClientLocked removes a client from all channels. Caller must hold h.mu write lock.
func (h *Hub) removeClientLocked(client *Client) {
	for chID, subs := range h.channels {
		delete(subs, client)
		if len(subs) == 0 {
			delete(h.channels, chID)
		}
	}
	client.CloseSend()
}
