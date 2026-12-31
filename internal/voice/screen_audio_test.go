package voice

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
)

// Bind to the real outbound Pion track and count writes at the transport
// boundary. No sleeps or packet loss are involved in the negative checks.
type packetCounter struct {
	webrtc.TrackLocalContext
	codec webrtc.RTPCodecCapability
	count int
}

func (c *packetCounter) CodecParameters() []webrtc.RTPCodecParameters {
	return []webrtc.RTPCodecParameters{{RTPCodecCapability: c.codec, PayloadType: 111}}
}
func (c *packetCounter) SSRC() webrtc.SSRC                       { return 1 }
func (c *packetCounter) SSRCRetransmission() webrtc.SSRC         { return 0 }
func (c *packetCounter) SSRCForwardErrorCorrection() webrtc.SSRC { return 0 }
func (c *packetCounter) WriteStream() webrtc.TrackLocalWriter    { return c }
func (c *packetCounter) ID() string                              { return "test" }
func (c *packetCounter) Write(b []byte) (int, error)             { c.count++; return len(b), nil }
func (c *packetCounter) WriteRTP(_ *rtp.Header, b []byte) (int, error) {
	return c.Write(b)
}

func TestScreenPacketsRequireOwnerAndOptIn(t *testing.T) {
	m := newTestManager()
	channel, sender, viewer := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{sender, viewer} {
		if _, err := m.Join(channel, id, id.String(), "test", ""); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Leave(channel, id, id.String()) })
	}
	s, _ := m.session(channel)
	call := sender.String()
	from, to := s.participantForCall(sender, call), s.participantForCall(viewer, viewer.String())
	counters := map[mediaSource]*packetCounter{}
	for kind, track := range map[mediaSource]*webrtc.TrackLocalStaticRTP{
		microphone:  to.outputTracks[sender],
		screenVideo: to.screenVideoTracks[sender],
		screenAudio: to.screenAudioTracks[sender],
	} {
		counter := &packetCounter{codec: track.Codec()}
		if _, err := track.Bind(counter); err != nil {
			t.Fatal(err)
		}
		counters[kind] = counter
		t.Cleanup(func() { track.Unbind(counter) })
	}
	wire, err := (&rtp.Packet{Header: rtp.Header{Version: 2, SSRC: 1}, Payload: []byte{0xf8, 0xff, 0xfe}}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	check := func(step string, mic, video, sound bool) {
		t.Helper()
		for kind, want := range map[mediaSource]bool{microphone: mic, screenVideo: video, screenAudio: sound} {
			before := counters[kind].count
			if !s.forwardPacket(from, kind, wire) {
				t.Fatalf("%s: forwarding loop ended for an active peer", step)
			}
			if sent := counters[kind].count > before; sent != want {
				t.Fatalf("%s: %s forwarded = %t, want %t", step, kind, sent, want)
			}
		}
	}

	check("before approval", true, false, false)
	if !m.StartScreenShare(channel, viewer, viewer.String(), true) ||
		m.StartScreenShare(channel, sender, call, true) || m.SetScreenAudio(channel, sender, call, true) {
		t.Fatal("a denied participant could start sharing")
	}
	check("other user owns share", true, false, false)
	m.StopScreenShare(channel, viewer, viewer.String())
	m.StartScreenShare(channel, sender, call, false)
	if m.SetScreenAudio(channel, sender, "replaced", true) {
		t.Fatal("a stale call enabled audio")
	}
	check("video only", true, true, false)
	m.SetScreenAudio(channel, sender, call, true)
	check("with sound", true, true, true)
	m.SetDeafened(channel, viewer, viewer.String(), true)
	check("viewer deafened", false, true, true)
	m.SetDeafened(channel, viewer, viewer.String(), false)
	m.SetDeafened(channel, sender, call, true)
	check("sender deafened", false, true, true)
	m.SetDeafened(channel, sender, call, false)
	check("undeafen restores live microphone", true, true, true)
	m.SetMuted(channel, sender, call, true)
	check("sender muted", false, true, true)
	m.SetDeafened(channel, sender, call, true)
	m.SetDeafened(channel, sender, call, false)
	check("manual mute survives undeafen", false, true, true)
	m.SetMuted(channel, sender, call, false)
	m.SetScreenAudio(channel, sender, call, false)
	check("sound switched off", true, true, false)
	m.SetScreenAudio(channel, sender, call, true)
	m.StopScreenShare(channel, sender, call)
	if m.SetScreenAudio(channel, sender, call, true) {
		t.Fatal("stopped share accepted late audio update")
	}
	check("stopped", true, false, false)
	m.StartScreenShare(channel, sender, call, true)
	check("restarted", true, true, true)
	m.Leave(channel, sender, call)
	if s.forwardPacket(from, screenAudio, wire) || s.forwardPacket(from, screenVideo, wire) {
		t.Fatal("departed sender kept forwarding")
	}
}

func TestScreenAudioAndEffectiveMuteInLiveAndRestoredRoster(t *testing.T) {
	var latest struct {
		Participants []ParticipantState `json:"participants"`
	}
	m := NewManager(func(event []byte) {
		if err := json.Unmarshal(event, &latest); err != nil {
			t.Error(err)
		}
	}, func(uuid.UUID, string, []byte) {})
	a := NewAdapter(m)
	channel, user := uuid.New(), uuid.New()
	if _, err := a.Join(channel, user, "owner", "sam", ""); err != nil {
		t.Fatal(err)
	}
	defer a.Leave(channel, user, "owner")
	check := func(muted, deafened, sharing, sound bool) {
		t.Helper()
		p := latest.Participants[0]
		q := a.GetAllVoiceStates()[channel][0]
		if p.Muted != muted || p.Deafened != deafened || p.ScreenSharing != sharing || p.ScreenAudio != sound ||
			q.Muted != muted || q.Deafened != deafened || q.ScreenSharing != sharing || q.ScreenAudio != sound ||
			(muted && (p.Speaking || q.Speaking)) {
			t.Fatalf("live and restored states: %+v, %+v", p, q)
		}
	}
	a.StartScreenShare(channel, user, "owner", true)
	a.SetSpeaking(channel, user, "owner", true)
	a.SetDeafened(channel, user, "owner", true)
	if a.SetSpeaking(channel, user, "owner", true) {
		t.Fatal("deafened user marked as speaking")
	}
	check(true, true, true, true)
	a.SetMuted(channel, user, "owner", false)
	check(true, true, true, true)
	a.SetDeafened(channel, user, "owner", false)
	check(false, false, true, true)
	a.SetScreenAudio(channel, user, "owner", false)
	check(false, false, true, false)
	a.SetScreenAudio(channel, user, "owner", true)
	check(false, false, true, true)
	a.StopScreenShare(channel, user, "owner")
	check(false, false, false, false)
}

func TestManualMuteIsPrivateAndAvailableForTransfer(t *testing.T) {
	m := newTestManager()
	a := NewAdapter(m)
	channel, user := uuid.New(), uuid.New()
	var preferences []bool
	m.SetCallChanged(func(id uuid.UUID) {
		if active, ok := a.CurrentCall(id); ok {
			preferences = append(preferences, active.ManualMute)
		}
	})
	if _, err := a.Join(channel, user, "owner", "sam", ""); err != nil {
		t.Fatal(err)
	}
	defer a.Leave(channel, user, "owner")
	a.SetDeafened(channel, user, "owner", true)
	a.SetMuted(channel, user, "stale", true)
	for step, want := range []bool{false, true, false} {
		if step > 0 {
			a.SetMuted(channel, user, "owner", want)
		}
		active, ok := a.CurrentCall(user)
		if !ok || active.ManualMute != want || !active.Deafened {
			t.Fatalf("active call = %+v, manual mute should be %t", active, want)
		}
		private, err := json.Marshal(active)
		if err != nil || !bytes.Contains(private, []byte(fmt.Sprintf(`"manual_mute":%t`, want))) {
			t.Fatalf("missing owner preference: %s", private)
		}
		public, err := json.Marshal(a.GetAllVoiceStates())
		if err != nil || bytes.Contains(public, []byte("manual_mute")) || !bytes.Contains(public, []byte(`"muted":true`)) {
			t.Fatalf("incorrect public effective mute: %s", public)
		}
	}
	if !slices.Equal(preferences, []bool{false, false, true, false}) {
		t.Fatalf("account was notified of manual mute transitions %v", preferences)
	}
}
