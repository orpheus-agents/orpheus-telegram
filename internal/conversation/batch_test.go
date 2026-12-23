package conversation

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

func TestNextBatch(t *testing.T) {
	now := time.Now()
	rows := []db.Message{
		{Seq: 3, Part: 1, ReadyAt: new(now.Add(time.Second))},
		{Seq: 3, Part: 2, IsTrigger: true, TelegramMessageID: 23, Tags: []string{"ops"}, SentAt: now, ReadyAt: new(now.Add(1500 * time.Millisecond))},
		{Seq: 4, Part: 1, IsTrigger: true, Tags: []string{"other"}, SentAt: now},
		{Seq: 5, Part: 1, ReadyAt: new(now.Add(5 * time.Second))},
		{Seq: 6, Part: 1, IsTrigger: true, SentAt: now.Add(4 * time.Second)},
	}
	if b := NextBatch(rows[:1], 0); b.First != 0 || !b.ReadyAt.IsZero() {
		t.Fatal(b)
	}
	for _, tc := range []struct {
		window, wait time.Duration
		through      int64
	}{
		{0, 1500 * time.Millisecond, 3},
		{time.Second, 1500 * time.Millisecond, 4},
		{2 * time.Second, 2 * time.Second, 4},
		{4 * time.Second, 5 * time.Second, 6},
	} {
		b := NextBatch(rows, tc.window)
		if b.Anchor != 23 || b.First != 3 || b.Through != tc.through || !b.ReadyAt.Equal(now.Add(tc.wait)) || !slices.Equal(b.Tags, []string{"ops"}) {
			t.Fatal(b)
		}
	}
	if b := NextBatch(rows[2:], 0); b.First != 4 || b.Through != 4 || !b.ReadyAt.IsZero() {
		t.Fatal(b)
	}
}

func TestWindow(t *testing.T) {
	var rows []db.Message
	for i := range 1000 {
		rows = append(rows, db.Message{Seq: int64(i + 1), Part: 1, Body: "x"})
	}
	if got, err := Window(rows, Batch{}, 10000); err != nil || len(got) != 256 || got[0].Seq != 745 {
		t.Fatal(len(got), err)
	}
	rows[744].Part = 2
	if got, err := Window(rows[744:], Batch{}, 10000); err != nil || len(got) != 255 {
		t.Fatal(len(got), err)
	}
	b := Batch{First: 1000, Through: 1000}
	rows[998].Seq = 998
	rows[998].Part = 2
	if got, err := Window(rows, b, 22); err != nil || len(got) != 1 {
		t.Fatal(len(got), err)
	}
	rows[999].Attachments = []byte(strings.Repeat("x", 100))
	if _, err := Window(rows, b, 22); !errors.Is(err, ErrOversize) {
		t.Fatal(err)
	}
}

func TestWindowStopsAtBatch(t *testing.T) {
	rows := []db.Message{
		{Seq: 1, Part: 1, IsTrigger: true},
		{Seq: 2, Part: 1, IsTrigger: true, Body: strings.Repeat("x", 300)},
	}
	selected, err := Window(rows, NextBatch(rows, 0), 20)
	if err != nil || len(selected) != 1 || selected[0].Seq != 1 {
		t.Fatal(selected, err)
	}
}
