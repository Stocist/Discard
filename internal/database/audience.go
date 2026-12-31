package database

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

// ListMemberIDs returns the audience for a server event without loading profiles.
func (r *ServerMemberRepo) ListMemberIDs(ctx context.Context, serverID uuid.UUID) ([]uuid.UUID, error) {
	return listMemberIDs(ctx, r.DB, "SELECT user_id FROM server_members WHERE server_id = $1", serverID)
}

// ListMemberIDs resolves a channel's audience in one query, regardless of the
// number of connected users or devices. Closed DMs have no sidebar to update.
func (r *ChannelRepo) ListMemberIDs(ctx context.Context, channelID uuid.UUID) ([]uuid.UUID, error) {
	return listMemberIDs(ctx, r.DB, `
		SELECT m.user_id FROM channels c JOIN server_members m ON m.server_id = c.server_id WHERE c.id=$1
		UNION ALL
		SELECT m.user_id FROM channels c JOIN dm_members m ON m.channel_id = c.id
		WHERE c.id=$1 AND c.server_id IS NULL AND NOT m.closed`, channelID)
}

func listMemberIDs(ctx context.Context, db *sql.DB, query string, id uuid.UUID) ([]uuid.UUID, error) {
	rows, err := db.QueryContext(ctx, query, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
