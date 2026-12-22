package telegram

import (
	"strings"
	"testing"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
)

func TestForwardedFile(t *testing.T) {
	m := &telego.Message{
		From:           &telego.User{ID: 10, FirstName: "Pat", LastName: "Doe"},
		ForwardOrigin:  &telego.MessageOriginHiddenUser{SenderUserName: "Guest", Date: 100},
		ReplyToMessage: &telego.Message{MessageID: 42},
		Caption:        "look", Document: &telego.Document{FileID: "file", FileUniqueID: "unique", FileName: "drawing.png", MimeType: "image/png", FileSize: 10},
	}
	limits := config.Files{MaxImageBytes: 20, MaxFileBytes: 5}
	got := Extract(m, limits)
	if got.Author != "Pat Doe" || got.Origin.Name != "Guest" || got.Origin.ID != 0 || got.Origin.Date != 100 || got.Text != "look" || *got.ReplyTo != 42 {
		t.Fatal(got)
	}
	if got.File.ID != "file" || got.File.Name != "drawing.png" || got.File.Limit(limits) != 20 {
		t.Fatal(got.File)
	}
	m.ForwardOrigin = &telego.MessageOriginUser{SenderUser: telego.User{ID: 123, FirstName: "Original"}}
	if c := Extract(m, limits); c.Author != "Pat Doe" || c.Origin.ID != 123 || c.Origin.Name != "Original" {
		t.Fatal(c)
	}
}

func TestPhotoSelection(t *testing.T) {
	m := &telego.Message{Photo: []telego.PhotoSize{
		{FileID: "huge", Width: 300, Height: 300, FileSize: 30},
		{FileID: "large", Width: 200, Height: 200, FileSize: 20},
		{FileID: "small", Width: 100, Height: 100, FileSize: 10},
	}}
	limits := config.Files{MaxImageBytes: 25, MaxBatchBytes: 100}
	if f := Extract(m, limits).File; f.ID != "large" || f.Kind != "photo" || f.Size != 20 {
		t.Fatal(f)
	}
	limits.MaxBatchBytes = 15
	if f := Extract(m, limits).File; f.ID != "small" {
		t.Fatal(f)
	}
	limits.MaxBatchBytes = 5
	if f := Extract(m, limits).File; f.Size <= 5 {
		t.Fatal("lost oversize metadata")
	}
	m.Photo[1].FileSize = 0
	if f := Extract(m, limits).File; f.ID != "large" {
		t.Fatal("unknown size should be checked when downloading")
	}
}

func TestFileTypes(t *testing.T) {
	limits := config.Files{MaxFileBytes: 10, MaxImageBytes: 20}
	for _, tc := range []struct {
		m    telego.Message
		kind string
	}{
		{telego.Message{Video: &telego.Video{FileID: "video"}}, "video"},
		{telego.Message{Audio: &telego.Audio{FileID: "audio"}}, "audio"},
		{telego.Message{Document: &telego.Document{FileID: "document"}}, "document"},
		{telego.Message{Voice: &telego.Voice{}}, ""},
		{telego.Message{VideoNote: &telego.VideoNote{}}, ""},
		{telego.Message{Animation: &telego.Animation{}, Document: &telego.Document{}}, ""},
	} {
		f := Extract(&tc.m, limits).File
		if tc.kind == "" {
			if f != nil {
				t.Fatal(f)
			}
			continue
		}
		if f == nil || f.Kind != tc.kind || f.Name == "" || f.Limit(limits) != 10 {
			t.Fatal(f)
		}
	}
}

func TestChannelOriginAndExternalReply(t *testing.T) {
	chat := telego.Chat{ID: -10}
	post := &telego.MessageOriginChannel{Chat: telego.Chat{ID: -11}, MessageID: 31}
	m := &telego.Message{Chat: chat, ForwardOrigin: post, ExternalReply: &telego.ExternalReplyInfo{Chat: &chat, MessageID: 42}}
	c := Extract(m, config.Files{})
	if c.ReplyTo == nil || *c.ReplyTo != 42 || c.Origin.MessageID != 31 {
		t.Fatal(c)
	}
	post.MessageID++
	m.ExternalReply.Chat = &post.Chat
	c = Extract(m, config.Files{})
	if c.ReplyTo != nil || c.Origin.MessageID != 32 {
		t.Fatal(c)
	}
}

func TestKnownPhotoPreferred(t *testing.T) {
	sizes := []telego.PhotoSize{{Width: 300, Height: 300}, {Width: 100, Height: 100, FileSize: 10}}
	if photo(sizes, 25).FileSize != 10 || photo([]telego.PhotoSize{sizes[1], sizes[0]}, 25).FileSize != 10 {
		t.Fatal("skipped known size")
	}
}

func TestQuoteBoundary(t *testing.T) {
	r := router(t)
	m := message("question")
	q := message("")
	q.Caption = "caption"
	q.Document = &telego.Document{FileName: "notes.txt", FileID: "secret"}
	q.ReplyToMessage = message("nested")
	m.ReplyToMessage = q
	if d := r.Decide(m, false); d.Quote == nil || d.Quote.Text != "caption" || d.Quote.Name != "notes.txt" || d.Quote.Media != "document" {
		t.Fatal(d)
	}
	q.Caption = strings.Repeat("🙂", 1100)
	if got := r.Decide(m, false).Quote.Text; len([]rune(got)) != 1024 || !strings.HasSuffix(got, "…") {
		t.Fatal(got)
	}
	q.Chat.ID = -2
	if r.Decide(m, false).Quote != nil {
		t.Fatal("cross chat")
	}
	q.Chat = m.Chat
	q.IsTopicMessage, q.MessageThreadID = true, 3
	if r.Decide(m, false).Quote != nil {
		t.Fatal("cross topic")
	}
	q.IsTopicMessage = false
	q.From = &telego.User{ID: 42, IsBot: true}
	if r.Decide(m, false).Quote != nil {
		t.Fatal("unknown bot")
	}
}
