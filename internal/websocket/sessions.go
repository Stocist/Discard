package websocket

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// DeviceLabel is intentionally coarse. Never send the raw User-Agent or use
// this label to infer that two tabs belong to the same device.
func DeviceLabel(userAgent string) string {
	ua := strings.ToLower(userAgent)
	browser := "Browser"
	switch {
	case strings.Contains(ua, "edg/"), strings.Contains(ua, "edga/"), strings.Contains(ua, "edgios/"):
		browser = "Edge"
	case strings.Contains(ua, "firefox/"), strings.Contains(ua, "fxios/"):
		browser = "Firefox"
	case strings.Contains(ua, "chrome/"), strings.Contains(ua, "crios/"):
		browser = "Chrome"
	case strings.Contains(ua, "safari/"):
		browser = "Safari"
	}
	switch {
	case strings.Contains(ua, "ipad"), strings.Contains(ua, "macintosh") && strings.Contains(ua, "mobile/"):
		return browser + " on iPad"
	case strings.Contains(ua, "iphone"), strings.Contains(ua, "ipod"):
		return browser + " on iPhone"
	case strings.Contains(ua, "windows phone"):
		return browser + " on Windows Phone"
	case strings.Contains(ua, "android"):
		if strings.Contains(ua, "tablet") || !strings.Contains(ua, "mobile") && strings.Contains(ua, "safari/") {
			return browser + " on Android tablet"
		}
		return browser + " on Android"
	case strings.Contains(ua, "mobile"):
		return browser + " on mobile"
	case strings.Contains(ua, "windows"):
		return browser + " on Windows"
	case strings.Contains(ua, "macintosh"), strings.Contains(ua, "mac os x"):
		return browser + " on macOS"
	case strings.Contains(ua, "linux"):
		return browser + " on Linux"
	default:
		return browser
	}
}

// Only this coarse category may be shared outside the account. The browser
// can mask its platform, so the category is a display hint only.
func deviceKind(label string) string {
	switch {
	case strings.HasSuffix(label, " on iPad"), strings.HasSuffix(label, " on Android tablet"):
		return "tablet"
	case strings.HasSuffix(label, " on iPhone"), strings.HasSuffix(label, " on Android"),
		strings.HasSuffix(label, " on Windows Phone"), strings.HasSuffix(label, " on mobile"):
		return "phone"
	default:
		return "desktop"
	}
}

// IdentifySession attaches a document's private identity once. A reconnect
// retains its public display ID, even when the old socket has already gone.
// The generated ID is a label only, never authority to act on a call.
func (h *Hub) IdentifySession(c *Client, instanceID string) bool {
	instance, err := uuid.Parse(instanceID)
	if err != nil || instance == uuid.Nil {
		return false
	}
	instanceID = instance.String()

	h.mu.Lock()
	if _, ok := h.allClients[c]; !ok || (c.instanceID != "" && c.instanceID != instanceID) {
		h.mu.Unlock()
		return false
	}
	var retired *Client
	for other := range h.allClients {
		if other != c && other.UserID == c.UserID && other.instanceID == instanceID {
			// A delayed hello on the old socket must not reclaim the tab.
			retired = other
			if other.generation > c.generation {
				retired = c
			}
			break
		}
	}
	if retired != c {
		c.instanceID = instanceID
		c.sessionID = uuid.NewSHA1(h.sessionNamespace, append(c.UserID[:], instance[:]...)).String()
	}
	var devicesChanged bool
	if retired != nil {
		h.removeClientLocked(retired)
		delete(h.allClients, retired)
		_, devicesChanged = h.presence.update(retired.UserID, retired, false)
		retired.callMu.Lock()
		retired.inVoiceCall, retired.voiceCallID = false, ""
		retired.callMu.Unlock()
	}
	h.mu.Unlock()

	if retired != nil && retired.conn != nil {
		// A replaced tab resumes its existing call on the new socket.
		// Closing the stale transport must never end the media session.
		retired.conn.Close()
	}
	if devicesChanged {
		h.broadcastPresence(c.UserID)
	}
	if retired == c {
		return false
	}
	h.NotifySessions(c.UserID)
	return true
}

func (h *Hub) SessionID(c *Client) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if _, ok := h.allClients[c]; !ok {
		return ""
	}
	return c.sessionID
}

type sessionView struct {
	ID     string `json:"id"`
	Device string `json:"device"`
	Kind   string `json:"kind"`
	client *Client
}

// Serialize snapshots per account. If a call or socket changes while fetching
// the current call, run another pass so an old snapshot cannot win the race.
func (h *Hub) NotifySessions(userID uuid.UUID) {
	h.mu.Lock()
	if _, busy := h.sessionUpdates[userID]; busy {
		h.sessionUpdates[userID] = true
		h.mu.Unlock()
		return
	}
	for {
		h.sessionUpdates[userID] = false
		var sessions []sessionView
		var voice VoiceHandler
		for c := range h.allClients {
			if c.UserID == userID && c.sessionID != "" {
				sessions = append(sessions, sessionView{ID: c.sessionID, Device: c.Device, Kind: deviceKind(c.Device), client: c})
				if c.OnVoice != nil {
					voice = c.OnVoice
				}
			}
		}
		h.mu.Unlock()

		slices.SortFunc(sessions, func(a, b sessionView) int { return strings.Compare(a.ID, b.ID) })
		var active *ActiveCall
		if voice != nil {
			if call, ok := voice.CurrentCall(userID); ok {
				active = &call
			}
		}
		for _, session := range sessions {
			data, _ := json.Marshal(struct {
				Type     string        `json:"type"`
				SelfID   string        `json:"self_id"`
				Sessions []sessionView `json:"sessions"`
				Voice    *ActiveCall   `json:"voice,omitempty"`
			}{"session_list", session.ID, sessions, active})
			h.SendToClient(session.client, data)
		}

		h.mu.Lock()
		if !h.sessionUpdates[userID] {
			delete(h.sessionUpdates, userID)
			h.mu.Unlock()
			return
		}
	}
}
