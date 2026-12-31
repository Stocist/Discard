package websocket

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

type admissionVoice struct {
	fakeVoice
	left, resumed bool
}

func (v *admissionVoice) Leave(_, _ uuid.UUID, _ string) { v.left = true }
func (v *admissionVoice) Resume(_, _ uuid.UUID, _ string) bool {
	v.resumed = true
	return true
}

func TestVoiceAdmissionUsesVoiceAccess(t *testing.T) {
	channelID := uuid.New()
	for _, scenario := range []string{"wrong channel type", "revoked during join", "no access on resume"} {
		t.Run(scenario, func(t *testing.T) {
			client := connectedTestClient(uuid.New())
			voice := &admissionVoice{fakeVoice: fakeVoice{callExists: true}}
			client.OnVoice = voice
			client.CheckMembership = func(context.Context, uuid.UUID, uuid.UUID) (bool, error) { return true, nil }
			checks := 0
			client.CheckVoiceMembership = func(_ context.Context, uid, cid uuid.UUID) (bool, error) {
				if uid != client.UserID || cid != channelID {
					t.Fatal("wrong user or channel checked")
				}
				checks++
				return scenario == "revoked during join" && checks == 1, nil
			}
			msg := incomingMessage{ChannelID: channelID.String(), CallID: "call"}
			if scenario == "no access on resume" {
				client.handleVoiceResume(msg)
			} else {
				client.handleVoiceJoin(msg)
			}
			if client.holdsVoiceCall("call") || voice.resumed {
				t.Fatal("unauthorized connection gained control of a call")
			}
			if (len(voice.joined) > 0) != (scenario == "revoked during join") || voice.left != (scenario != "wrong channel type") || checks == 0 {
				t.Fatalf("checks=%d joined=%v left=%v", checks, voice.joined, voice.left)
			}
			for _, event := range received(t, client) {
				if event["type"] == "voice_offer" || event["type"] == "voice_resumed" {
					t.Fatalf("unexpected voice signal: %v", event)
				}
			}
		})
	}
}
