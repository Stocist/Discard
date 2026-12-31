package websocket

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDeviceKindsAreCoarse(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla (Windows NT 10.0) Chrome/154 Safari/537":                    "desktop",
		"Mozilla (iPhone; CPU iPhone OS like Mac OS X) Mobile/15 Safari/605": "phone",
		"Mozilla (iPad; CPU OS like Mac OS X) Safari/605":                    "tablet",
		"Mozilla (Linux; Android 14; Pixel) Chrome/154 Mobile Safari/537":    "phone",
		"Mozilla (Linux; Android 14; SM-X) Chrome/154 Safari/537":            "tablet",
		"Mozilla (Android 12; Tablet) Gecko/145 Firefox/145":                 "tablet",
	} {
		if got := deviceKind(DeviceLabel(ua)); got != want {
			t.Errorf("%s: got %q, want %q", ua, got, want)
		}
	}
}

func expectDeviceUpdate(t *testing.T, viewer *Client, subject uuid.UUID, status string, kinds ...string) {
	t.Helper()
	select {
	case data := <-viewer.send:
		var update struct {
			Type    string    `json:"type"`
			UserID  uuid.UUID `json:"user_id"`
			Status  string    `json:"status"`
			Devices []string  `json:"devices"`
		}
		if err := json.Unmarshal(data, &update); err != nil {
			t.Fatal(err)
		}
		if update.Type != "presence_update" || update.UserID != subject || update.Status != status || update.Devices == nil || !slices.Equal(update.Devices, kinds) {
			t.Fatalf("received %s, want %s %s with %v", data, subject, status, kinds)
		}
		if strings.Contains(string(data), "Chrome") || strings.Contains(string(data), "iPhone") || strings.Contains(string(data), "session_id") {
			t.Fatalf("private device details leaked: %s", data)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("missing %s update with %v", status, kinds)
	}
}

func TestPresenceUpdatesForFirstAndLastDeviceOfEachKind(t *testing.T) {
	h := NewHub()
	go h.Run()
	viewer := testClient(uuid.New())
	h.Register(viewer)
	expectDeviceUpdate(t, viewer, viewer.UserID, "online", "desktop")
	user := uuid.New()
	add := func(device string) *Client {
		client := testClient(user)
		client.Device = device
		h.Register(client)
		return client
	}
	phone := add("Safari on iPhone")
	expectDeviceUpdate(t, viewer, user, "online", "phone")
	desktop := add("Chrome on Windows")
	expectDeviceUpdate(t, viewer, user, "online", "desktop", "phone")
	otherTab := add("Edge on Windows")
	tablet := add("Safari on iPad")
	expectDeviceUpdate(t, viewer, user, "online", "desktop", "phone", "tablet")
	h.UnsubscribeAll(desktop)
	h.UnsubscribeAll(phone)
	expectDeviceUpdate(t, viewer, user, "online", "desktop", "tablet")
	h.UnsubscribeAll(otherTab)
	expectDeviceUpdate(t, viewer, user, "online", "tablet")
	h.UnsubscribeAll(tablet)
	expectDeviceUpdate(t, viewer, user, "offline")
}

func TestDeviceSnapshotAndUpdatesRespectBlockedPresence(t *testing.T) {
	h := NewHub()
	viewer := hubClient(h, uuid.New())
	visible, hidden := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{visible, hidden} {
		for _, label := range []string{"Chrome on Windows", "Safari on iPhone"} {
			client := hubClient(h, id)
			client.Device = label
			h.presence.SetOnline(id, client)
		}
	}
	h.SetPresenceVisibilityChecker(func(_ context.Context, viewerID, subjectID uuid.UUID) (bool, error) {
		return subjectID != hidden, nil
	})
	h.broadcastPresence(hidden)
	viewer.handlePresenceRequest()
	raw := <-viewer.send
	var list struct {
		Type    string              `json:"type"`
		IDs     []uuid.UUID         `json:"user_ids"`
		Devices map[string][]string `json:"devices"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatal(err)
	}
	if list.Type != "presence_list" || !slices.Equal(list.IDs, []uuid.UUID{visible}) || len(list.Devices) != 1 || !slices.Equal(list.Devices[visible.String()], []string{"desktop", "phone"}) || strings.Contains(string(raw), hidden.String()) || strings.Contains(string(raw), "Chrome") {
		t.Fatalf("incorrect visibility in %s", raw)
	}

	h.NotifyBlockState(viewer.UserID, visible, true, false)
	<-viewer.send // block_state
	expectDeviceUpdate(t, viewer, visible, "offline")
	h.NotifyBlockState(viewer.UserID, visible, false, false)
	<-viewer.send // block_state
	expectDeviceUpdate(t, viewer, visible, "online", "desktop", "phone")
}
