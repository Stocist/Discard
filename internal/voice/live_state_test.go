package voice

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSpeakingSurvivesSnapshotsButNotMuteOrReplacement(t *testing.T) {
	m := newTestManager()
	a := NewAdapter(m)
	channel, user := uuid.New(), uuid.New()
	defer m.DisconnectUser(user)
	if _, err := a.Join(channel, user, "phone", "sam", ""); err != nil {
		t.Fatal(err)
	}
	if a.SetSpeaking(channel, user, "idle-device", true) || !a.SetSpeaking(channel, user, "phone", true) {
		t.Fatal("only the device holding the call should change speaking state")
	}
	a.StartScreenShare(channel, user, "phone", false)
	if p := a.GetAllVoiceStates()[channel][0]; !p.Speaking || !p.ScreenSharing {
		t.Fatalf("reconnecting listener received an incomplete roster: %+v", p)
	}
	a.SetMuted(channel, user, "phone", true)
	if a.SetSpeaking(channel, user, "phone", true) || a.GetAllVoiceStates()[channel][0].Speaking {
		t.Fatal("muted user still marked speaking")
	}
	a.SetMuted(channel, user, "phone", false)
	a.SetSpeaking(channel, user, "phone", true)
	if _, err := a.Join(channel, user, "mac", "sam", ""); err != nil {
		t.Fatal(err)
	}
	if a.GetAllVoiceStates()[channel][0].Speaking || a.SetSpeaking(channel, user, "phone", true) {
		t.Fatal("old call affected the new call's speaking indicator")
	}
}

func TestRevokeChannelStopsOnlyRevokedCalls(t *testing.T) {
	recorder := &callRecorder{}
	m := NewManager(func([]byte) {}, recorder.send)
	channel, other := uuid.New(), uuid.New()
	first, second, third := uuid.New(), uuid.New(), uuid.New()
	for _, tc := range []struct {
		channel, user uuid.UUID
		call          string
	}{{channel, first, "first"}, {channel, second, "second"}, {other, third, "third"}} {
		if _, err := m.Join(tc.channel, tc.user, tc.call, tc.call, ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Leave(tc.channel, tc.user, tc.call) })
	}

	m.StartScreenShare(channel, first, "first", false)
	m.RevokeChannel(channel, first)
	if m.Resume(channel, first, "first") || !m.InCall(channel, second, "second") {
		t.Fatal("membership revocation removed the wrong participant")
	}
	if !m.StartScreenShare(channel, second, "second", false) {
		t.Fatal("departed member retained the screen sharing slot")
	}
	m.RevokeChannel(channel, uuid.Nil)
	m.RevokeChannel(channel, uuid.Nil)
	if _, ok := m.session(channel); ok || !m.InCall(other, third, "third") {
		t.Fatal("deletion must clear the entire channel and preserve other calls")
	}
	ended := recorder.ended()
	if len(ended) != 2 || ended[0].CallID != "first" || ended[1].CallID != "second" {
		t.Fatalf("expected one end notice per revoked call: %+v", ended)
	}
	for _, e := range ended {
		if e.Reason != EndReasonRevoked || e.ForID != e.CallID {
			t.Fatalf("wrong end notice: %+v", e)
		}
	}
}

func TestRevocationDuringJoinCannotResurrectDeletedChannel(t *testing.T) {
	// Pause a switch to another channel just before the new session exists.
	replacing, release := make(chan struct{}), make(chan struct{})
	m := NewManager(func([]byte) {}, func(_ uuid.UUID, id string, data []byte) {
		var event sentEvent
		if id == "old" && json.Unmarshal(data, &event) == nil && event.Type == "voice_ended" {
			close(replacing)
			<-release
		}
	})
	channel, old, user := uuid.New(), uuid.New(), uuid.New()
	if _, err := m.Join(old, user, "old", "sam", ""); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := m.Join(channel, user, "new", "sam", "")
		done <- err
	}()
	select {
	case <-replacing:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("old call was not replaced")
	}
	m.RevokeChannel(channel, uuid.Nil)
	close(release)
	if err := <-done; !errors.Is(err, errAccessRevoked) || m.InCall(channel, user, "new") {
		t.Fatalf("revoked join succeeded, error = %v", err)
	}
}

func TestDisconnectedVoiceGrace(t *testing.T) {
	for _, scenario := range []string{"both gone", "socket live", "media recovered", "replaced"} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			recorder := &callRecorder{}
			m := NewManager(func([]byte) {}, recorder.send)
			channel, user := uuid.New(), uuid.New()
			defer m.DisconnectUser(user)

			// Pion and the hub are independently recoverable. Drive the media
			// predicate through the real grace timer without waiting for ICE
			// to time out on a deliberately broken test connection.
			disconnected := true
			m.SetCallConnected(func(id uuid.UUID, call string) bool {
				if id != user || call != "old" {
					t.Errorf("checked the wrong call: %s / %q", id, call)
				}
				if scenario == "socket live" || scenario == "media recovered" {
					disconnected = false
				}
				return scenario == "socket live"
			})
			if _, err := m.Join(channel, user, "old", "sam", ""); err != nil {
				t.Fatal(err)
			}
			session, _ := m.session(channel)
			old := session.participantForCall(user, "old")
			if session.callConnected == nil {
				t.Fatal("session did not inherit the socket check")
			}

			done := make(chan struct{})
			go func() {
				session.watchDisconnected(old, func() bool { return disconnected })
				close(done)
			}()
			select {
			case <-done:
				t.Fatal("grace period was skipped")
			case <-time.After(100 * time.Millisecond):
			}
			expected := "old"
			if scenario == "replaced" {
				expected = "new"
				if _, err := m.Join(channel, user, expected, "sam", ""); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-done:
			case <-time.After(3 * disconnectGrace):
				t.Fatal("disconnect monitor did not finish")
			}
			if scenario == "both gone" {
				ended := recorder.ended()
				if m.InCall(channel, user, "old") || len(ended) != 1 || ended[0].Reason != EndReasonConnectionLost {
					t.Fatalf("lost peer still visible or not notified: %v", ended)
				}
			} else if !m.InCall(channel, user, expected) {
				t.Fatalf("%s: removed call %q", scenario, expected)
			}
		})
	}
}
