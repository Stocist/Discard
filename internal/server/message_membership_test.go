package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Stocist/discard/internal/auth"
	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

func TestFormerMemberCannotMutateOldChannel(t *testing.T) {
	for _, action := range []string{"read", "edit", "delete"} {
		t.Run(action, func(t *testing.T) {
			s, mock, _, _ := newTestServer(t)
			channel, server, user, message := uuid.New(), uuid.New(), uuid.New(), uuid.New()
			method, pathID, handler := http.MethodPut, message, s.handleEditMessage
			now := time.Now()
			if action == "read" {
				pathID, handler = channel, s.handleMarkRead
			} else {
				mock.ExpectQuery("FROM messages m").WithArgs(message).WillReturnRows(sqlmock.NewRows([]string{
					"id", "channel_id", "author_id", "content", "edited", "created_at", "updated_at", "username", "display_name", "avatar_path",
				}).AddRow(message, channel, user, "original", false, now, now, "writer", nil, nil))
				if action == "edit" {
					mock.ExpectQuery("FROM channels WHERE id").WithArgs(channel).WillReturnRows(
						sqlmock.NewRows([]string{"id", "server_id", "name", "topic", "type", "position", "created_at"}).
							AddRow(channel, server, "general", nil, "text", 0, now))
				} else {
					method, handler = http.MethodDelete, s.handleDeleteMessage
				}
			}
			mock.ExpectBegin()
			if action != "read" {
				mock.ExpectQuery("SELECT channel_id FROM messages").WithArgs(message, user).
					WillReturnRows(sqlmock.NewRows([]string{"channel_id"}).AddRow(channel))
			}
			mock.ExpectQuery("SELECT server_id FROM channels .*FOR KEY SHARE").WithArgs(channel).
				WillReturnRows(sqlmock.NewRows([]string{"server_id"}).AddRow(server))
			mock.ExpectQuery("SELECT user_id FROM server_members .*FOR KEY SHARE").WithArgs(server, user).
				WillReturnRows(sqlmock.NewRows([]string{"user_id"}))
			mock.ExpectRollback()
			req := httptest.NewRequest(method, "/", strings.NewReader(`{"content":"updated"}`))
			req.SetPathValue("id", pathID.String())
			req = req.WithContext(auth.ContextWithUser(req.Context(), &models.User{ID: user}))
			w := httptest.NewRecorder()
			handler(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("response = %d %s", w.Code, w.Body.String())
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
