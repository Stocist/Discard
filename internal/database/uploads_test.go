package database

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

func TestUploadVisibilityTracksMembership(t *testing.T) {
	db := openTestDB(t)
	user, server, channel := seedChannel(t, db)
	other, _, _ := seedChannel(t, db)
	outsider, _, _ := seedChannel(t, db)
	ctx := context.Background()
	post := postMessage(t, db, channel, user, "attachment")
	attachment := uuid.NewString() + ".png"
	icon := uuid.NewString() + ".webp"
	avatar := uuid.NewString() + ".jpg"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(who uuid.UUID, name string, want bool) {
		t.Helper()
		got, err := CanReadUpload(ctx, db, who, name)
		if err != nil || got != want {
			t.Fatalf("access to %s = %v, %v, want %v", name, got, err, want)
		}
	}
	exec("INSERT INTO attachments(message_id,file_path,original_name) VALUES ($1,$2,$2)", post.ID, attachment)
	exec("UPDATE servers SET icon_path=$1 WHERE id=$2", icon, server)
	exec("UPDATE users SET avatar_path=$1 WHERE id=$2", avatar, user)
	exec("INSERT INTO server_members (server_id,user_id) VALUES ($1,$2)", server, other)
	for _, name := range []string{attachment, icon, avatar} {
		check(user, name, true)
		check(other, name, true)
		check(outsider, name, false)
	}
	dm, _, err := (&DMMemberRepo{DB: db}).OpenDM(ctx, user, other)
	if err != nil {
		t.Fatal(err)
	}
	msg := postMessage(t, db, dm.ID, user, "private")
	private := uuid.NewString() + ".txt"
	exec("INSERT INTO attachments(message_id,file_path,original_name) VALUES ($1,$2,$2)", msg.ID, private)
	check(other, private, true)
	check(outsider, private, false)
	exec("DELETE FROM server_members WHERE server_id=$1 AND user_id=$2", server, other)
	check(other, attachment, false)
	check(other, icon, false)
	check(other, private, true)
	exec("DELETE FROM messages WHERE id=$1", msg.ID)
	check(other, private, false)
}
