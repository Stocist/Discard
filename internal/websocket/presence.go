package websocket

import (
	"sync"

	"github.com/google/uuid"
)

// PresenceTracker tracks which users are online via their WebSocket connections.
type PresenceTracker struct {
	mu    sync.RWMutex
	users map[uuid.UUID]map[*Client]struct{} // userID → set of clients
}

func NewPresenceTracker() *PresenceTracker {
	return &PresenceTracker{
		users: make(map[uuid.UUID]map[*Client]struct{}),
	}
}

// SetOnline adds a client to the user's connection set.
// Returns true if this is the user's first connection (status changed to online).
func (p *PresenceTracker) SetOnline(userID uuid.UUID, client *Client) bool {
	first, _ := p.update(userID, client, true)
	return first
}

// SetOffline removes a client from the user's connection set.
// Returns true if this was the user's last connection (status changed to offline).
func (p *PresenceTracker) SetOffline(userID uuid.UUID, client *Client) bool {
	last, _ := p.update(userID, client, false)
	return last
}

// Report a change of online status separately from the first or last
// connection of a given kind. Two desktop tabs still show one desktop.
func (p *PresenceTracker) update(userID uuid.UUID, client *Client, connected bool) (statusChanged, devicesChanged bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	clients := p.users[userID]
	if _, exists := clients[client]; exists == connected {
		return false, false
	}
	if connected {
		if clients == nil {
			clients = make(map[*Client]struct{})
			p.users[userID] = clients
			statusChanged = true
		}
		clients[client] = struct{}{}
	} else {
		delete(clients, client)
		if len(clients) == 0 {
			delete(p.users, userID)
			statusChanged = true
		}
	}
	kind := deviceKind(client.Device)
	for other := range clients {
		if other != client && deviceKind(other.Device) == kind {
			return statusChanged, false
		}
	}
	return statusChanged, true
}

func (p *PresenceTracker) deviceKinds(userID uuid.UUID) []string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	seen := make(map[string]bool)
	for client := range p.users[userID] {
		seen[deviceKind(client.Device)] = true
	}
	kinds := make([]string, 0, len(seen))
	for _, kind := range []string{"desktop", "phone", "tablet"} {
		if seen[kind] {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// IsOnline returns true if the user has at least one active connection.
func (p *PresenceTracker) IsOnline(userID uuid.UUID) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return len(p.users[userID]) > 0
}

// OnlineUserIDs returns all user IDs with at least one active connection.
func (p *PresenceTracker) OnlineUserIDs() []uuid.UUID {
	p.mu.RLock()
	defer p.mu.RUnlock()

	ids := make([]uuid.UUID, 0, len(p.users))
	for id := range p.users {
		ids = append(ids, id)
	}
	return ids
}
