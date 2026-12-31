package database

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/Stocist/discard/internal/models"
	"github.com/google/uuid"
)

// openTestDB connects to a real PostgreSQL database for tests that exercise
// SQL which a mock cannot evaluate. Point DISCARD_TEST_DATABASE_URL at a
// throwaway database (the schema is migrated into it); without it these tests
// are skipped.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("DISCARD_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("DISCARD_TEST_DATABASE_URL is not set")
	}
	db, err := Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Migrate(db); err != nil {
		t.Fatal(err)
	}
	return db
}

// seedChannel creates a user, a server owned by that user and a text channel in it.
func seedChannel(t *testing.T, db *sql.DB) (userID, serverID, channelID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	user := &models.User{Username: "u-" + uuid.NewString()[:13], Status: "online"}
	if err := (&UserRepo{DB: db}).Create(ctx, user); err != nil {
		t.Fatal(err)
	}
	server := &models.Server{Name: "integration", OwnerID: user.ID}
	if err := (&ServerRepo{DB: db}).CreateServer(ctx, server); err != nil {
		t.Fatal(err)
	}
	if err := (&ServerMemberRepo{DB: db}).AddMember(ctx, &models.ServerMember{UserID: user.ID, ServerID: server.ID}); err != nil {
		t.Fatal(err)
	}
	name := "general"
	channel := &models.Channel{ServerID: &server.ID, Name: &name, Type: "text"}
	if err := (&ChannelRepo{DB: db}).CreateChannel(ctx, channel); err != nil {
		t.Fatal(err)
	}
	return user.ID, server.ID, channel.ID
}

func postMessage(t *testing.T, db *sql.DB, channelID, authorID uuid.UUID, content string) *models.Message {
	t.Helper()
	msg := &models.Message{ChannelID: channelID, AuthorID: authorID, Content: content}
	if err := (&MessageRepo{DB: db}).Create(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

// The read position is stored as "the last message I saw". If that message is
// later deleted (someone fixes a typo by deleting and reposting), messages
// posted afterwards must still count as unread.
func TestUnreadCountsSurviveDeletedLastReadMessage(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	userID, serverID, channelID := seedChannel(t, db)
	readState := &ReadStateRepo{DB: db}

	seen := postMessage(t, db, channelID, userID, "helo")
	if err := readState.MarkRead(ctx, userID, channelID); err != nil {
		t.Fatal(err)
	}
	counts, err := readState.GetUnreadCounts(ctx, userID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	if got := counts[channelID.String()]; got != 0 {
		t.Fatalf("unread right after marking read = %d, want 0", got)
	}

	if err := (&MessageRepo{DB: db}).Delete(ctx, seen.ID, userID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond) // keep the repost strictly after the read mark
	postMessage(t, db, channelID, userID, "hello")

	counts, err = readState.GetUnreadCounts(ctx, userID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	if got := counts[channelID.String()]; got != 1 {
		t.Fatalf("unread after the last-read message was deleted and a new one posted = %d, want 1", got)
	}
}

// A channel that was never opened counts every message, and one that was read
// to the end counts none; guard both while changing the query above.
func TestUnreadCountsBaseline(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	userID, serverID, channelID := seedChannel(t, db)
	readState := &ReadStateRepo{DB: db}

	postMessage(t, db, channelID, userID, "one")
	postMessage(t, db, channelID, userID, "two")

	counts, err := readState.GetUnreadCounts(ctx, userID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	if got := counts[channelID.String()]; got != 2 {
		t.Fatalf("unread for a never-opened channel = %d, want 2", got)
	}

	if err := readState.MarkRead(ctx, userID, channelID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	postMessage(t, db, channelID, userID, "three")
	counts, err = readState.GetUnreadCounts(ctx, userID, serverID)
	if err != nil {
		t.Fatal(err)
	}
	if got := counts[channelID.String()]; got != 1 {
		t.Fatalf("unread after one new message = %d, want 1", got)
	}
}
