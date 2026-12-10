package websocket

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

func TestHandleChatMessageRejectsBlockedConversation(t *testing.T) {
	called := false
	client := connectedTestClient(uuid.New())
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return true, nil }
	client.CanSendMessage = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return false, nil }
	client.OnMessage = func(context.Context, uuid.UUID, uuid.UUID, string) (*models.Message, error) {
		called = true
		return nil, nil
	}

	client.handleChatMessage(incomingMessage{Type: "message", ChannelID: uuid.NewString(), Content: "blocked"})
	if called {
		t.Fatal("message handler was called for a blocked conversation")
	}
	var event map[string]string
	if err := json.Unmarshal(<-client.send, &event); err != nil {
		t.Fatal(err)
	}
	if event["type"] != "error" || event["message"] != "messaging is disabled for this conversation" {
		t.Fatalf("unexpected error event: %v", event)
	}
}

func TestHandleChatMessageAllowsPermittedConversation(t *testing.T) {
	channelID := uuid.New()
	client := connectedTestClient(uuid.New())
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return true, nil }
	client.CanSendMessage = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return true, nil }
	client.OnMessage = func(_ context.Context, gotChannelID, authorID uuid.UUID, content string) (*models.Message, error) {
		return &models.Message{ID: uuid.New(), ChannelID: gotChannelID, AuthorID: authorID, Content: content}, nil
	}

	client.handleChatMessage(incomingMessage{Type: "message", ChannelID: channelID.String(), Content: "allowed"})
	broadcast := <-client.hub.broadcast
	if broadcast.channelID != channelID {
		t.Fatalf("broadcast channel = %s, want %s", broadcast.channelID, channelID)
	}
}

// fakeVoice records voice_join requests that reach the voice subsystem.
type fakeVoice struct {
	VoiceHandler
	joined []uuid.UUID
}

func (f *fakeVoice) Join(channelID, _ uuid.UUID, _, _ string) (json.RawMessage, map[string]string, error) {
	f.joined = append(f.joined, channelID)
	return json.RawMessage(`{"type":"offer","sdp":""}`), map[string]string{}, nil
}

func nextError(t *testing.T, client *Client) string {
	t.Helper()
	select {
	case raw := <-client.send:
		var event map[string]string
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event["type"] != "error" {
			t.Fatalf("unexpected event: %v", event)
		}
		return event["message"]
	default:
		t.Fatal("no error event was sent to the client")
		return ""
	}
}

// Voice channels carry the same access rules as text channels: only a member of
// the channel's server may join and receive its audio and screen shares.
func TestHandleVoiceJoinRejectsNonMember(t *testing.T) {
	voice := &fakeVoice{}
	client := connectedTestClient(uuid.New())
	client.OnVoice = voice
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return false, nil }

	client.handleVoiceJoin(incomingMessage{Type: "voice_join", ChannelID: uuid.NewString()})

	if len(voice.joined) != 0 {
		t.Fatal("a non-member was allowed to join the voice channel")
	}
	if got := nextError(t, client); got != "not a member of this channel" {
		t.Fatalf("error = %q", got)
	}
}

func TestHandleVoiceJoinRejectsWhenMembershipCheckFails(t *testing.T) {
	voice := &fakeVoice{}
	client := connectedTestClient(uuid.New())
	client.OnVoice = voice
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) {
		return false, context.DeadlineExceeded
	}

	client.handleVoiceJoin(incomingMessage{Type: "voice_join", ChannelID: uuid.NewString()})

	if len(voice.joined) != 0 {
		t.Fatal("voice join proceeded although membership could not be verified")
	}
	if got := nextError(t, client); got != "failed to verify channel membership" {
		t.Fatalf("error = %q", got)
	}
}

func TestHandleVoiceJoinAllowsMember(t *testing.T) {
	voice := &fakeVoice{}
	channelID := uuid.New()
	client := connectedTestClient(uuid.New())
	client.OnVoice = voice
	client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return true, nil }

	client.handleVoiceJoin(incomingMessage{Type: "voice_join", ChannelID: channelID.String()})

	if len(voice.joined) != 1 || voice.joined[0] != channelID {
		t.Fatalf("joined = %v, want [%s]", voice.joined, channelID)
	}
	var event map[string]any
	if err := json.Unmarshal(<-client.send, &event); err != nil {
		t.Fatal(err)
	}
	if event["type"] != "voice_offer" || event["channel_id"] != channelID.String() {
		t.Fatalf("unexpected event: %v", event)
	}
}
