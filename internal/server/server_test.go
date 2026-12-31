package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	gorillaWs "github.com/gorilla/websocket"

	ws "github.com/Stocist/discard/internal/websocket"
)

// newTestServer builds a Server with routes installed, a mock database and a
// temporary upload directory.
func newTestServer(t *testing.T) (*Server, sqlmock.Sqlmock, *ws.Hub, string) {
	t.Helper()
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	uploadDir := t.TempDir()
	t.Setenv("UPLOAD_DIR", uploadDir)
	hub := ws.NewHub()
	srv := NewServer(db, hub, nil, "test-turn-secret")
	srv.SetupRoutes()
	return srv, mock, hub, uploadDir
}

// A signed-in user can only fetch a file associated with an accessible resource.
func TestUploadsDoesNotListDirectories(t *testing.T) {
	t.Setenv("DISCARD_DEV", "true")
	srv, mock, _, uploadDir := newTestServer(t)
	userID := uuid.New()
	allow := func(path string, allowed bool) {
		expectDevAuth(mock, "dev-local", userID, "alice")
		mock.ExpectQuery("SELECT EXISTS").WithArgs(userID, path).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(allowed))
	}

	relDir := filepath.Join("attachments", "2026", "12")
	if err := os.MkdirAll(filepath.Join(uploadDir, relDir), 0o755); err != nil {
		t.Fatal(err)
	}
	const fileName = "0b54e0a2-7c53-4c0e-9d6c-1f2f3a4b5c6d.txt"
	if err := os.WriteFile(filepath.Join(uploadDir, relDir, fileName), []byte("private attachment"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, dir := range []string{"/uploads/", "/uploads/attachments/", "/uploads/attachments/2026/12/"} {
		expectDevAuth(mock, "dev-local", userID, "alice")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, dir, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", dir, rec.Code)
		}
		if body := rec.Body.String(); strings.Contains(body, "attachments") || strings.Contains(body, fileName) {
			t.Errorf("GET %s: response lists directory contents: %q", dir, body)
		}
	}

	allow(relDir, false)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/attachments/2026/12", nil))
	if rec.Code == http.StatusOK || strings.Contains(rec.Body.String(), fileName) {
		t.Errorf("GET directory without slash: status = %d, body = %q", rec.Code, rec.Body.String())
	}

	allow(filepath.Join(relDir, fileName), false)
	rec = httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/attachments/2026/12/"+fileName, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("nonmember got %d", rec.Code)
	}
	allow(filepath.Join(relDir, fileName), true)
	rec = httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/uploads/attachments/2026/12/"+fileName, nil))
	if rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Error("private file was cacheable")
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || rec.Body.String() != "private attachment" {
		t.Fatalf("GET file: status = %d, body = %q", rec.Code, rec.Body.String())
	}
}

var userColumns = []string{"id", "username", "display_name", "avatar_path", "tailscale_id", "password_hash", "status", "created_at", "updated_at"}
var serverColumns = []string{"id", "name", "icon_path", "owner_id", "invite_code", "created_at"}

// expectDevAuth queues the queries the dev-mode auth middleware runs for one request.
func expectDevAuth(mock sqlmock.Sqlmock, tailscaleID string, userID uuid.UUID, username string) {
	mock.ExpectQuery("FROM users WHERE tailscale_id").WithArgs(tailscaleID).
		WillReturnRows(sqlmock.NewRows(userColumns).
			AddRow(userID, username, username, nil, tailscaleID, nil, "online", time.Now(), time.Now()))
	mock.ExpectExec("INSERT INTO server_members").WithArgs(userID).
		WillReturnResult(sqlmock.NewResult(0, 0))
}

// Server updates should only carry the fields needed to render the sidebar.
func TestServerUpdateBroadcastOmitsInviteCode(t *testing.T) {
	t.Setenv("DISCARD_DEV", "true")
	srv, mock, hub, _ := newTestServer(t)
	mock.MatchExpectationsInOrder(false)
	go hub.Run()

	ownerID, memberID, serverID := uuid.New(), uuid.New(), uuid.New()
	const inviteCode = "s3cr3tinvitec0de"
	// The member's WebSocket: auth, then the presence broadcast when it connects.
	expectDevAuth(mock, "dev-local-1", memberID, "alice")
	mock.ExpectQuery("FROM user_blocks").
		WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	// The owner's PUT: auth, ownership lookup, update.
	expectDevAuth(mock, "dev-local", ownerID, "dev")
	mock.ExpectQuery("FROM servers WHERE id").WithArgs(serverID).
		WillReturnRows(sqlmock.NewRows(serverColumns).AddRow(serverID, "Old name", nil, ownerID, inviteCode, time.Now()))
	mock.ExpectQuery("UPDATE servers SET name").
		WillReturnRows(sqlmock.NewRows(serverColumns).AddRow(serverID, "New name", nil, ownerID, inviteCode, time.Now()))
	expectMemberIDs(mock, serverID, ownerID, memberID)

	httpServer := httptest.NewServer(srv.Router())
	defer httpServer.Close()

	// Another server member is online.
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/api/ws"
	conn, _, err := gorillaWs.DefaultDialer.Dial(wsURL, http.Header{"Cookie": {"dev_user=1"}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	// Round-trip one frame so the connection is known to be registered with the hub.
	if err := conn.WriteJSON(map[string]string{"type": "subscribe", "channel_id": "not-a-uuid"}); err != nil {
		t.Fatal(err)
	}
	readEvent(t, conn, "error")

	// The owner renames the server.
	req, _ := http.NewRequest(http.MethodPut, httpServer.URL+"/api/servers/"+serverID.String(), strings.NewReader(`{"name":"New name"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "dev_user=0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT status = %d, body = %s", resp.StatusCode, body)
	}
	// The owner's own response still carries the code (the settings dialog shows it).
	if !strings.Contains(string(body), inviteCode) {
		t.Fatalf("owner response lost the invite code: %s", body)
	}

	event := readEvent(t, conn, "server_update")
	if strings.Contains(event, inviteCode) || strings.Contains(event, "invite_code") {
		t.Fatalf("server_update broadcast leaks the invite code: %s", event)
	}
	if !strings.Contains(event, "New name") {
		t.Fatalf("server_update broadcast lost the new name: %s", event)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// readEvent returns the next WebSocket frame of the wanted type, skipping others
// (presence updates, for example).
func readEvent(t *testing.T, conn *gorillaWs.Conn, wantType string) string {
	t.Helper()
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waiting for %q event: %v", wantType, err)
		}
		var event struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == wantType {
			return string(raw)
		}
	}
}
