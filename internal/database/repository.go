package database

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

var (
	ErrNotMember      = errors.New("not a member of this channel")
	ErrBlocked        = errors.New("messaging is disabled for this conversation")
	ErrNoSharedServer = errors.New("users do not share a server")
)

// UserRepo handles user-related database operations.
type UserRepo struct {
	DB *sql.DB
}

// Create inserts a new user into the database.
// Implements auth.UserRepo.
func (r *UserRepo) Create(ctx context.Context, u *models.User) error {
	u.ID = uuid.New()
	now := time.Now()
	u.CreatedAt = now
	u.UpdatedAt = now
	_, err := r.DB.ExecContext(ctx,
		`INSERT INTO users (id, username, display_name, avatar_path, tailscale_id, password_hash, status, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		u.ID, u.Username, u.DisplayName, u.AvatarPath, u.TailscaleID, u.PasswordHash, u.Status, u.CreatedAt, u.UpdatedAt,
	)
	return err
}

func (r *UserRepo) GetByID(ctx context.Context, id uuid.UUID) (*models.User, error) {
	u := &models.User{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, username, display_name, avatar_path, tailscale_id, password_hash, status, created_at, updated_at
		 FROM users WHERE id = $1`, id,
	).Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarPath, &u.TailscaleID, &u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return u, nil
}

// GetByTailscaleID looks up a user by their Tailscale user profile identity.
// Implements auth.UserRepo.
func (r *UserRepo) GetByTailscaleID(ctx context.Context, tsID string) (*models.User, error) {
	u := &models.User{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, username, display_name, avatar_path, tailscale_id, password_hash, status, created_at, updated_at
		 FROM users WHERE tailscale_id = $1`, tsID,
	).Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarPath, &u.TailscaleID, &u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return u, nil
}

// DevAutoJoinServers adds a user to all existing servers (dev mode convenience).
func (r *UserRepo) DevAutoJoinServers(ctx context.Context, userID uuid.UUID) error {
	_, err := r.DB.ExecContext(ctx,
		`INSERT INTO server_members (user_id, server_id, joined_at)
		 SELECT $1, id, NOW() FROM servers
		 ON CONFLICT DO NOTHING`, userID,
	)
	return err
}

func (r *UserRepo) UpdateUserStatus(ctx context.Context, id uuid.UUID, status string) error {
	_, err := r.DB.ExecContext(ctx,
		`UPDATE users SET status = $1, updated_at = $2 WHERE id = $3`,
		status, time.Now(), id,
	)
	return err
}

func (r *UserRepo) UpdateProfile(ctx context.Context, id uuid.UUID, displayName *string, avatarPath *string) (*models.User, error) {
	u := &models.User{}
	err := r.DB.QueryRowContext(ctx,
		`UPDATE users SET display_name = COALESCE($2, display_name), avatar_path = COALESCE($3, avatar_path), updated_at = $4
		 WHERE id = $1
		 RETURNING id, username, display_name, avatar_path, tailscale_id, password_hash, status, created_at, updated_at`,
		id, displayName, avatarPath, time.Now(),
	).Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarPath, &u.TailscaleID, &u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return u, nil
}

// ServerRepo handles server-related database operations.
type ServerRepo struct {
	DB *sql.DB
}

func (r *ServerRepo) CreateServer(ctx context.Context, s *models.Server) error {
	s.ID = uuid.New()
	s.CreatedAt = time.Now()
	_, err := r.DB.ExecContext(ctx,
		`INSERT INTO servers (id, name, icon_path, owner_id, invite_code, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		s.ID, s.Name, s.IconPath, s.OwnerID, s.InviteCode, s.CreatedAt,
	)
	return err
}

func (r *ServerRepo) GetServerByID(ctx context.Context, id uuid.UUID) (*models.Server, error) {
	s := &models.Server{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, name, icon_path, owner_id, invite_code, created_at
		 FROM servers WHERE id = $1`, id,
	).Scan(&s.ID, &s.Name, &s.IconPath, &s.OwnerID, &s.InviteCode, &s.CreatedAt)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func (r *ServerRepo) ListUserServers(ctx context.Context, userID uuid.UUID) ([]models.Server, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT s.id, s.name, s.icon_path, s.owner_id, s.invite_code, s.created_at
		 FROM servers s
		 INNER JOIN server_members sm ON s.id = sm.server_id
		 WHERE sm.user_id = $1
		 ORDER BY s.name`, userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var servers []models.Server
	for rows.Next() {
		var s models.Server
		if err := rows.Scan(&s.ID, &s.Name, &s.IconPath, &s.OwnerID, &s.InviteCode, &s.CreatedAt); err != nil {
			return nil, err
		}
		servers = append(servers, s)
	}
	return servers, rows.Err()
}

func (r *ServerRepo) UpdateServer(ctx context.Context, id uuid.UUID, name string, iconPath *string) (*models.Server, error) {
	s := &models.Server{}
	err := r.DB.QueryRowContext(ctx,
		`UPDATE servers SET name = $1, icon_path = COALESCE($3, icon_path) WHERE id = $2
		 RETURNING id, name, icon_path, owner_id, invite_code, created_at`,
		name, id, iconPath,
	).Scan(&s.ID, &s.Name, &s.IconPath, &s.OwnerID, &s.InviteCode, &s.CreatedAt)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// removeWithChannels snapshots channel IDs and removes a server or a member
// in the same transaction. An INSERT into channels takes a key-share lock on
// the parent via its foreign key. Lock the parent first, then use a fresh
// snapshot so a channel created during departure cannot escape revocation.
func removeWithChannels(ctx context.Context, db *sql.DB, serverID uuid.UUID, query string, args ...any) ([]uuid.UUID, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var id uuid.UUID
	if err := tx.QueryRowContext(ctx, `SELECT id FROM servers WHERE id = $1 FOR UPDATE`, serverID).Scan(&id); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM channels WHERE server_id = $1`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var channels []uuid.UUID
	for rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		channels = append(channels, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, query, args...); err != nil {
		return nil, err
	}
	return channels, tx.Commit()
}

func (r *ServerRepo) DeleteServer(ctx context.Context, id uuid.UUID) ([]uuid.UUID, error) {
	return removeWithChannels(ctx, r.DB, id, `DELETE FROM servers WHERE id = $1`, id)
}

// ChannelRepo handles channel-related database operations.
type ChannelRepo struct {
	DB *sql.DB
}

func (r *ChannelRepo) CreateChannel(ctx context.Context, c *models.Channel) error {
	c.ID = uuid.New()
	c.CreatedAt = time.Now()
	_, err := r.DB.ExecContext(ctx,
		`INSERT INTO channels (id, server_id, name, topic, type, position, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		c.ID, c.ServerID, c.Name, c.Topic, c.Type, c.Position, c.CreatedAt,
	)
	return err
}

func (r *ChannelRepo) GetChannelByID(ctx context.Context, id uuid.UUID) (*models.Channel, error) {
	c := &models.Channel{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, server_id, name, topic, type, position, created_at
		 FROM channels WHERE id = $1`, id,
	).Scan(&c.ID, &c.ServerID, &c.Name, &c.Topic, &c.Type, &c.Position, &c.CreatedAt)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (r *ChannelRepo) UpdateChannel(ctx context.Context, channelID uuid.UUID, name string) (*models.Channel, error) {
	c := &models.Channel{}
	err := r.DB.QueryRowContext(ctx,
		`UPDATE channels SET name = $1 WHERE id = $2
		 RETURNING id, server_id, name, topic, type, position, created_at`,
		name, channelID,
	).Scan(&c.ID, &c.ServerID, &c.Name, &c.Topic, &c.Type, &c.Position, &c.CreatedAt)
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (r *ChannelRepo) DeleteChannel(ctx context.Context, channelID uuid.UUID) error {
	result, err := r.DB.ExecContext(ctx,
		`DELETE FROM channels WHERE id = $1`, channelID,
	)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *ChannelRepo) ListServerChannels(ctx context.Context, serverID uuid.UUID) ([]models.Channel, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT id, server_id, name, topic, type, position, created_at
		 FROM channels WHERE server_id = $1
		 ORDER BY position, created_at`, serverID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var channels []models.Channel
	for rows.Next() {
		var c models.Channel
		if err := rows.Scan(&c.ID, &c.ServerID, &c.Name, &c.Topic, &c.Type, &c.Position, &c.CreatedAt); err != nil {
			return nil, err
		}
		channels = append(channels, c)
	}
	return channels, rows.Err()
}

// ServerMemberRepo handles server membership operations.
type ServerMemberRepo struct {
	DB *sql.DB
}

func (r *ServerMemberRepo) AddMember(ctx context.Context, m *models.ServerMember) error {
	m.JoinedAt = time.Now()
	_, err := r.DB.ExecContext(ctx,
		`INSERT INTO server_members (user_id, server_id, nickname, joined_at)
		 VALUES ($1, $2, $3, $4)`,
		m.UserID, m.ServerID, m.Nickname, m.JoinedAt,
	)
	return err
}

func (r *ServerMemberRepo) RemoveMember(ctx context.Context, userID, serverID uuid.UUID) ([]uuid.UUID, error) {
	return removeWithChannels(ctx, r.DB, serverID,
		`DELETE FROM server_members WHERE user_id = $1 AND server_id = $2`,
		userID, serverID,
	)
}

func (r *ServerMemberRepo) ListMembers(ctx context.Context, serverID uuid.UUID) ([]models.ServerMember, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT sm.user_id, sm.server_id, sm.nickname, sm.joined_at, u.username, u.display_name, u.avatar_path
		 FROM server_members sm
		 JOIN users u ON u.id = sm.user_id
		 WHERE sm.server_id = $1
		 ORDER BY sm.joined_at`, serverID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []models.ServerMember
	for rows.Next() {
		var m models.ServerMember
		if err := rows.Scan(&m.UserID, &m.ServerID, &m.Nickname, &m.JoinedAt, &m.Username, &m.DisplayName, &m.AvatarURL); err != nil {
			return nil, err
		}
		members = append(members, m)
	}
	return members, rows.Err()
}

func (r *ServerMemberRepo) IsMember(ctx context.Context, userID, serverID uuid.UUID) (bool, error) {
	var exists bool
	err := r.DB.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM server_members WHERE user_id = $1 AND server_id = $2)`,
		userID, serverID,
	).Scan(&exists)
	return exists, err
}

// BlockRepo handles user block operations.
type BlockRepo struct {
	DB *sql.DB
}

func (r *BlockRepo) Block(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockUserPair(ctx, tx, blockerID, blockedID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx,
		`INSERT INTO user_blocks (blocker_id, blocked_id, created_at) VALUES ($1, $2, NOW())
		 ON CONFLICT DO NOTHING`,
		blockerID, blockedID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *BlockRepo) Unblock(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockUserPair(ctx, tx, blockerID, blockedID); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx,
		`DELETE FROM user_blocks WHERE blocker_id = $1 AND blocked_id = $2`,
		blockerID, blockedID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

func (r *BlockRepo) IsBlocked(ctx context.Context, userA, userB uuid.UUID) (bool, error) {
	var exists bool
	err := r.DB.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM user_blocks
			WHERE (blocker_id = $1 AND blocked_id = $2) OR (blocker_id = $2 AND blocked_id = $1)
		)`, userA, userB,
	).Scan(&exists)
	return exists, err
}

func (r *BlockRepo) HasBlocked(ctx context.Context, blockerID, blockedID uuid.UUID) (bool, error) {
	var exists bool
	err := r.DB.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM user_blocks WHERE blocker_id = $1 AND blocked_id = $2
		)`, blockerID, blockedID,
	).Scan(&exists)
	return exists, err
}

func (r *BlockRepo) ListBlocked(ctx context.Context, blockerID uuid.UUID) ([]models.User, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT u.id, u.username, u.display_name, u.avatar_path, u.tailscale_id, u.password_hash, u.status, u.created_at, u.updated_at
		 FROM user_blocks b
		 JOIN users u ON u.id = b.blocked_id
		 WHERE b.blocker_id = $1
		 ORDER BY b.created_at DESC`, blockerID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []models.User
	for rows.Next() {
		var u models.User
		if err := rows.Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarPath, &u.TailscaleID, &u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

func (r *ServerMemberRepo) ShareServer(ctx context.Context, userA, userB uuid.UUID) (bool, error) {
	var exists bool
	err := r.DB.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM server_members m1
			JOIN server_members m2 ON m1.server_id = m2.server_id
			WHERE m1.user_id = $1 AND m2.user_id = $2
		)`, userA, userB,
	).Scan(&exists)
	return exists, err
}

// UserRepo helper: look up a user by username.
func (r *UserRepo) GetByUsername(ctx context.Context, username string) (*models.User, error) {
	u := &models.User{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, username, display_name, avatar_path, tailscale_id, password_hash, status, created_at, updated_at
		 FROM users WHERE username = $1`, username,
	).Scan(&u.ID, &u.Username, &u.DisplayName, &u.AvatarPath, &u.TailscaleID, &u.PasswordHash, &u.Status, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (r *ServerRepo) UpdateInviteCode(ctx context.Context, id uuid.UUID, code string) (*models.Server, error) {
	s := &models.Server{}
	err := r.DB.QueryRowContext(ctx,
		`UPDATE servers SET invite_code = $1 WHERE id = $2
		 RETURNING id, name, icon_path, owner_id, invite_code, created_at`,
		code, id,
	).Scan(&s.ID, &s.Name, &s.IconPath, &s.OwnerID, &s.InviteCode, &s.CreatedAt)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// ServerRepo helper: look up a server by invite code.
func (r *ServerRepo) GetServerByInviteCode(ctx context.Context, code string) (*models.Server, error) {
	s := &models.Server{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT id, name, icon_path, owner_id, invite_code, created_at
		 FROM servers WHERE invite_code = $1`, code,
	).Scan(&s.ID, &s.Name, &s.IconPath, &s.OwnerID, &s.InviteCode, &s.CreatedAt)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// DMMemberRepo handles DM channel membership.
type DMMemberRepo struct {
	DB *sql.DB
}

func (r *DMMemberRepo) IsMember(ctx context.Context, channelID, userID uuid.UUID) (bool, error) {
	var exists bool
	err := r.DB.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM dm_members WHERE channel_id = $1 AND user_id = $2)`,
		channelID, userID,
	).Scan(&exists)
	return exists, err
}

// OpenDM reopens an existing conversation or atomically creates one while
// serialized with block and message operations for the same user pair.
func (r *DMMemberRepo) OpenDM(ctx context.Context, userA, userB uuid.UUID) (*models.Channel, bool, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if err := lockUserPair(ctx, tx, userA, userB); err != nil {
		return nil, false, err
	}

	c := &models.Channel{}
	err = tx.QueryRowContext(ctx,
		`SELECT c.id, c.server_id, c.name, c.topic, c.type, c.position, c.created_at
		 FROM channels c
		 JOIN dm_members m1 ON m1.channel_id = c.id
		 JOIN dm_members m2 ON m2.channel_id = c.id
		 WHERE c.server_id IS NULL AND m1.user_id = $1 AND m2.user_id = $2`,
		userA, userB,
	).Scan(&c.ID, &c.ServerID, &c.Name, &c.Topic, &c.Type, &c.Position, &c.CreatedAt)
	if err == nil {
		if _, err := tx.ExecContext(ctx,
			`UPDATE dm_members SET closed = false WHERE channel_id = $1 AND user_id = $2`, c.ID, userA,
		); err != nil {
			return nil, false, err
		}
		if err := tx.Commit(); err != nil {
			return nil, false, err
		}
		return c, false, nil
	}
	if err != sql.ErrNoRows {
		return nil, false, err
	}

	var blocked bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM user_blocks
			WHERE (blocker_id = $1 AND blocked_id = $2) OR (blocker_id = $2 AND blocked_id = $1)
		)`, userA, userB,
	).Scan(&blocked); err != nil {
		return nil, false, err
	}
	if blocked {
		return nil, false, ErrBlocked
	}

	var shared bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM server_members m1
			JOIN server_members m2 ON m1.server_id = m2.server_id
			WHERE m1.user_id = $1 AND m2.user_id = $2
		)`, userA, userB,
	).Scan(&shared); err != nil {
		return nil, false, err
	}
	if !shared {
		return nil, false, ErrNoSharedServer
	}

	c.ID = uuid.New()
	c.Type = "dm"
	c.CreatedAt = time.Now()
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO channels (id, server_id, name, topic, type, position, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		c.ID, c.ServerID, c.Name, c.Topic, c.Type, c.Position, c.CreatedAt,
	); err != nil {
		return nil, false, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO dm_members (channel_id, user_id, joined_at) VALUES ($1, $2, $3), ($1, $4, $3)`,
		c.ID, userA, c.CreatedAt, userB,
	); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return c, true, nil
}

func (r *DMMemberRepo) ListUserDMs(ctx context.Context, userID uuid.UUID) ([]models.DMChannelView, error) {
	rows, err := r.DB.QueryContext(ctx,
		`SELECT c.id, c.server_id, c.name, c.topic, c.type, c.position, c.created_at,
		        u.id, u.username, u.display_name, u.avatar_path, u.tailscale_id, u.password_hash, u.status, u.created_at, u.updated_at,
		        (SELECT MAX(m.created_at) FROM messages m WHERE m.channel_id = c.id),
		        NOT EXISTS(
		          SELECT 1 FROM user_blocks b
		          WHERE (b.blocker_id = $1 AND b.blocked_id = u.id)
		             OR (b.blocker_id = u.id AND b.blocked_id = $1)
		        )
		 FROM dm_members me
		 JOIN channels c ON c.id = me.channel_id
		 JOIN dm_members other ON other.channel_id = c.id AND other.user_id != $1
		 JOIN users u ON u.id = other.user_id
		 WHERE me.user_id = $1 AND me.closed = false AND c.server_id IS NULL
		 ORDER BY (SELECT MAX(m.created_at) FROM messages m WHERE m.channel_id = c.id) DESC NULLS LAST`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var views []models.DMChannelView
	for rows.Next() {
		var v models.DMChannelView
		if err := rows.Scan(
			&v.Channel.ID, &v.Channel.ServerID, &v.Channel.Name, &v.Channel.Topic, &v.Channel.Type, &v.Channel.Position, &v.Channel.CreatedAt,
			&v.OtherUser.ID, &v.OtherUser.Username, &v.OtherUser.DisplayName, &v.OtherUser.AvatarPath, &v.OtherUser.TailscaleID, &v.OtherUser.PasswordHash, &v.OtherUser.Status, &v.OtherUser.CreatedAt, &v.OtherUser.UpdatedAt,
			&v.LastMessageAt, &v.CanMessage,
		); err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, rows.Err()
}

func (r *DMMemberRepo) GetDMView(ctx context.Context, channelID, userID uuid.UUID) (*models.DMChannelView, error) {
	v := &models.DMChannelView{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT c.id, c.server_id, c.name, c.topic, c.type, c.position, c.created_at,
		        u.id, u.username, u.display_name, u.avatar_path, u.tailscale_id, u.password_hash, u.status, u.created_at, u.updated_at,
		        (SELECT MAX(m.created_at) FROM messages m WHERE m.channel_id = c.id),
		        NOT EXISTS(
		          SELECT 1 FROM user_blocks b
		          WHERE (b.blocker_id = $2 AND b.blocked_id = u.id)
		             OR (b.blocker_id = u.id AND b.blocked_id = $2)
		        )
		 FROM dm_members me
		 JOIN channels c ON c.id = me.channel_id
		 JOIN dm_members other ON other.channel_id = c.id AND other.user_id != $2
		 JOIN users u ON u.id = other.user_id
		 WHERE me.channel_id = $1 AND me.user_id = $2 AND c.server_id IS NULL`,
		channelID, userID,
	).Scan(
		&v.Channel.ID, &v.Channel.ServerID, &v.Channel.Name, &v.Channel.Topic, &v.Channel.Type, &v.Channel.Position, &v.Channel.CreatedAt,
		&v.OtherUser.ID, &v.OtherUser.Username, &v.OtherUser.DisplayName, &v.OtherUser.AvatarPath, &v.OtherUser.TailscaleID, &v.OtherUser.PasswordHash, &v.OtherUser.Status, &v.OtherUser.CreatedAt, &v.OtherUser.UpdatedAt,
		&v.LastMessageAt, &v.CanMessage,
	)
	if err != nil {
		return nil, err
	}
	return v, nil
}

func (r *DMMemberRepo) GetOtherUserID(ctx context.Context, channelID, userID uuid.UUID) (uuid.UUID, error) {
	var otherID uuid.UUID
	err := r.DB.QueryRowContext(ctx,
		`SELECT user_id FROM dm_members WHERE channel_id = $1 AND user_id != $2 LIMIT 1`,
		channelID, userID,
	).Scan(&otherID)
	return otherID, err
}

func (r *DMMemberRepo) CloseDM(ctx context.Context, channelID, userID uuid.UUID) error {
	_, err := r.DB.ExecContext(ctx,
		`UPDATE dm_members SET closed = true WHERE channel_id = $1 AND user_id = $2`,
		channelID, userID,
	)
	return err
}

// MessageRepo handles message-related database operations.
type MessageRepo struct {
	DB *sql.DB
}

func (r *MessageRepo) Create(ctx context.Context, m *models.Message) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockMessageWrite(ctx, tx, m.ChannelID, m.AuthorID); err != nil {
		return err
	}
	m.ID = uuid.New()
	now := time.Now()
	m.CreatedAt = now
	m.UpdatedAt = now
	err = tx.QueryRowContext(ctx,
		`WITH ins AS (
			INSERT INTO messages (id, channel_id, author_id, content, edited, created_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			RETURNING author_id
		)
		SELECT u.username, u.display_name, u.avatar_path FROM ins JOIN users u ON u.id = ins.author_id`,
		m.ID, m.ChannelID, m.AuthorID, m.Content, m.Edited, m.CreatedAt, m.UpdatedAt,
	).Scan(&m.AuthorUsername, &m.AuthorDisplayName, &m.AuthorAvatarURL)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (r *MessageRepo) GetByID(ctx context.Context, id uuid.UUID) (*models.Message, error) {
	m := &models.Message{}
	err := r.DB.QueryRowContext(ctx,
		`SELECT m.id, m.channel_id, m.author_id, m.content, m.edited, m.created_at, m.updated_at, u.username, u.display_name, u.avatar_path
		 FROM messages m
		 JOIN users u ON u.id = m.author_id
		 WHERE m.id = $1`, id,
	).Scan(&m.ID, &m.ChannelID, &m.AuthorID, &m.Content, &m.Edited, &m.CreatedAt, &m.UpdatedAt, &m.AuthorUsername, &m.AuthorDisplayName, &m.AuthorAvatarURL)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func (r *MessageRepo) Update(ctx context.Context, messageID, authorID uuid.UUID, content string) (*models.Message, error) {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var channelID uuid.UUID
	if err := tx.QueryRowContext(ctx,
		`SELECT channel_id FROM messages WHERE id = $1 AND author_id = $2`, messageID, authorID,
	).Scan(&channelID); err != nil {
		return nil, err
	}
	if err := lockMessageWrite(ctx, tx, channelID, authorID); err != nil {
		return nil, err
	}
	m := &models.Message{}
	err = tx.QueryRowContext(ctx,
		`WITH upd AS (
			UPDATE messages SET content = $1, edited = true, updated_at = $2
			WHERE id = $3 AND author_id = $4
			RETURNING id, channel_id, author_id, content, edited, created_at, updated_at
		)
		SELECT upd.id, upd.channel_id, upd.author_id, upd.content, upd.edited, upd.created_at, upd.updated_at, u.username, u.display_name, u.avatar_path
		FROM upd JOIN users u ON u.id = upd.author_id`,
		content, time.Now(), messageID, authorID,
	).Scan(&m.ID, &m.ChannelID, &m.AuthorID, &m.Content, &m.Edited, &m.CreatedAt, &m.UpdatedAt, &m.AuthorUsername, &m.AuthorDisplayName, &m.AuthorAvatarURL)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return m, nil
}

// lockChannelMembership pins the authorization row until commit. A departure
// that committed first wins, even if the API checked membership before upload.
// Closed DMs keep their membership, history and right to delete own messages.
func lockChannelMembership(ctx context.Context, tx *sql.Tx, channelID, userID uuid.UUID) (isDM bool, err error) {
	var serverID *uuid.UUID
	if err := tx.QueryRowContext(ctx, `SELECT server_id FROM channels WHERE id = $1 FOR KEY SHARE`, channelID).Scan(&serverID); err != nil {
		return false, err
	}
	var member uuid.UUID
	if serverID == nil {
		err = tx.QueryRowContext(ctx,
			`SELECT user_id FROM dm_members WHERE channel_id = $1 AND user_id = $2 FOR KEY SHARE`,
			channelID, userID).Scan(&member)
	} else {
		err = tx.QueryRowContext(ctx,
			`SELECT user_id FROM server_members WHERE server_id = $1 AND user_id = $2 FOR KEY SHARE`,
			*serverID, userID).Scan(&member)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrNotMember
	}
	return serverID == nil, err
}

func lockMessageWrite(ctx context.Context, tx *sql.Tx, channelID, userID uuid.UUID) error {
	isDM, err := lockChannelMembership(ctx, tx, channelID, userID)
	if err != nil || !isDM {
		return err
	}
	var otherID uuid.UUID
	if err := tx.QueryRowContext(ctx,
		`SELECT user_id FROM dm_members WHERE channel_id = $1 AND user_id != $2 LIMIT 1`,
		channelID, userID,
	).Scan(&otherID); err != nil {
		return err
	}
	if err := lockUserPair(ctx, tx, userID, otherID); err != nil {
		return err
	}
	var blocked bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS(
			SELECT 1 FROM user_blocks
			WHERE (blocker_id = $1 AND blocked_id = $2) OR (blocker_id = $2 AND blocked_id = $1)
		)`, userID, otherID,
	).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrBlocked
	}
	return nil
}

func lockUserPair(ctx context.Context, tx *sql.Tx, userA, userB uuid.UUID) error {
	rows, err := tx.QueryContext(ctx,
		`SELECT id FROM users WHERE id = $1 OR id = $2 ORDER BY id FOR UPDATE`, userA, userB,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return err
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if count != 2 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *MessageRepo) Delete(ctx context.Context, messageID, authorID uuid.UUID) error {
	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var channelID uuid.UUID
	if err := tx.QueryRowContext(ctx,
		`SELECT channel_id FROM messages WHERE id = $1 AND author_id = $2`, messageID, authorID,
	).Scan(&channelID); err != nil {
		return err
	}
	if _, err := lockChannelMembership(ctx, tx, channelID, authorID); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx,
		`DELETE FROM messages WHERE id = $1 AND author_id = $2`,
		messageID, authorID,
	)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return sql.ErrNoRows
	}
	return tx.Commit()
}

func (r *MessageRepo) ListByChannel(ctx context.Context, channelID uuid.UUID, before *uuid.UUID, limit int) ([]models.Message, error) {
	var rows *sql.Rows
	var err error

	if before != nil {
		rows, err = r.DB.QueryContext(ctx,
			`SELECT m.id, m.channel_id, m.author_id, m.content, m.edited, m.created_at, m.updated_at, u.username, u.display_name, u.avatar_path
			 FROM messages m
			 JOIN users u ON u.id = m.author_id
			 WHERE m.channel_id = $1
			   AND m.created_at < (SELECT created_at FROM messages WHERE id = $2)
			 ORDER BY m.created_at DESC
			 LIMIT $3`, channelID, *before, limit,
		)
	} else {
		rows, err = r.DB.QueryContext(ctx,
			`SELECT m.id, m.channel_id, m.author_id, m.content, m.edited, m.created_at, m.updated_at, u.username, u.display_name, u.avatar_path
			 FROM messages m
			 JOIN users u ON u.id = m.author_id
			 WHERE m.channel_id = $1
			 ORDER BY m.created_at DESC
			 LIMIT $2`, channelID, limit,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var messages []models.Message
	for rows.Next() {
		var m models.Message
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.AuthorID, &m.Content, &m.Edited, &m.CreatedAt, &m.UpdatedAt, &m.AuthorUsername, &m.AuthorDisplayName, &m.AuthorAvatarURL); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, rows.Err()
}
