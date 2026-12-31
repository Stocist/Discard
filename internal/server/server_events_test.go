package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	gorilla "github.com/gorilla/websocket"

	"github.com/Stocist/discard/internal/auth"
	"github.com/Stocist/discard/internal/models"
	ws "github.com/Stocist/discard/internal/websocket"
)

func expectMemberIDs(mock sqlmock.Sqlmock, serverID uuid.UUID, ids ...uuid.UUID) {
	rows := sqlmock.NewRows([]string{"user_id"})
	for _, id := range ids {
		rows.AddRow(id)
	}
	mock.ExpectQuery("SELECT user_id FROM server_members WHERE server_id").WithArgs(serverID).WillReturnRows(rows)
}

type revocationRecorder struct {
	ws.VoiceHandler
	calls [][2]uuid.UUID
}

func (r *revocationRecorder) RevokeChannel(channelID, userID uuid.UUID) {
	r.calls = append(r.calls, [2]uuid.UUID{channelID, userID})
}

// Exercise the HTTP mutation handlers through the real socket hub. Two
// sessions share one account, a third belongs to a member and the last
// belongs to a nonmember. None subscribes to a particular text channel.
func TestServerEventsReachAllAndOnlyMemberSessions(t *testing.T) {
	srv, mock, hub, _ := newTestServer(t)
	hub.SetPresenceVisibilityChecker(nil)
	go hub.Run()

	owner, member, outsider := uuid.New(), uuid.New(), uuid.New()
	users := []uuid.UUID{owner, owner, member, outsider}
	testServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := uuid.MustParse(r.URL.Query().Get("id"))
		srv.handleWebSocket(w, r.WithContext(auth.ContextWithUser(r.Context(), &models.User{ID: id})))
	}))
	defer testServer.Close()
	var sockets []*gorilla.Conn
	for _, user := range users {
		conn, _, err := gorilla.DefaultDialer.Dial("ws"+strings.TrimPrefix(testServer.URL, "http")+"?id="+user.String(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		sockets = append(sockets, conn)
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if err := conn.WriteJSON(map[string]string{"type": "subscribe", "channel_id": "invalid"}); err != nil {
			t.Fatal(err)
		}
		readEvent(t, conn, "error")
	}

	voice := &revocationRecorder{}
	srv.voiceMgr = voice
	var serverID, channelID uuid.UUID
	request := func(handler http.HandlerFunc, user uuid.UUID, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.SetPathValue("id", serverID.String())
		req.SetPathValue("channelId", channelID.String())
		req = req.WithContext(auth.ContextWithUser(req.Context(), &models.User{ID: user, Username: "member"}))
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code != status {
			t.Fatalf("got %d, want %d: %s", w.Code, status, w.Body.String())
		}
		return w.Body.Bytes()
	}
	expect := func(ownerEvents, memberEvents []string) {
		t.Helper()
		// A marker after each mutation catches extra frames, including
		// forbidden deliveries, without relying on sleeps or quiet periods.
		hub.BroadcastAll([]byte(`{"type":"end"}`))
		for i, conn := range sockets {
			var got, want []string
			switch users[i] {
			case owner:
				want = ownerEvents
			case member:
				want = memberEvents
			}
			for {
				var event struct {
					Type      string          `json:"type"`
					ServerID  uuid.UUID       `json:"server_id"`
					ChannelID uuid.UUID       `json:"channel_id"`
					UserID    uuid.UUID       `json:"user_id"`
					Server    *models.Server  `json:"server"`
					Channel   *models.Channel `json:"channel"`
				}
				if err := conn.ReadJSON(&event); err != nil {
					t.Fatal(err)
				}
				switch event.Type {
				case "end":
				case "presence_update":
					continue
				default:
					got = append(got, event.Type)
					switch event.Type {
					case "server_create":
						if event.Server == nil || event.Server.ID != serverID || event.Server.InviteCode != nil {
							t.Fatalf("bad server_create: %+v", event)
						}
					case "channel_create", "channel_update":
						if event.Channel == nil || event.Channel.ID != channelID || event.Channel.ServerID == nil || *event.Channel.ServerID != serverID {
							t.Fatalf("bad channel event: %+v", event)
						}
					case "channel_delete":
						if event.ChannelID != channelID || event.ServerID != serverID {
							t.Fatalf("bad channel_delete: %+v", event)
						}
					case "member_left":
						if event.UserID != member || event.ServerID != serverID {
							t.Fatalf("bad member_left: %+v", event)
						}
					}
					continue
				}
				break
			}
			if !slices.Equal(got, want) {
				t.Fatalf("session %d received %v, want %v", i, got, want)
			}
		}
	}
	mock.ExpectExec("INSERT INTO servers").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO server_members").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectExec("INSERT INTO channels").WillReturnResult(sqlmock.NewResult(0, 1))
	var server models.Server
	if err := json.Unmarshal(request(srv.handleCreateServer, owner, `{"name":"Team"}`, 201), &server); err != nil {
		t.Fatal(err)
	}
	serverID = server.ID
	expect([]string{"server_create"}, nil)

	serverRow := func() *sqlmock.Rows {
		return sqlmock.NewRows(serverColumns).AddRow(serverID, "Team", nil, owner, "secret", time.Now())
	}
	expectServer := func() { mock.ExpectQuery("FROM servers WHERE id").WithArgs(serverID).WillReturnRows(serverRow()) }
	mock.ExpectQuery("FROM servers WHERE invite_code").WithArgs("secret").WillReturnRows(serverRow())
	mock.ExpectQuery("SELECT EXISTS").WithArgs(member, serverID).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	mock.ExpectExec("INSERT INTO server_members").WillReturnResult(sqlmock.NewResult(0, 1))
	expectMemberIDs(mock, serverID, owner, member)
	request(srv.handleJoinServer, member, `{"invite_code":"secret"}`, 201)
	expect([]string{"member_joined"}, []string{"server_create", "member_joined"})

	expectServer()
	mock.ExpectExec("INSERT INTO channels").WillReturnResult(sqlmock.NewResult(0, 1))
	expectMemberIDs(mock, serverID, owner, member)
	var channel models.Channel
	if err := json.Unmarshal(request(srv.handleCreateChannel, owner, `{"name":"Lobby","type":"voice"}`, 201), &channel); err != nil {
		t.Fatal(err)
	}
	channelID = channel.ID
	expect([]string{"channel_create"}, []string{"channel_create"})

	channelRow := func(name string) *sqlmock.Rows {
		return sqlmock.NewRows([]string{"id", "server_id", "name", "topic", "type", "position", "created_at"}).AddRow(channelID, serverID, name, nil, "voice", 0, time.Now())
	}
	expectServer()
	mock.ExpectQuery("FROM channels WHERE id").WithArgs(channelID).WillReturnRows(channelRow("Lobby"))
	mock.ExpectQuery("UPDATE channels SET name").WithArgs("New", channelID).WillReturnRows(channelRow("New"))
	expectMemberIDs(mock, serverID, owner, member)
	request(srv.handleUpdateChannel, owner, `{"name":"New"}`, 200)
	expect([]string{"channel_update"}, []string{"channel_update"})

	expectServer()
	expectMemberIDs(mock, serverID, owner, member)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id FROM servers WHERE id = .1 FOR UPDATE").WithArgs(serverID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(serverID))
	mock.ExpectQuery("SELECT id FROM channels WHERE server_id").WithArgs(serverID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(channelID))
	mock.ExpectExec("DELETE FROM server_members").WithArgs(member, serverID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	request(srv.handleLeaveServer, member, "", 204)
	expect([]string{"member_left"}, []string{"member_left"})

	expectServer()
	mock.ExpectQuery("FROM channels WHERE id").WithArgs(channelID).WillReturnRows(channelRow("New"))
	mock.ExpectExec("DELETE FROM channels").WithArgs(channelID).WillReturnResult(sqlmock.NewResult(0, 1))
	expectMemberIDs(mock, serverID, owner)
	request(srv.handleDeleteChannel, owner, "", 204)
	expect([]string{"channel_delete"}, nil)

	deletedChannel := channelID
	channelID = uuid.New()
	expectServer()
	expectMemberIDs(mock, serverID, owner)
	mock.ExpectBegin()
	mock.ExpectQuery("SELECT id FROM servers WHERE id = .1 FOR UPDATE").WithArgs(serverID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(serverID))
	mock.ExpectQuery("SELECT id FROM channels WHERE server_id").WithArgs(serverID).WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(channelID))
	mock.ExpectExec("DELETE FROM servers").WithArgs(serverID).WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()
	request(srv.handleDeleteServer, owner, "", 204)
	expect([]string{"server_delete"}, nil)
	want := [][2]uuid.UUID{{deletedChannel, member}, {deletedChannel, uuid.Nil}, {channelID, uuid.Nil}}
	if !slices.Equal(voice.calls, want) {
		t.Errorf("revocations %v, want %v", voice.calls, want)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
