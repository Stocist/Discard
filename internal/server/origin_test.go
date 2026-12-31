package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	ws "github.com/Stocist/discard/internal/websocket"
	"github.com/google/uuid"
	gorillaWs "github.com/gorilla/websocket"
)

func TestOriginProtection(t *testing.T) {
	const host = "chat.example.ts.net:8443"
	const own = "https://" + host
	handler := protectBrowserRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		name, host, origin, site string
		want                     int
	}{
		{"serve TLS terminated upstream", host, own, "same-origin", 204},
		{"vite proxy to LAN backend", "127.0.0.1:5173", "https://127.0.0.1:5173", "", 204},
		{"direct localhost", "localhost:4000", "http://localhost:4000", "", 204},
		{"nonbrowser", host, "", "", 204},
		{"foreign", host, "https://unrelated.invalid", "", 403},
		{"different port", host, "https://chat.example.ts.net", "same-site", 403},
		{"mismatched origin with same-origin metadata", host, "https://unrelated.invalid", "same-origin", 403},
		{"foreign metadata only", host, "", "cross-site", 403},
		{"same-site is not same-origin", host, own, "same-site", 403},
		{"opaque", host, "null", "", 403},
		{"path in origin", host, own + "/path", "", 403},
		{"userinfo in origin", host, "https://user@" + host, "", 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{"POST", "PUT", "DELETE", "GET"} {
				path := "/api/servers"
				if method == "GET" {
					path = "/api/ws"
				}
				r := httptest.NewRequest(method, path, nil)
				r.Host = tc.host
				if tc.origin != "" {
					r.Header.Set("Origin", tc.origin)
				}
				if tc.site != "" {
					r.Header.Set("Sec-Fetch-Site", tc.site)
				}
				// The forwarding header is untrusted even on a loopback request.
				r.RemoteAddr = "127.0.0.1:43210"
				r.Header.Set("X-Forwarded-Host", "unrelated.invalid")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != tc.want {
					t.Errorf("%s %s = %d, want %d", method, path, w.Code, tc.want)
				}
			}
		})
	}
}

func TestCrossOriginRejectedBeforeAuthentication(t *testing.T) {
	t.Setenv("DISCARD_DEV", "true")
	srv, _, _, _ := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/servers", nil)
	req.Header.Set("Origin", "https://unrelated.invalid")
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST = %d", w.Code)
	}

	server := httptest.NewServer(srv.Router())
	defer server.Close()
	addr := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/ws"
	conn, resp, err := gorillaWs.DefaultDialer.Dial(addr, http.Header{"Origin": {"https://unrelated.invalid"}})
	if conn != nil {
		conn.Close()
	}
	if resp != nil {
		defer resp.Body.Close()
	}
	if err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected handshake rejection before auth, got response %v, err %v", resp, err)
	}
}

func TestSameOriginVoiceJoinRejectsTextChannelOverWebSocket(t *testing.T) {
	t.Setenv("DISCARD_DEV", "true")
	srv, mock, hub, _ := newTestServer(t)
	mock.MatchExpectationsInOrder(false) // Presence and channel checks run concurrently.
	go hub.Run()
	user, serverID, channelID := uuid.New(), uuid.New(), uuid.New()
	expectDevAuth(mock, "dev-local", user, "dev")
	mock.ExpectQuery("FROM user_blocks").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectQuery("FROM channels WHERE id").WithArgs(channelID).
		WillReturnRows(sqlmock.NewRows([]string{"id", "server_id", "name", "topic", "type", "position", "created_at"}).
			AddRow(channelID, serverID, "general", nil, "text", 0, time.Now()))
	srv.voiceMgr = &noVoiceCalls{}
	server := httptest.NewServer(srv.Router())
	defer server.Close()
	addr := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/ws"
	conn, _, err := gorillaWs.DefaultDialer.Dial(addr, http.Header{
		"Origin": {server.URL}, "Sec-Fetch-Site": {"same-origin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.WriteJSON(map[string]string{"type": "voice_join", "channel_id": channelID.String(), "call_id": "test"}); err != nil {
		t.Fatal(err)
	}
	if got := readEvent(t, conn, "error"); !strings.Contains(got, "not a member of this channel") {
		t.Fatalf("voice admission error = %s", got)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A rejected join should never reach the media manager.
type noVoiceCalls struct{ ws.VoiceHandler }

func TestVoiceOnlyInServerVoiceChannels(t *testing.T) {
	srv, mock, _, _ := newTestServer(t)
	userID, serverID, channelID := uuid.New(), uuid.New(), uuid.New()
	for _, tc := range []struct {
		name, kind   string
		server       *uuid.UUID
		member, want bool
	}{
		{"voice member", "voice", &serverID, true, true},
		{"former member", "voice", &serverID, false, false},
		{"text member", "text", &serverID, true, false},
		{"direct conversation", "dm", nil, true, false},
		{"unscoped voice", "voice", nil, true, false},
		{"deleted", "", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := sqlmock.NewRows([]string{"id", "server_id", "name", "topic", "type", "position", "created_at"})
			if tc.kind != "" {
				rows.AddRow(channelID, tc.server, "general", nil, tc.kind, 0, time.Now())
			}
			mock.ExpectQuery("FROM channels WHERE id").WithArgs(channelID).WillReturnRows(rows)
			if tc.server != nil && tc.kind == "voice" {
				mock.ExpectQuery("FROM server_members").WithArgs(userID, serverID).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(tc.member))
			}
			ok, err := srv.canJoinVoice(t.Context(), userID, channelID)
			if err != nil || ok != tc.want {
				t.Fatalf("got %t, %v, want %t", ok, err, tc.want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
