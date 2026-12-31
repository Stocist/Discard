package database

import (
	"context"
	"database/sql"

	"github.com/google/uuid"
)

// ReadStateRepo handles channel read state operations.
type ReadStateRepo struct {
	DB *sql.DB
}

// MarkRead derives the read position only after verifying membership.
func (r *ReadStateRepo) MarkRead(ctx context.Context, userID, channelID uuid.UUID) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := lockChannelMembership(ctx, tx, channelID, userID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO channel_read_state (user_id, channel_id, last_read_message_id, last_read_at)
		 VALUES ($1, $2, (SELECT id FROM messages WHERE channel_id = $2 ORDER BY created_at DESC LIMIT 1), NOW())
		 ON CONFLICT (user_id, channel_id) DO UPDATE
		 SET last_read_message_id = EXCLUDED.last_read_message_id, last_read_at = EXCLUDED.last_read_at`,
		userID, channelID,
	)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// GetUnreadCounts returns a map of channel_id -> unread count for all channels in a server.
//
// A channel with no read state counts every message. Otherwise messages newer
// than the last-read message count; if that message has since been deleted
// (or the channel was empty when it was marked read) the time of the read mark
// is used instead, so the channel does not get stuck at zero unread.
func (r *ReadStateRepo) GetUnreadCounts(ctx context.Context, userID, serverID uuid.UUID) (map[string]int, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT c.id, COUNT(m.id)
		 FROM channels c
		 LEFT JOIN channel_read_state rs ON rs.channel_id = c.id AND rs.user_id = $1
		 LEFT JOIN messages m ON m.channel_id = c.id
		   AND (rs.user_id IS NULL OR m.created_at > COALESCE(
		         (SELECT created_at FROM messages WHERE id = rs.last_read_message_id),
		         rs.last_read_at))
		 WHERE c.server_id = $2
		 GROUP BY c.id`,
		userID, serverID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var channelID uuid.UUID
		var count int
		if err := rows.Scan(&channelID, &count); err != nil {
			return nil, err
		}
		if count > 0 {
			counts[channelID.String()] = count
		}
	}
	return counts, rows.Err()
}
