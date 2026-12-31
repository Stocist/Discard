package websocket

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

type screenVoice struct {
	fakeVoice
	channel, user uuid.UUID
	call          string
	audio         bool
}

func (v *screenVoice) StartScreenShare(channel, user uuid.UUID, call string, audio bool) bool {
	v.channel, v.user, v.call, v.audio = channel, user, call, audio
	return v.callExists
}

func (v *screenVoice) SetScreenAudio(channel, user uuid.UUID, call string, audio bool) bool {
	v.channel, v.user, v.call, v.audio = channel, user, call, audio
	return v.callExists
}

func TestScreenShareSoundMessages(t *testing.T) {
	hub := NewHub()
	sender := hubClient(hub, uuid.New())
	viewer := hubClient(hub, uuid.New())
	channel := uuid.New()
	hub.SetChannelAudience(func(context.Context, uuid.UUID) ([]uuid.UUID, error) { return []uuid.UUID{viewer.UserID}, nil })
	voice := &screenVoice{}
	sender.OnVoice = voice
	decode := func(raw string) incomingMessage {
		t.Helper()
		msg := incomingMessage{CallID: "session", ChannelID: channel.String()}
		if err := json.Unmarshal([]byte(raw), &msg); err != nil {
			t.Fatal(err)
		}
		return msg
	}
	withAudio := decode(`{"type":"screen_share_start","has_audio":true}`)
	sender.handleScreenShareStart(withAudio)
	if len(received(t, viewer)) != 0 {
		t.Fatal("denied share was announced")
	}
	if events := received(t, sender); len(events) != 1 || events[0]["type"] != "screen_share_denied" {
		t.Fatalf("missing private denial: %v", events)
	}

	voice.callExists = true
	for _, msg := range []incomingMessage{withAudio, decode(`{"type":"screen_share_start"}`)} {
		sender.handleScreenShareStart(msg)
		events := received(t, viewer)
		if len(events) != 1 || events[0]["type"] != "screen_share_started" || events[0]["has_audio"] != msg.HasAudio {
			t.Fatalf("incorrect share notification: %v", events)
		}
		if voice.user != sender.UserID || voice.channel != channel || voice.call != "session" || voice.audio != msg.HasAudio {
			t.Fatal("incorrect screen sharing request")
		}
	}
	if voice.audio {
		t.Fatal("a legacy page enabled audio without opting in")
	}
	for _, raw := range []string{`{"type":"screen_share_audio","has_audio":true}`, `{"type":"screen_share_audio","has_audio":false}`} {
		msg := decode(raw)
		sender.handleScreenShareAudio(msg)
		if voice.user != sender.UserID || voice.channel != channel || voice.call != "session" || voice.audio != msg.HasAudio {
			t.Fatal("sound change was not scoped to this caller and channel")
		}
	}
	if len(received(t, viewer)) != 0 {
		t.Fatal("audio toggle announced an extra share start or stop")
	}
}
