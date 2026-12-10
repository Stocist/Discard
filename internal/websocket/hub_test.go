package websocket

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func testClient(userID uuid.UUID) *Client {
	return &Client{UserID: userID, send: make(chan []byte, 8)}
}

// connectedTestClient returns a client that is registered with its own hub,
// the way a live connection is, so hub-mediated sends reach its send buffer.
func connectedTestClient(userID uuid.UUID) *Client {
	client := testClient(userID)
	client.hub = NewHub()
	client.hub.allClients[client] = struct{}{}
	return client
}

func TestOnlineUserIDsForFiltersBlockedUsers(t *testing.T) {
	hub := NewHub()
	viewerID := uuid.New()
	visibleID := uuid.New()
	blockedID := uuid.New()
	hub.presence.SetOnline(visibleID, testClient(visibleID))
	hub.presence.SetOnline(blockedID, testClient(blockedID))
	hub.SetPresenceVisibilityChecker(func(_ context.Context, viewer, subject uuid.UUID) (bool, error) {
		return viewer != viewerID || subject != blockedID, nil
	})

	visible := hub.OnlineUserIDsFor(context.Background(), viewerID)
	if len(visible) != 1 || visible[0] != visibleID {
		t.Fatalf("visible IDs = %v, want [%s]", visible, visibleID)
	}
}

func TestNotifyBlockStateTargetsBothUsers(t *testing.T) {
	hub := NewHub()
	userA := uuid.New()
	userB := uuid.New()
	clientA := testClient(userA)
	clientB := testClient(userB)
	hub.allClients[clientA] = struct{}{}
	hub.allClients[clientB] = struct{}{}
	hub.presence.SetOnline(userA, clientA)
	hub.presence.SetOnline(userB, clientB)

	hub.NotifyBlockState(userA, userB, true, false)

	assertBlockEvents(t, clientA.send, userB, true, true)
	assertBlockEvents(t, clientB.send, userA, true, false)
}

func assertBlockEvents(t *testing.T, events <-chan []byte, otherID uuid.UUID, blockedEither, blockedByMe bool) {
	t.Helper()
	var state struct {
		Type          string `json:"type"`
		UserID        string `json:"user_id"`
		BlockedEither bool   `json:"blocked_either"`
		BlockedByMe   bool   `json:"blocked_by_me"`
	}
	if err := json.Unmarshal(<-events, &state); err != nil {
		t.Fatal(err)
	}
	if state.Type != "block_state" || state.UserID != otherID.String() || state.BlockedEither != blockedEither || state.BlockedByMe != blockedByMe {
		t.Fatalf("unexpected block state: %+v", state)
	}
	var presence struct {
		Type   string `json:"type"`
		UserID string `json:"user_id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(<-events, &presence); err != nil {
		t.Fatal(err)
	}
	if presence.Type != "presence_update" || presence.UserID != otherID.String() || presence.Status != "offline" {
		t.Fatalf("unexpected presence update: %+v", presence)
	}
}

// A client can be unregistered (for example evicted as a slow consumer) while
// its ReadPump is still draining frames. Its send channel is closed by then, so
// anything the ReadPump does afterwards must not write to it: a send on a
// closed channel panics and takes the whole server down.
func TestSendErrorAfterUnregisterDoesNotPanic(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	client := testClient(uuid.New())
	hub.Register(client)
	hub.UnsubscribeAll(client)

	client.sendError("invalid channel_id")
}

func TestSubscribeAfterUnregisterIsIgnored(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	client := testClient(uuid.New())
	channelID := uuid.New()
	hub.Register(client)
	hub.UnsubscribeAll(client)

	hub.Subscribe(client, channelID)
	// The hub handles requests one at a time, so once this second request has
	// been accepted the subscribe above has been fully processed.
	hub.Unsubscribe(testClient(uuid.New()), uuid.New())

	hub.mu.RLock()
	_, subscribed := hub.channels[channelID][client]
	hub.mu.RUnlock()
	if subscribed {
		t.Fatal("an unregistered client (closed send channel) was subscribed; the next broadcast to this channel would panic")
	}
}

// The connection's ReadPump starts as soon as Register returns and uses
// client.hub for every frame it handles, so the hub must be attached by then.
// If it is attached later, from the hub loop, a frame that arrives first hits
// a nil hub and crashes the server.
func TestRegisterAttachesHubBeforeReturning(t *testing.T) {
	hub := NewHub()
	go hub.Run()
	client := testClient(uuid.New())

	hub.Register(client)

	if client.hub != hub {
		t.Fatal("client.hub is not set when Register returns")
	}
}
