package database

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

func addTestMember(t *testing.T, db *sql.DB, server uuid.UUID) uuid.UUID {
	t.Helper()
	user := &models.User{Username: "member-" + uuid.NewString()[:12], Status: "online"}
	if err := (&UserRepo{DB: db}).Create(t.Context(), user); err != nil {
		t.Fatal(err)
	}
	if err := (&ServerMemberRepo{DB: db}).AddMember(t.Context(), &models.ServerMember{ServerID: server, UserID: user.ID}); err != nil {
		t.Fatal(err)
	}
	return user.ID
}

// Wait for the operation on another DB connection to actually reach our lock.
// A fixed delay could let the test pass without exercising the race.
func waitForBlockedWrite(t *testing.T, ctx context.Context, tx *sql.Tx) {
	t.Helper()
	for {
		var waiting bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM pg_locks WHERE NOT granted AND pg_backend_pid() = ANY(pg_blocking_pids(pid))
		)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRevokedMemberCannotMutateChannel(t *testing.T) {
	db := openTestDB(t)
	_, server, channel := seedChannel(t, db)
	user := addTestMember(t, db, server)
	msg := postMessage(t, db, channel, user, "initial")
	repo := &MessageRepo{DB: db}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM server_members WHERE user_id=$1 AND server_id=$2", user, server); err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() {
		sent <- repo.Create(ctx, &models.Message{ChannelID: channel, AuthorID: user, Content: "late"})
	}()
	waitForBlockedWrite(t, ctx, tx)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; !errors.Is(err, ErrNotMember) {
		t.Fatalf("send during removal returned %v, expected ErrNotMember", err)
	}
	if _, err := repo.Update(ctx, msg.ID, user, "edit"); !errors.Is(err, ErrNotMember) {
		t.Fatalf("edit after removal returned %v", err)
	}
	if err := repo.Delete(ctx, msg.ID, user); !errors.Is(err, ErrNotMember) {
		t.Fatalf("delete after removal returned %v", err)
	}
	if err := (&ReadStateRepo{DB: db}).MarkRead(ctx, user, channel); !errors.Is(err, ErrNotMember) {
		t.Fatalf("mark read after removal returned %v", err)
	}
	if got, err := repo.GetByID(ctx, msg.ID); err != nil || got.Content != "initial" {
		t.Fatalf("original message changed: %v, %v", got, err)
	}
}

func TestDMWritesRequireMembershipAndKeepBlockedHistory(t *testing.T) {
	db := openTestDB(t)
	ctx := t.Context()
	owner, server, _ := seedChannel(t, db)
	peer := addTestMember(t, db, server)
	outsider := addTestMember(t, db, server)
	channel, _, err := (&DMMemberRepo{DB: db}).OpenDM(ctx, owner, peer)
	if err != nil {
		t.Fatal(err)
	}
	repo := &MessageRepo{DB: db}
	reads := &ReadStateRepo{DB: db}
	if err := repo.Create(ctx, &models.Message{ChannelID: channel.ID, AuthorID: outsider, Content: "outside"}); !errors.Is(err, ErrNotMember) {
		t.Fatalf("nonparticipant send returned %v", err)
	}
	if err := reads.MarkRead(ctx, outsider, channel.ID); !errors.Is(err, ErrNotMember) {
		t.Fatalf("nonparticipant read mark returned %v", err)
	}
	msg := postMessage(t, db, channel.ID, owner, "history")
	if err := (&BlockRepo{DB: db}).Block(ctx, peer, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Update(ctx, msg.ID, owner, "edit"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("edit during block returned %v", err)
	}
	if err := reads.MarkRead(ctx, owner, channel.ID); err != nil {
		t.Fatal(err)
	}
	if err := repo.Delete(ctx, msg.ID, owner); err != nil {
		t.Fatal(err)
	}
}

func TestLeaveRevokesConcurrentlyCreatedChannel(t *testing.T) {
	db := openTestDB(t)
	_, server, original := seedChannel(t, db)
	user := addTestMember(t, db, server)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var added uuid.UUID
	if err := tx.QueryRowContext(ctx, "INSERT INTO channels (server_id, name) VALUES ($1, 'pending') RETURNING id", server).Scan(&added); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var ids []uuid.UUID
	go func() {
		var err error
		ids, err = (&ServerMemberRepo{DB: db}).RemoveMember(ctx, user, server)
		done <- err
	}()
	waitForBlockedWrite(t, ctx, tx)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ids, added) || !slices.Contains(ids, original) {
		t.Fatalf("revocation set %v missed a channel", ids)
	}
}
