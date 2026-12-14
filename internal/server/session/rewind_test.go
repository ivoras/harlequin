package session

import (
	"context"
	"errors"
	"testing"

	"github.com/ivoras/harlequin/internal/server/db"
	"github.com/ivoras/harlequin/internal/shared/types"
)

func TestRewindToUserMessage(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(":memory:", db.User, 4)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	s := NewStore()
	sess, err := s.Create(ctx, d, 1, "t", "", "REST", "Web")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range [][2]string{
		{"user", "first question"}, {"assistant", ""}, {"tool", "result"}, {"assistant", "first answer"},
		{"user", "second question\n\n@\"u.3/a.pdf\""}, {"assistant", "second answer"}, {"error", "boom"},
		{"user", "third question"},
	} {
		if _, err := s.AddMessage(ctx, d, sess.ID, m[0], m[1], nil); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		msgs, _ := s.Messages(ctx, d, sess.ID)
		return len(msgs)
	}
	// Summaries through the first and the second answer; the newer is in use.
	all, _ := s.Messages(ctx, d, sess.ID)
	_ = s.AddSummary(ctx, d, sess.ID, all[3].ID, "old", "aux")
	_ = s.AddSummary(ctx, d, sess.ID, all[5].ID, "new", "aux")
	if sum, from, _ := s.CurrentSummary(ctx, d, sess.ID, all); sum == nil || sum.Text != "new" || from != 6 {
		t.Fatalf("current summary %+v from %d", sum, from)
	}
	// Wrong text or index: refused, nothing deleted.
	if _, err := s.RewindToUserMessage(ctx, d, sess.ID, 2, "something else"); !errors.Is(err, ErrRewindMismatch) || count() != 8 {
		t.Fatalf("mismatch: err=%v count=%d", err, count())
	}
	if _, err := s.RewindToUserMessage(ctx, d, sess.ID, 9, ""); !errors.Is(err, ErrRewindMismatch) {
		t.Fatalf("out of range: %v", err)
	}
	// The client sends the text it shows (no attachment suffix): a prefix match.
	removed, err := s.RewindToUserMessage(ctx, d, sess.ID, 2, "second question")
	if err != nil {
		t.Fatal(err)
	}
	if removed != "second question\n\n@\"u.3/a.pdf\"" || count() != 4 {
		t.Fatalf("removed %q, %d messages left", removed, count())
	}
	msgs, _ := s.Messages(ctx, d, sess.ID)
	if msgs[3].Content != "first answer" {
		t.Fatalf("last kept message %q", msgs[3].Content)
	}
	// The rewind cut the newer summary's last message: the older one applies,
	// and the listing marks it after the first answer.
	if listed, _ := s.MessagesWithSummary(ctx, d, sess.ID); len(listed) != 5 || listed[4].Role != types.RoleSummary || listed[4].Content != "old" {
		t.Fatalf("listing after rewind: %+v", listed)
	}
}
