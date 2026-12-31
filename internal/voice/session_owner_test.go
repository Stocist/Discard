package voice

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
)

func TestSessionCallOwnershipSurvivesMissingSocket(t *testing.T) {
	recorder := &callRecorder{}
	m := NewManager(func([]byte) {}, recorder.send)
	m.SetCallConnected(func(uuid.UUID, string) bool { return false })
	a := NewAdapter(m)
	channel, user := uuid.New(), uuid.New()
	defer m.DisconnectUser(user)
	if _, conflict, err := a.JoinSession(channel, user, "private-a", "sam", "", "session-a", "Mac", ""); err != nil || conflict {
		t.Fatalf("join failed: conflict=%v err=%v", conflict, err)
	}
	first, ok := a.CurrentCall(user)
	if !ok || first.ChannelID != channel || first.CallID != "private-a" || first.SessionID != "session-a" || first.Device != "Mac" {
		t.Fatalf("wrong account call: %+v", first)
	}
	if id, err := uuid.Parse(first.Ref); err != nil || id == uuid.Nil {
		t.Fatalf("invalid public reference: %q", first.Ref)
	}
	encoded, err := json.Marshal(first)
	if err != nil || bytes.Contains(encoded, []byte(first.CallID)) || !bytes.Contains(encoded, []byte(first.Ref)) {
		t.Fatalf("account payload must contain only the public reference: %s", encoded)
	}
	rosters, err := json.Marshal(a.GetAllVoiceStates())
	if err != nil || bytes.Contains(rosters, []byte(first.SessionID)) || bytes.Contains(rosters, []byte(first.Ref)) || bytes.Contains(rosters, []byte(first.CallID)) {
		t.Fatalf("private call information leaked to channel roster: %s", rosters)
	}
	if _, ok := a.CurrentCall(uuid.New()); ok || a.EndSessionCall(uuid.New(), first.Ref) || a.EndSessionCall(user, first.CallID) {
		t.Fatal("another account or a private signalling ID controlled the call")
	}

	// Idle sessions need confirmation, including when the holder temporarily
	// has no WebSocket. A stale prompt cannot reclaim a newer call.
	for _, ref := range []string{"", uuid.NewString(), first.CallID} {
		if offer, conflict, err := a.JoinSession(channel, user, "private-b", "sam", "", "session-b", "PC", ref); offer != nil || !conflict || err != nil {
			t.Fatalf("wanted conflict for %q: conflict=%v err=%v", ref, conflict, err)
		}
	}
	if current, _ := a.CurrentCall(user); current != first || len(recorder.ended()) != 0 {
		t.Fatal("rejected join disturbed the active call")
	}
	next := uuid.New()
	if _, conflict, err := a.JoinSession(next, user, "private-b", "sam", "", "session-b", "PC", first.Ref); err != nil || conflict {
		t.Fatalf("approved takeover failed: conflict=%v err=%v", conflict, err)
	}
	second, ok := a.CurrentCall(user)
	if !ok || second.Ref == first.Ref || second.SessionID != "session-b" || second.ChannelID != next {
		t.Fatalf("wrong new owner: %+v", second)
	}
	if _, conflict, err := a.JoinSession(channel, user, "late", "sam", "", "late", "Phone", first.Ref); err != nil || !conflict {
		t.Fatal("delayed takeover succeeded with stale reference")
	}
	if a.EndSessionCall(user, first.Ref) || !a.EndSessionCall(user, second.Ref) || a.EndSessionCall(user, second.Ref) {
		t.Fatal("remote end must match the live reference exactly once")
	}
	if _, ok := a.CurrentCall(user); ok {
		t.Fatal("ended call still reported active")
	}
	if _, conflict, err := a.JoinSession(next, user, "late", "sam", "", "late", "PC", second.Ref); err != nil || !conflict {
		t.Fatal("stale confirmation recreated a call after remote end")
	}
	ended := recorder.ended()
	if len(ended) != 2 || ended[0].Reason != EndReasonReplaced || ended[0].ForID != first.CallID ||
		ended[1].Reason != "ended_remotely" || ended[1].ForID != second.CallID {
		t.Fatalf("unexpected end notices: %+v", ended)
	}
}

func TestSessionTakeoverRaceHasOneWinner(t *testing.T) {
	for _, raceEnd := range []bool{false, true} {
		m := newTestManager()
		a := NewAdapter(m)
		user, channel := uuid.New(), uuid.New()
		t.Cleanup(func() { m.DisconnectUser(user) })
		if _, conflict, err := a.JoinSession(channel, user, "original", "sam", "", "one", "Mac", ""); err != nil || conflict {
			t.Fatal("initial join failed")
		}
		first, _ := a.CurrentCall(user)

		start := make(chan struct{})
		type result struct {
			action string
			won    bool
			err    error
		}
		results := make(chan result, 2)
		for _, id := range []string{"two", "three"} {
			go func() {
				<-start
				if raceEnd && id == "three" {
					results <- result{"end", a.EndSessionCall(user, first.Ref), nil}
					return
				}
				_, conflict, err := a.JoinSession(channel, user, id, "sam", "", id, "PC", first.Ref)
				results <- result{id, !conflict, err}
			}()
		}
		close(start)
		one, two := <-results, <-results
		if one.err != nil || two.err != nil || one.won == two.won {
			t.Fatalf("expected one winner: %+v %+v", one, two)
		}
		if !one.won {
			one = two
		}
		current, active := a.CurrentCall(user)
		if one.action == "end" && active || one.action != "end" && (!active || current.SessionID != one.action) {
			t.Fatalf("winner %+v disagrees with current call %+v", one, current)
		}
	}
}

func TestAccountNotificationsObserveCommittedOwnership(t *testing.T) {
	m := newTestManager()
	a := NewAdapter(m)
	user, channel := uuid.New(), uuid.New()
	var observed []string
	m.SetCallChanged(func(id uuid.UUID) {
		// A session refresh queries the manager synchronously. This also
		// verifies the callback is outside both manager and session locks.
		if id != user {
			t.Errorf("notification addressed to unrelated account %s", id)
		}
		active, _ := a.CurrentCall(id)
		observed = append(observed, active.SessionID)
	})
	join := func(device, ref string) {
		t.Helper()
		if _, conflict, err := a.JoinSession(channel, user, device, "sam", "", device, device, ref); err != nil || conflict {
			t.Fatalf("join failed: conflict=%v err=%v", conflict, err)
		}
	}
	join("mac", "")
	previous, _ := a.CurrentCall(user)
	join("phone", previous.Ref)
	a.Leave(channel, user, "mac") // stale leave must not publish a change
	a.Leave(channel, user, "phone")
	join("pc", "")
	a.RevokeChannel(channel, uuid.Nil)
	join("tablet", "")
	s, _ := m.session(channel)
	s.removeLostPeer(s.participantForCall(user, "tablet"), nil)
	want := []string{"mac", "", "phone", "", "pc", "", "tablet", ""}
	if !slices.Equal(observed, want) {
		t.Fatalf("observed owners %q, want %q", observed, want)
	}
}
