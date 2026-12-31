package voice

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func newTestManager() *Manager {
	return NewManager(func([]byte) {}, func(uuid.UUID, string, []byte) {})
}

// channelParticipants returns the manager's view of who is in the channel.
func channelParticipants(m *Manager, channelID uuid.UUID) []ParticipantState {
	return m.GetAllVoiceStates()[channelID]
}

// A user who is alone in a voice channel and joins it again (page reload, or a
// reconnect after a dropped WebSocket) gets a brand new session, because the
// old one became empty. The old PeerConnection's "closed" callback arrives a
// moment later and must not tear down the new session: when it does, the
// client's SDP answer no longer finds a session and voice never connects.
func TestRejoiningSameChannelKeepsNewSession(t *testing.T) {
	m := newTestManager()
	channelID, userID := uuid.New(), uuid.New()

	if _, err := m.Join(channelID, userID, "before-reload", "solo", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Join(channelID, userID, "after-reload", "solo", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Leave(channelID, userID, "after-reload") })

	// The stale callback is asynchronous, so watch for a while.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := channelParticipants(m, channelID); len(got) != 1 || got[0].UserID != userID {
			t.Fatalf("participants after rejoin = %+v, want only %s (the new session was dropped)", got, userID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
