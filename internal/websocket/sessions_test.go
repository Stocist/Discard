package websocket

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCoarseDeviceLabel(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0) Chrome/159.1 Safari/537.1 Edg/153":       "Edge on Windows",
		"Mozilla/5.0 (Windows NT 10.0) Chrome/159.1 Safari/537.1":               "Chrome on Windows",
		"Mozilla/5.0 (Macintosh; Intel Mac OS X) Version/20 Safari/605":         "Safari on macOS",
		"Mozilla/5.0 (Linux; Android 12; Private Model) Chrome/159.1":           "Chrome on Android",
		"Mozilla/5.0 (iPhone; CPU iPhone OS like Mac OS X) FxiOS/25 Safari/605": "Firefox on iPhone",
		"unknown user-agent with private identifiers":                           "Browser",
	} {
		if got := DeviceLabel(ua); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

type sessionFrame struct {
	Type     string        `json:"type"`
	SelfID   string        `json:"self_id"`
	Sessions []sessionView `json:"sessions"`
	Voice    *ActiveCall   `json:"voice"`
}

func nextSessionFrame(t *testing.T, c *Client, private ...string) sessionFrame {
	t.Helper()
	timeout := time.After(2 * time.Second)
	for {
		select {
		case <-timeout:
			t.Fatal("no session list received")
		case raw, ok := <-c.send:
			if !ok {
				t.Fatal("session socket was retired")
			}
			var msg sessionFrame
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatal(err)
			}
			if msg.Type == "presence_update" {
				continue
			}
			if msg.Type != "session_list" {
				t.Fatalf("unexpected frame: %s", raw)
			}
			for _, s := range private {
				if strings.Contains(string(raw), s) {
					t.Fatalf("sensitive value in session list: %s", raw)
				}
			}
			if msg.SelfID == "" || msg.SelfID != c.hub.SessionID(c) {
				t.Fatalf("wrong self_id: %v", msg)
			}
			return msg
		}
	}
}

type sessionVoice struct {
	VoiceHandler
	current func(uuid.UUID) (ActiveCall, bool)
}

func (v sessionVoice) CurrentCall(id uuid.UUID) (ActiveCall, bool) { return v.current(id) }

func TestPrivateSessionListAndVoiceDuringReconnect(t *testing.T) {
	h := NewHub()
	go h.Run()
	user := uuid.New()
	first, second := testClient(user), testClient(user)
	first.Device = "Chrome on Windows"
	second.Device = "Safari on iPhone"
	other, legacy := testClient(uuid.New()), testClient(user)
	// An unidentified socket has no usable voice handler, and another
	// account must not receive a session frame for this account.
	legacy.OnVoice = sessionVoice{}
	for _, c := range []*Client{first, second, other, legacy} {
		h.Register(c)
	}

	instance := uuid.NewString()
	h.IdentifySession(other, instance)
	otherID := nextSessionFrame(t, other, instance).SelfID
	h.IdentifySession(first, instance)
	initial := nextSessionFrame(t, first, instance)
	if initial.SelfID == otherID || len(initial.Sessions) != 1 || initial.Voice != nil {
		t.Fatalf("incorrect initial sessions: %+v", initial)
	}

	call := ActiveCall{ChannelID: uuid.New(), SessionID: initial.SelfID, Device: first.Device, Ref: "public-ref", CallID: "private-call-token"}
	// Install the shared manager for the remaining session before its hello.
	second.OnVoice = sessionVoice{current: func(id uuid.UUID) (ActiveCall, bool) { return call, id == user }}
	secondID := uuid.NewString()
	h.IdentifySession(second, secondID)
	for _, c := range []*Client{first, second} {
		got := nextSessionFrame(t, c, instance, secondID, call.CallID, user.String())
		if len(got.Sessions) != 2 || got.Voice == nil || got.Voice.SessionID != initial.SelfID || got.Voice.Ref != call.Ref {
			t.Fatalf("bad active call: %+v", got)
		}
		for _, view := range got.Sessions {
			want := "phone"
			if view.ID == initial.SelfID {
				want = "desktop"
			}
			if view.Kind != want {
				t.Fatalf("session %q has kind %q, want %q", view.Device, view.Kind, want)
			}
		}
	}
	h.UnsubscribeAll(first)
	got := nextSessionFrame(t, second, instance, secondID, call.CallID)
	if len(got.Sessions) != 1 || got.Sessions[0].ID != got.SelfID || got.Voice == nil || got.Voice.Device != first.Device || got.Voice.SessionID != initial.SelfID {
		t.Fatalf("lost active device when socket closed: %+v", got)
	}

	rejoined := testClient(user)
	h.Register(rejoined)
	h.IdentifySession(rejoined, instance)
	if nextSessionFrame(t, rejoined, instance, call.CallID).SelfID != initial.SelfID {
		t.Fatal("public ID changed on reconnect")
	}
	for _, c := range []*Client{other, legacy} {
		for _, msg := range received(t, c) {
			if msg["type"] == "session_list" {
				t.Fatalf("session list delivered to unrelated or unidentified socket: %v", msg)
			}
		}
	}
}

func TestSessionRetiresOnlyOlderSocket(t *testing.T) {
	for _, delayed := range []bool{false, true} {
		name := "new socket replaces old"
		if delayed {
			name = "delayed hello on old socket"
		}
		t.Run(name, func(t *testing.T) {
			h := NewHub()
			go h.Run()
			user, instance := uuid.New(), uuid.NewString()
			old, current, tab := testClient(user), testClient(user), testClient(user)
			for _, c := range []*Client{old, current, tab} {
				h.Register(c)
			}
			channel := uuid.New()
			h.Subscribe(old, channel)
			h.Subscribe(tab, channel)
			old.holdVoiceCall("call")
			h.IdentifySession(tab, uuid.NewString())
			if !delayed {
				h.IdentifySession(old, instance)
			}
			if !h.IdentifySession(current, instance) {
				t.Fatal("newest hello failed")
			}
			if h.IdentifySession(old, instance) {
				t.Fatal("stale socket reclaimed tab")
			}
			if !h.IdentifySession(current, instance) {
				t.Fatal("repeat hello should be idempotent")
			}
			if h.IdentifySession(current, uuid.NewString()) {
				t.Fatal("connection changed identities")
			}
			h.UnsubscribeAll(old)         // stale ReadPump exits after replacement
			h.Subscribe(current, channel) // barrier in the hub loop
			h.mu.RLock()
			_, stale := h.channels[channel][old]
			_, other := h.channels[channel][tab]
			h.mu.RUnlock()
			if stale || !other || !h.presence.IsOnline(user) || old.holdsVoiceCall("call") || h.SessionID(old) != "" {
				t.Fatal("retired socket retained access or disturbed a different tab")
			}
			if got := nextSessionFrame(t, current, instance); len(got.Sessions) != 2 {
				t.Fatalf("got %d sessions, want 2", len(got.Sessions))
			}
			h.UnsubscribeAll(tab)
			h.UnsubscribeAll(current)
			h.Unsubscribe(testClient(user), channel)
			if h.presence.IsOnline(user) {
				t.Fatal("stale connection retained presence")
			}
		})
	}
}

func TestSessionUpdatesSerializeByAccount(t *testing.T) {
	h := NewHub()
	go h.Run()
	c, other := testClient(uuid.New()), testClient(uuid.New())
	h.Register(c)
	h.Register(other)
	if h.IdentifySession(c, "invalid") || h.IdentifySession(c, uuid.Nil.String()) || h.SessionID(c) != "" {
		t.Fatal("accepted invalid instance")
	}
	entered, unblock := make(chan struct{}), make(chan struct{})
	c.OnVoice = sessionVoice{current: func(id uuid.UUID) (ActiveCall, bool) {
		select {
		case <-entered:
			return ActiveCall{}, false
		default:
			close(entered)
			<-unblock
			return ActiveCall{Ref: "old"}, true
		}
	}}
	done := make(chan struct{})
	go func() { h.IdentifySession(c, uuid.NewString()); close(done) }()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("voice lookup not reached")
	}
	// A slow call lookup must neither hold the hub lock nor allow the
	// old state to arrive after a newer notification of the call ending.
	free := make(chan struct{})
	go func() { h.IdentifySession(other, uuid.NewString()); h.NotifySessions(c.UserID); close(free) }()
	select {
	case <-free:
	case <-time.After(2 * time.Second):
		close(unblock)
		t.Fatal("voice lookup blocked the hub")
	}
	close(unblock)
	<-done
	if nextSessionFrame(t, c).Voice == nil || nextSessionFrame(t, c).Voice != nil {
		t.Fatal("session state regressed after newer update")
	}
}
