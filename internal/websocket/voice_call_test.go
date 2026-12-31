package websocket

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// hubClient returns a client registered with the given hub.
func hubClient(hub *Hub, userID uuid.UUID) *Client {
	client := testClient(userID)
	client.hub = hub
	hub.allClients[client] = struct{}{}
	return client
}

// received returns the events waiting in a client's send buffer.
func received(t *testing.T, client *Client) []map[string]any {
	t.Helper()
	var events []map[string]any
	for {
		select {
		case raw := <-client.send:
			var event map[string]any
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			events = append(events, event)
		default:
			return events
		}
	}
}

// Call signalling goes to the one connection that holds the call. Someone's
// other tabs and devices, and anyone else, see none of it.
func TestSendToCallReachesOnlyTheConnectionHoldingTheCall(t *testing.T) {
	hub := NewHub()
	userID := uuid.New()
	inCall := hubClient(hub, userID)
	idle := hubClient(hub, userID)
	stranger := hubClient(hub, uuid.New())
	offer := []byte(`{"type":"voice_offer"}`)

	hub.ClaimVoiceCall(inCall, "call-1")
	hub.ClaimVoiceCall(stranger, "call-1") // another user's call ID is their own

	hub.SendToCall(userID, "call-1", offer)
	if got := len(received(t, inCall)); got != 1 {
		t.Errorf("the connection in the call got %d messages, want 1", got)
	}
	if got := len(received(t, idle)); got != 0 {
		t.Errorf("an idle connection of the same user got %d messages, want 0", got)
	}
	if got := len(received(t, stranger)); got != 0 {
		t.Errorf("another user got %d messages, want 0", got)
	}

	// A message for a call nobody holds goes nowhere. This includes a call
	// with an empty ID, which is what a page from before call IDs joins with:
	// it must not match every connection that simply has no call.
	hub.SendToCall(userID, "call-2", offer)
	hub.SendToCall(userID, "", offer)
	if got := len(received(t, inCall)) + len(received(t, idle)); got != 0 {
		t.Errorf("%d messages were delivered for calls nobody holds", got)
	}
}

// After a reconnect the tab claims its call on the new connection. From then
// on signalling goes there, and the old connection gets none.
func TestClaimingACallMovesItToTheNewConnection(t *testing.T) {
	hub := NewHub()
	userID := uuid.New()
	oldSocket := hubClient(hub, userID)
	newSocket := hubClient(hub, userID)

	hub.ClaimVoiceCall(oldSocket, "call-1")
	hub.ClaimVoiceCall(newSocket, "call-1")

	hub.SendToCall(userID, "call-1", []byte(`{"type":"voice_offer"}`))
	if got := len(received(t, newSocket)); got != 1 {
		t.Errorf("the new connection got %d messages, want 1", got)
	}
	if got := len(received(t, oldSocket)); got != 0 {
		t.Errorf("the old connection got %d messages, want 0", got)
	}
}

func TestVoiceJoinGivesTheCallToTheJoiningConnection(t *testing.T) {
	voice := &fakeVoice{}
	client := connectedTestClient(uuid.New())
	client.OnVoice = voice
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return true, nil }

	client.handleVoiceJoin(incomingMessage{Type: "voice_join", ChannelID: uuid.NewString(), CallID: "tab-1"})

	if len(voice.joinedCalls) != 1 || voice.joinedCalls[0] != "tab-1" {
		t.Fatalf("joined calls = %v, want [tab-1]", voice.joinedCalls)
	}
	if !client.holdsVoiceCall("tab-1") {
		t.Error("the joining connection does not hold its call")
	}

	// Leaving gives the call up.
	client.handleVoiceLeave(incomingMessage{Type: "voice_leave", ChannelID: uuid.NewString(), CallID: "tab-1"})
	if client.holdsVoiceCall("tab-1") {
		t.Error("the connection still holds a call it left")
	}
}

func TestVoiceResume(t *testing.T) {
	channelID := uuid.NewString()

	t.Run("the call is still there", func(t *testing.T) {
		client := connectedTestClient(uuid.New())
		client.OnVoice = &fakeVoice{callExists: true}
		client.handleVoiceResume(incomingMessage{Type: "voice_resume", ChannelID: channelID, CallID: "tab-1"})

		events := received(t, client)
		if len(events) != 1 || events[0]["type"] != "voice_resumed" || events[0]["call_id"] != "tab-1" {
			t.Fatalf("events = %v, want one voice_resumed for tab-1", events)
		}
		if !client.holdsVoiceCall("tab-1") {
			t.Error("the new connection did not take the call over")
		}
	})

	t.Run("the server no longer has the call", func(t *testing.T) {
		client := connectedTestClient(uuid.New())
		client.OnVoice = &fakeVoice{callExists: false}
		client.handleVoiceResume(incomingMessage{Type: "voice_resume", ChannelID: channelID, CallID: "tab-1"})

		events := received(t, client)
		if len(events) != 1 || events[0]["type"] != "voice_ended" || events[0]["call_id"] != "tab-1" || events[0]["reason"] != "not_found" {
			t.Fatalf("events = %v, want one voice_ended (not_found) for tab-1", events)
		}
		if client.holdsVoiceCall("tab-1") {
			t.Error("the connection holds a call that does not exist")
		}
	})
}

// "Share stopped" makes every viewer close the share on show. A stop sent by
// a tab that is not the one sharing stops nothing, and must not be announced.
func TestScreenShareStopIsOnlyAnnouncedWhenAShareStopped(t *testing.T) {
	for name, stops := range map[string]bool{"share stopped": true, "nothing stopped": false} {
		t.Run(name, func(t *testing.T) {
			hub := NewHub()
			sender := hubClient(hub, uuid.New())
			viewer := hubClient(hub, uuid.New())
			hub.SetChannelAudience(func(context.Context, uuid.UUID) ([]uuid.UUID, error) { return []uuid.UUID{viewer.UserID}, nil })
			sender.OnVoice = &fakeVoice{shareStops: stops}

			sender.handleScreenShareStop(incomingMessage{Type: "screen_share_stop", ChannelID: uuid.NewString(), CallID: "tab-1"})

			want := 0
			if stops {
				want = 1
			}
			if got := len(received(t, viewer)); got != want {
				t.Errorf("viewer got %d events, want %d", got, want)
			}
		})
	}
}

// The speaking indicator is shown to everyone, so it is only taken from the
// browser that is actually in the call.
func TestSpeakingIsOnlyAnnouncedFromTheCall(t *testing.T) {
	speaking := true
	for name, inCall := range map[string]bool{"in the call": true, "not in the call": false} {
		t.Run(name, func(t *testing.T) {
			hub := NewHub()
			sender := hubClient(hub, uuid.New())
			listener := hubClient(hub, uuid.New())
			hub.SetChannelAudience(func(context.Context, uuid.UUID) ([]uuid.UUID, error) { return []uuid.UUID{listener.UserID}, nil })
			sender.OnVoice = &fakeVoice{callExists: inCall}

			sender.handleVoiceSpeaking(incomingMessage{Type: "voice_speaking", ChannelID: uuid.NewString(), CallID: "tab-1", Speaking: &speaking})

			want := 0
			if inCall {
				want = 1
			}
			if got := len(received(t, listener)); got != want {
				t.Errorf("listener got %d events, want %d", got, want)
			}
		})
	}
}

func TestResumeCannotClaimAnotherChannelOrLostMembership(t *testing.T) {
	for _, tc := range []struct {
		name           string
		exists, member bool
	}{
		{"wrong channel", false, true},
		{"membership revoked", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := NewHub()
			owner := hubClient(hub, uuid.New())
			other := hubClient(hub, owner.UserID)
			hub.ClaimVoiceCall(owner, "call")
			other.OnVoice = &fakeVoice{callExists: tc.exists}
			other.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
				return tc.member, nil
			}
			other.handleVoiceResume(incomingMessage{Type: "voice_resume", ChannelID: uuid.NewString(), CallID: "call"})
			if other.holdsVoiceCall("call") || !owner.holdsVoiceCall("call") {
				t.Fatal("rejected resume changed the socket holding the call")
			}
			if events := received(t, other); len(events) != 1 || events[0]["type"] != "voice_ended" {
				t.Fatalf("expected a rejected resume, got %v", events)
			}
		})
	}
}

func TestRejectedJoinEndsOnlyTheAttemptedCall(t *testing.T) {
	client := connectedTestClient(uuid.New())
	client.OnVoice = &fakeVoice{}
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return false, nil }
	client.handleVoiceJoin(incomingMessage{Type: "voice_join", ChannelID: uuid.NewString(), CallID: "attempt"})
	events := received(t, client)
	if len(events) != 2 || events[1]["type"] != "voice_ended" || events[1]["call_id"] != "attempt" || events[1]["reason"] != "join_failed" {
		t.Fatalf("browser cannot clear rejected join: %v", events)
	}
}

// The tab can reconnect during the original join's ICE gathering. It
// already owns the call but there is no pending offer to replay yet.
type reconnectingVoice struct {
	fakeVoice
	newSocket *Client
}

func (v *reconnectingVoice) Join(channelID, userID uuid.UUID, callID, username, avatar string) ([]byte, error) {
	v.newSocket.hub.ClaimVoiceCall(v.newSocket, callID)
	return v.fakeVoice.Join(channelID, userID, callID, username, avatar)
}

func TestInitialOfferFollowsSocketChangedDuringJoin(t *testing.T) {
	hub := NewHub()
	old := hubClient(hub, uuid.New())
	current := hubClient(hub, old.UserID)
	old.OnVoice = &reconnectingVoice{newSocket: current}
	old.handleVoiceJoin(incomingMessage{Type: "voice_join", ChannelID: uuid.NewString(), CallID: "tab"})
	if events := received(t, old); len(events) != 0 {
		t.Fatalf("old socket got the offer: %v", events)
	}
	if events := received(t, current); len(events) != 1 || events[0]["type"] != "voice_offer" {
		t.Fatalf("current socket missed the offer: %v", events)
	}
}

func TestOlderSocketCannotReclaimResumedCall(t *testing.T) {
	hub := NewHub()
	old := hubClient(hub, uuid.New())
	newer := hubClient(hub, old.UserID)
	old.generation = 1
	newer.generation = 2
	hub.ClaimVoiceCall(old, "call")
	if !hub.ClaimVoiceCall(newer, "call") {
		t.Fatal("failed to claim on newer socket")
	}
	if hub.ClaimVoiceCall(old, "call") || old.holdsVoiceCall("call") || !newer.holdsVoiceCall("call") {
		t.Fatal("delayed claim took voice from newer socket")
	}
}

type resumeVoiceSpy struct {
	fakeVoice
	left bool
}

func (s *resumeVoiceSpy) Leave(_, _ uuid.UUID, _ string) { s.left = true }

func TestResumeMembershipTimeoutDoesNotHangUp(t *testing.T) {
	voice := &resumeVoiceSpy{fakeVoice: fakeVoice{callExists: true}}
	c := connectedTestClient(uuid.New())
	c.OnVoice = voice
	c.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return false, context.DeadlineExceeded }
	c.handleVoiceResume(incomingMessage{ChannelID: uuid.NewString(), CallID: "active"})
	if voice.left || c.holdsVoiceCall("active") {
		t.Fatal("lookup timeout ended or claimed the call")
	}
}
