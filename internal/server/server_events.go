package server

import (
	"context"
	"encoding/json"
	"log"
	"time"

	"github.com/Stocist/discard/internal/database"
	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

// The invite code is a credential. Only send fields needed to render the server.
func serverEvent(kind string, srv *models.Server) map[string]any {
	return map[string]any{
		"type": kind,
		"server": map[string]any{
			"id": srv.ID, "name": srv.Name, "icon_path": srv.IconPath,
			"owner_id": srv.OwnerID, "created_at": srv.CreatedAt,
		},
	}
}

// Sidebar updates reach all of each member's sessions, including tabs viewing
// another channel or server. Chat subscriptions alone cannot reach these tabs.
func (s *Server) sendServerEvent(members []uuid.UUID, event map[string]any) {
	data, err := json.Marshal(event)
	if err != nil {
		log.Printf("marshal %s: %v", event["type"], err)
		return
	}
	for _, id := range members {
		s.hub.SendToUser(id, data)
	}
}

func (s *Server) notifyMembers(serverID uuid.UUID, event map[string]any) {
	// The write has committed. A disconnect by the writer should not cancel
	// delivery to everyone else.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	members, err := (&database.ServerMemberRepo{DB: s.db}).ListMemberIDs(ctx, serverID)
	if err != nil {
		log.Printf("list recipients for %s in %s: %v", event["type"], serverID, err)
		return
	}
	s.sendServerEvent(members, event)
}

func (s *Server) revokeChannel(channelID, userID uuid.UUID) {
	s.hub.RevokeChannel(channelID, userID)
	if s.voiceMgr != nil {
		s.voiceMgr.RevokeChannel(channelID, userID)
	}
}
