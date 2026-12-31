package voice

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pion/webrtc/v4"
)

// sentEvent is one signalling message the server sent to a call.
type sentEvent struct {
	UserID uuid.UUID
	CallID string
	Type   string `json:"type"`
	Reason string `json:"reason"`
	ForID  string `json:"call_id"`
}

// callRecorder stands in for the WebSocket hub and keeps what was sent.
type callRecorder struct {
	mu     sync.Mutex
	events []sentEvent
}

func (r *callRecorder) send(userID uuid.UUID, callID string, data []byte) {
	event := sentEvent{UserID: userID, CallID: callID}
	_ = json.Unmarshal(data, &event)
	r.mu.Lock()
	r.events = append(r.events, event)
	r.mu.Unlock()
}

// ended returns the voice_ended events sent so far.
func (r *callRecorder) ended() []sentEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []sentEvent
	for _, e := range r.events {
		if e.Type == "voice_ended" {
			out = append(out, e)
		}
	}
	return out
}

// The same person joins a call from a second tab or device. They are in one
// call at a time, so the first call ends, and the browser that held it is told
// (and only that browser), so it stops showing a call it no longer has.
func TestJoiningFromAnotherDeviceEndsTheFirstCall(t *testing.T) {
	for name, sameChannel := range map[string]bool{"same channel": true, "another channel": false} {
		t.Run(name, func(t *testing.T) {
			recorder := &callRecorder{}
			m := NewManager(func([]byte) {}, recorder.send)
			userID, firstChannel := uuid.New(), uuid.New()
			secondChannel := firstChannel
			if !sameChannel {
				secondChannel = uuid.New()
			}

			if _, err := m.Join(firstChannel, userID, "laptop", "sam", ""); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Join(secondChannel, userID, "phone", "sam", ""); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { m.Leave(secondChannel, userID, "phone") })

			if m.InCall(firstChannel, userID, "laptop") {
				t.Error("the first device is still in its call")
			}
			if !m.InCall(secondChannel, userID, "phone") {
				t.Error("the second device is not in the call it joined")
			}
			if got := channelParticipants(m, secondChannel); len(got) != 1 {
				t.Errorf("participants = %+v, want the user once", got)
			}

			ended := recorder.ended()
			if len(ended) != 1 {
				t.Fatalf("voice_ended events = %+v, want exactly one", ended)
			}
			if e := ended[0]; e.CallID != "laptop" || e.ForID != "laptop" || e.Reason != EndReasonReplaced {
				t.Errorf("voice_ended = %+v, want it sent to the laptop's call with reason %q", e, EndReasonReplaced)
			}
		})
	}
}

// A tab that sends its join twice must not be told its own call has ended.
func TestJoiningAgainFromTheSameTabIsNotReportedAsEnded(t *testing.T) {
	recorder := &callRecorder{}
	m := NewManager(func([]byte) {}, recorder.send)
	channelID, userID := uuid.New(), uuid.New()

	for range 2 {
		if _, err := m.Join(channelID, userID, "one-tab", "sam", ""); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { m.Leave(channelID, userID, "one-tab") })

	if ended := recorder.ended(); len(ended) != 0 {
		t.Fatalf("voice_ended events = %+v, want none", ended)
	}
	if !m.InCall(channelID, userID, "one-tab") {
		t.Fatal("the tab is not in the call it joined")
	}
}

// Whatever a browser asks for after joining applies only to the call it
// holds. The same person's other tab or device, still open on a call that was
// replaced, must not be able to answer, change or end the new call.
func TestRequestsFromAnotherTabDoNotTouchTheCall(t *testing.T) {
	m := NewManager(func([]byte) {}, func(uuid.UUID, string, []byte) {})
	channelID, userID := uuid.New(), uuid.New()
	if _, err := m.Join(channelID, userID, "in-call", "sam", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Leave(channelID, userID, "in-call") })

	const other = "other-tab"
	m.SetMuted(channelID, userID, other, true)
	m.SetDeafened(channelID, userID, other, true)
	m.StartCamera(channelID, userID, other)
	if m.StartScreenShare(channelID, userID, other, false) {
		t.Error("another tab started a screen share on the call")
	}
	if err := m.HandleAnswer(channelID, userID, other, 1, json.RawMessage(`{"type":"answer","sdp":"not an answer"}`)); err != nil {
		t.Errorf("an answer from another tab was applied: %v", err)
	}
	if err := m.HandleICE(channelID, userID, other, json.RawMessage(`{"candidate":"not a candidate"}`)); err != nil {
		t.Errorf("a candidate from another tab was applied: %v", err)
	}
	m.Leave(channelID, userID, other)

	got := channelParticipants(m, channelID)
	if len(got) != 1 {
		t.Fatalf("participants = %+v, want the call to still be there", got)
	}
	if p := got[0]; p.Muted || p.Deafened || p.CameraOn || p.ScreenSharing {
		t.Errorf("the call was changed by another tab: %+v", p)
	}

	// The tab that holds the call still can.
	m.SetMuted(channelID, userID, "in-call", true)
	if !m.StartScreenShare(channelID, userID, "in-call", false) {
		t.Error("the tab in the call could not start a screen share")
	}
	if m.StopScreenShare(channelID, userID, other) {
		t.Error("another tab stopped the screen share")
	}
	if p := channelParticipants(m, channelID)[0]; !p.Muted || !p.ScreenSharing {
		t.Errorf("the tab in the call could not change it: %+v", p)
	}
	if !m.StopScreenShare(channelID, userID, "in-call") {
		t.Error("the tab in the call could not stop its screen share")
	}
}

func TestResumeOfACallTheServerDoesNotHave(t *testing.T) {
	m := NewManager(func([]byte) {}, func(uuid.UUID, string, []byte) {})
	channelID, userID := uuid.New(), uuid.New()
	if m.Resume(channelID, userID, "gone") {
		t.Error("resumed a call in a channel with no session")
	}
	if _, err := m.Join(channelID, userID, "current", "sam", ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Leave(channelID, userID, "current") })
	if m.Resume(channelID, userID, "gone") {
		t.Error("resumed a call that was replaced by another")
	}
	if !m.Resume(channelID, userID, "current") {
		t.Error("could not resume the call the user is in")
	}
}

// Someone's WebSocket drops while they are in a call, and before it is back
// another person joins. The offer that adds the newcomer has nowhere to go.
// When the browser reconnects and resumes its call, that offer must be sent
// again: otherwise the server waits for an answer for ever, and this person
// never hears anyone who joins from then on.
func TestResumeSendsAgainAnOfferLostWhileDisconnected(t *testing.T) {
	channelID := uuid.New()
	var mu sync.RWMutex
	peers := make(map[uuid.UUID]*testVoicePeer)
	online := true // whether the first participant's WebSocket is up
	firstID, secondID := uuid.New(), uuid.New()

	var session *VoiceSession
	session = NewVoiceSession(channelID, func(userID uuid.UUID, _ string, data []byte) {
		mu.RLock()
		peer := peers[userID]
		deliver := online || userID != firstID
		mu.RUnlock()
		if peer == nil || !deliver {
			return
		}
		go func() {
			if err := peer.handleOffer(session, data); err != nil {
				t.Errorf("renegotiation for %s: %v", userID, err)
			}
		}()
	}, func([]byte) {}, func(uuid.UUID) {})

	join, err := session.AddParticipant(firstID, testCallID(firstID), "first", "")
	if err != nil {
		t.Fatal(err)
	}
	first := newTestVoicePeer(t, firstID, webrtc.Configuration{})
	mu.Lock()
	peers[firstID] = first
	mu.Unlock()
	if err := first.answerInitialOffer(session, join); err != nil {
		t.Fatal(err)
	}
	waitForPeerState(t, first.pc, webrtc.PeerConnectionStateConnected)

	// The WebSocket drops, then someone joins.
	mu.Lock()
	online = false
	mu.Unlock()
	if _, err := session.AddParticipant(secondID, testCallID(secondID), "second", ""); err != nil {
		t.Fatal(err)
	}
	waitForPendingOffer(t, session, firstID, true)
	select {
	case <-first.renegotiated:
		t.Fatal("the offer reached a browser whose connection was down")
	default:
	}

	// The browser is back and resumes its call.
	mu.Lock()
	online = true
	mu.Unlock()
	if !session.Resume(firstID, testCallID(firstID)) {
		t.Fatal("the call could not be resumed")
	}
	select {
	case <-first.renegotiated:
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting offer was not sent again on resume")
	}
	waitForPendingOffer(t, session, firstID, false)
	if !outputTrackSources(session, firstID)[secondID] {
		t.Error("the first participant has no output track for the newcomer")
	}

	// A repeated offer can be answered twice. The second answer, and any
	// answer to an older offer, is dropped instead of being applied.
	answer, err := json.Marshal(first.pc.LocalDescription())
	if err != nil {
		t.Fatal(err)
	}
	if err := session.HandleAnswer(firstID, testCallID(firstID), 2, answer); err != nil {
		t.Errorf("a repeated answer was applied: %v", err)
	}
	if err := session.HandleAnswer(firstID, testCallID(firstID), 1, answer); err != nil {
		t.Errorf("an answer to an old offer was applied: %v", err)
	}

	mu.Lock()
	clear(peers)
	mu.Unlock()
	first.pc.Close()
	session.RemoveParticipant(firstID)
	session.RemoveParticipant(secondID)
}

// waitForPendingOffer waits until the participant has (or no longer has) an
// offer waiting for its answer.
func waitForPendingOffer(t *testing.T, s *VoiceSession, userID uuid.UUID, want bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.RLock()
		p := s.participants[userID]
		s.mu.RUnlock()
		if p != nil {
			p.offerMu.Lock()
			pending := p.pendingOfferID != 0
			p.offerMu.Unlock()
			if pending == want {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("offer waiting for an answer: want %v", want)
}

// Switching devices at the same instant must not strand one user in two
// channels, even if both joins pass membership checks at the same time.
func TestConcurrentJoinsLeaveOneCall(t *testing.T) {
	m := newTestManager()
	user := uuid.New()
	defer m.DisconnectUser(user)
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, device := range []string{"phone", "laptop"} {
		go func() {
			<-start
			_, err := m.Join(uuid.New(), user, device, "sam", "")
			results <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if states := m.GetAllVoiceStates(); len(states) != 1 {
		t.Fatalf("after simultaneous joins got %d active channels, want 1", len(states))
	}
}

func TestAbandonedUnansweredCallIsSwept(t *testing.T) {
	m := newTestManager()
	channel, user := uuid.New(), uuid.New()
	if _, err := m.Join(channel, user, "gone", "sam", ""); err != nil {
		t.Fatal(err)
	}
	s, _ := m.session(channel)
	s.mu.Lock()
	s.participants[user].joinedAt = time.Now().Add(-3 * time.Minute)
	s.mu.Unlock()
	m.sweepStale()
	if m.InCall(channel, user, "gone") {
		t.Fatal("unanswered join left a stale participant")
	}
}
