package websocket

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestChannelActivityAndVoiceReachMemberSessionsOnly(t *testing.T) {
	hub := NewHub()
	channel := uuid.New()
	active := hubClient(hub, uuid.New())
	idle := hubClient(hub, active.UserID)
	other := hubClient(hub, uuid.New())
	outsider := hubClient(hub, uuid.New())
	hub.SetChannelAudience(func(_ context.Context, id uuid.UUID) ([]uuid.UUID, error) {
		if id != channel {
			t.Fatalf("wrong channel %s", id)
		}
		return []uuid.UUID{active.UserID, other.UserID}, nil
	})
	hub.ChannelActivity(channel)
	hub.BroadcastVoice([]byte(`{"type":"voice_state","channel_id":"` + channel.String() + `","participants":[]}`))
	for _, client := range []*Client{active, idle, other} {
		got := received(t, client)
		if len(got) != 2 || got[0]["type"] != "channel_activity" || len(got[0]) != 2 || got[1]["type"] != "voice_state" {
			t.Fatalf("expected activity without chat content and a roster, got %v", got)
		}
	}
	if got := received(t, outsider); len(got) != 0 {
		t.Fatalf("nonmember saw %v", got)
	}
}

type rosterVoice struct {
	fakeVoice
	channels map[uuid.UUID][]VoiceParticipantState
}

func (v *rosterVoice) GetAllVoiceStates() map[uuid.UUID][]VoiceParticipantState { return v.channels }

func TestVoiceStateSnapshotFiltersMembership(t *testing.T) {
	client := connectedTestClient(uuid.New())
	visible, hidden := uuid.New(), uuid.New()
	client.OnVoice = &rosterVoice{channels: map[uuid.UUID][]VoiceParticipantState{
		visible: {{UserID: uuid.New(), Speaking: true}}, hidden: {{UserID: uuid.New()}},
	}}
	client.CheckMembership = func(_ context.Context, _, channel uuid.UUID) (bool, error) { return channel == visible, nil }
	client.handleVoiceStateRequest()
	got := received(t, client)
	channels := got[0]["channels"].(map[string]any)
	if len(channels) != 1 || channels[visible.String()] == nil {
		t.Fatalf("snapshot = %v", got)
	}
}

func TestRevokeChannelStopsEverySessionOfLeaver(t *testing.T) {
	h := NewHub()
	id := uuid.New()
	a := hubClient(h, uuid.New())
	b := hubClient(h, a.UserID)
	c := hubClient(h, uuid.New())
	h.channels[id] = map[*Client]struct{}{a: {}, b: {}, c: {}}
	h.RevokeChannel(id, a.UserID)
	if _, ok := h.channels[id][c]; !ok || len(h.channels[id]) != 1 {
		t.Fatal("revoked the wrong subscriptions")
	}
	h.RevokeChannel(id, uuid.Nil)
	if _, ok := h.channels[id]; ok {
		t.Fatal("channel remains subscribed after deletion")
	}
}

func TestIdleSocketDoesNotKeepDisconnectedCallAlive(t *testing.T) {
	h := NewHub()
	owner := hubClient(h, uuid.New())
	resumed := hubClient(h, owner.UserID)
	h.ClaimVoiceCall(owner, "first")
	if !h.HasCall(owner.UserID, "first") {
		t.Fatal("missing active call")
	}
	delete(h.allClients, owner)
	if h.HasCall(owner.UserID, "first") {
		t.Fatal("idle socket kept call alive")
	}
	h.ClaimVoiceCall(resumed, "first")
	if !h.HasCall(owner.UserID, "first") || h.HasCall(owner.UserID, "another") {
		t.Fatal("wrong owner after resume")
	}
}
