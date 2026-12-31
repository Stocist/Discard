package database

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

// CanReadUpload uses current membership, so removing a member or deleting
// the parent message also revokes a previously copied attachment URL.
func CanReadUpload(ctx context.Context, db *sql.DB, userID uuid.UUID, name string) (bool, error) {
	var ok bool
	err := db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM attachments a
			JOIN messages m ON m.id = a.message_id
			JOIN channels c ON c.id = m.channel_id
			WHERE a.file_path = $2 AND (
				EXISTS (SELECT 1 FROM server_members sm WHERE sm.server_id = c.server_id AND sm.user_id = $1)
				OR (c.server_id IS NULL AND EXISTS (
					SELECT 1 FROM dm_members dm WHERE dm.channel_id = c.id AND dm.user_id = $1))
			)
			UNION ALL
			SELECT 1 FROM servers s JOIN server_members sm ON sm.server_id = s.id
			WHERE s.icon_path = $2 AND sm.user_id = $1
			UNION ALL
			SELECT 1 FROM users u WHERE u.avatar_path = $2 AND (
				u.id = $1 OR EXISTS (
					SELECT 1 FROM server_members a JOIN server_members b USING (server_id)
					WHERE a.user_id = $1 AND b.user_id = u.id)
				OR EXISTS (
					SELECT 1 FROM dm_members a JOIN dm_members b USING (channel_id)
					WHERE a.user_id = $1 AND b.user_id = u.id)
			)
		)`, userID, name).Scan(&ok)
	return ok, err
}
