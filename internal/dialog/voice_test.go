package dialog

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
	"github.com/orpheus-agents/orpheus-telegram/internal/transcription"

	"github.com/mymmrac/telego"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

type downloads struct {
	calls      int
	onDownload func()
}

func (d *downloads) Download(ctx context.Context, id string, size, limit int64) ([]byte, error) {
	d.calls++
	if d.onDownload != nil {
		d.onDownload()
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) > 2*time.Minute || id != "file" || size != 4 || limit != 100 {
		return nil, errors.New("bad download")
	}
	return []byte("data"), nil
}

func voiceFixture(t *testing.T, mode string) (*Executor, *Inbox, *downloads) {
	t.Helper()
	pool := database(t)
	p := testPolicy(t)
	p.Workflow.Voice = config.Voice{Mode: mode, MaxDuration: time.Minute}
	p.Workflow.StartOnMention = true
	p.Workflow.TriggerNames = []string{"Орфей"}
	p.Workflow.DirectMessages = true
	flows := []config.Workflow{p.Workflow}
	c, err := localize.Load()
	if err != nil {
		t.Fatal(err)
	}
	in, err := NewInbox(pool, telego.User{ID: 99, IsBot: true, Username: "OpsBot"}, flows, c)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := config.NewRoutes(99, flows)
	if err != nil {
		t.Fatal(err)
	}
	d := &downloads{}
	x := &Executor{DB: pool, Routes: routes, Catalog: c, Policies: map[string]Policy{"ops": p}, Telegram: d,
		Voice: &VoiceWorker{Router: in.Router(), Slots: make(chan struct{}, 1), Transcribe: func(ctx context.Context, b []byte, _ func(bool)) (string, error) {
			if string(b) != "data" {
				return "", errors.New("bad audio")
			}
			return "Орфей, привет", nil
		}}}
	return x, in, d
}

func TestVoiceStep(t *testing.T) {
	for _, tc := range []struct {
		name, mode        string
		author            int64
		seconds           int
		calls             int
		excluded, trigger bool
	}{
		{"named", "allowed", 7, 10, 1, false, true},
		{"context only", "all", 8, 10, 1, false, false},
		{"access removed", "allowed", 8, 10, 0, true, false},
		{"duration", "allowed", 7, 61, 0, true, false},
		{"disabled", "disabled", 7, 10, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, _, d := voiceFixture(t, tc.mode)
			ctx := t.Context()
			q := db.New(x.DB)
			if err := q.EnsureBot(ctx, 99); err != nil {
				t.Fatal(err)
			}
			key := db.EnsureDialogParams{ChatID: -1, BotID: 99, Workflow: "ops"}
			if err := q.EnsureDialog(ctx, key); err != nil {
				t.Fatal(err)
			}
			row, err := q.LockDialog(ctx, db.LockDialogParams(key))
			if err != nil {
				t.Fatal(err)
			}
			meta, err := json.Marshal(recording{FileID: "file", Size: 4, Seconds: tc.seconds, Addressed: tc.seconds > 60})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Record(ctx, q, &row, 0, db.InsertMessageParams{TelegramMessageID: 1, AuthorID: &tc.author, SentAt: time.Now(), PendingVoice: meta}, false, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := store.Save(ctx, q, row); err != nil {
				t.Fatal(err)
			}
			if err := Recover(ctx, x.DB, func(int64) *Executor { return x }); err != nil {
				t.Fatal(err)
			}
			x.Voice.Slots <- struct{}{}
			if s, err := x.Step(ctx, row.ID); err != nil || s.NextActionAt == nil || d.calls != 0 {
				t.Fatal(err, d.calls)
			}
			<-x.Voice.Slots
			if _, err := x.Step(ctx, row.ID); err != nil {
				t.Fatal(err)
			}
			m, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: row.ID, TelegramMessageID: 1})
			if err != nil || m.Excluded != tc.excluded || m.PendingVoice != nil || m.IsTrigger != tc.trigger || d.calls != tc.calls || !tc.excluded && m.Body != "Орфей, привет" {
				t.Fatal(err, m, d.calls)
			}
		})
	}
}

func TestVoiceBatchCutoff(t *testing.T) {
	for _, delta := range []time.Duration{time.Second, 5 * time.Second, 6 * time.Second} {
		x, _, _ := voiceFixture(t, "allowed")
		ctx := t.Context()
		q := db.New(x.DB)
		if err := q.EnsureBot(ctx, 99); err != nil {
			t.Fatal(err)
		}
		key := db.EnsureDialogParams{ChatID: -1, BotID: 99, Workflow: "ops"}
		if err := q.EnsureDialog(ctx, key); err != nil {
			t.Fatal(err)
		}
		row, err := q.LockDialog(ctx, db.LockDialogParams(key))
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now().Truncate(time.Second)
		for _, m := range []db.InsertMessageParams{
			{TelegramMessageID: 1, AuthorID: new(int64(7)), SentAt: now, IsTrigger: true, Body: "text"},
			{TelegramMessageID: 2, AuthorID: new(int64(7)), SentAt: now.Add(delta), PendingVoice: []byte(`{"FileID":"file","Seconds":10,"Size":4}`)},
		} {
			if err := store.Record(ctx, q, &row, 0, m, false, now); err != nil {
				t.Fatal(err)
			}
		}
		if err := store.Save(ctx, q, row); err != nil {
			t.Fatal(err)
		}
		s := State{Dialog: row}
		p := x.Policies["ops"]
		p.Workflow.MessageBatchWindow = 5 * time.Second
		later := now.Add(time.Minute)
		if _, err := s.Plan(ctx, q, p, later); err != nil {
			t.Fatal(err)
		}
		if delta > 5*time.Second {
			if s.Submit == nil || s.Submit.Batch.Through != 1 || s.voice != nil {
				t.Fatal("outside window")
			}
			continue
		}
		if s.Submit != nil || s.voice == nil {
			t.Fatal("froze text prefix")
		}
		s, err = x.processVoice(ctx, ctx, s, *s.voice)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Plan(ctx, q, p, later); err != nil || s.Submit == nil || s.Submit.Batch.Through != 2 {
			t.Fatal("mixed batch", err)
		}
	}
}

func TestVoiceMetrics(t *testing.T) {
	x, _, _ := voiceFixture(t, "allowed")
	metrics := telemetry.New()
	x.Voice.Metrics = metrics
	v := recording{FileID: "file", Size: 4, Seconds: 10}
	w := x.Policies["ops"].Workflow
	check := func(want ...string) {
		t.Helper()
		rec := httptest.NewRecorder()
		metrics.Handler.ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		for _, s := range want {
			if !strings.Contains(rec.Body.String(), "orpheus_telegram_"+s+"\n") {
				t.Fatal("missing", s)
			}
		}
	}
	x.Voice.Transcribe = new(transcription.Client).Transcribe
	if _, err := x.recognize(t.Context(), t.Context(), v, w); !errors.Is(err, transcription.ErrFormat) {
		t.Fatal(err)
	}
	check("voice_audio_seconds_total 0", "transcription_requests_total 0", `voice_processing_seconds_count{result="format"} 1`)
	x.Voice.Transcribe = func(_ context.Context, _ []byte, attempt func(bool)) (string, error) {
		attempt(true)
		attempt(false)
		return "ok", nil
	}
	if _, err := x.recognize(t.Context(), t.Context(), v, w); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := x.recognize(ctx, ctx, v, w); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	check("voice_audio_seconds_total 10", "transcription_requests_total 2", `voice_processing_seconds_count{result="success"} 1`, `voice_processing_seconds_count{result="cancelled"} 1`)
}

func TestVoiceShutdown(t *testing.T) {
	for _, mode := range []string{"commit", "timeout", "lock lost", "interrupt", "download"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			x, in, d := voiceFixture(t, "allowed")
			m := voiceMessage(1, 7)
			acceptMessage(t, in, m)
			id := voiceRow(t, x, m).ID
			process, shutdown := context.WithCancel(ctx)
			defer shutdown()
			if mode == "download" {
				d.onDownload = shutdown
			}
			drain, stop := context.WithCancelCause(ctx)
			defer stop(nil)
			x.Voice.Transcribe = func(work context.Context, _ []byte, _ func(bool)) (string, error) {
				shutdown()
				switch mode {
				case "download":
					t.Fatal("started provider request during shutdown")
				case "lock lost":
					stop(errors.New("ownership lost"))
				case "interrupt":
					stop(nil)
				case "timeout":
					time.AfterFunc(50*time.Millisecond, func() { stop(nil) })
				}
				if mode == "commit" {
					select {
					case <-work.Done():
						return "", work.Err()
					case <-time.After(30 * time.Millisecond):
						return "Орфей, привет", nil
					}
				}
				select {
				case <-work.Done():
					return "", work.Err()
				case <-time.After(7 * time.Second):
					t.Fatal("shutdown exceeded grace")
					return "", nil
				}
			}
			start := time.Now()
			_, err := x.StepWithDrain(process, drain, id)
			elapsed := time.Since(start)
			if mode == "commit" && err != nil || mode != "commit" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if mode == "timeout" && elapsed < 50*time.Millisecond || mode != "timeout" && elapsed > 2*time.Second {
				t.Fatal(elapsed)
			}
			if err := Recover(ctx, x.DB, func(int64) *Executor { return x }); err != nil {
				t.Fatal(err)
			}
			row, err := db.New(x.DB).MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: id, TelegramMessageID: 1})
			if err != nil || row.Excluded || d.calls != 1 {
				t.Fatal(err, row, d.calls)
			}
			if mode == "commit" {
				if row.PendingVoice != nil || !row.IsTrigger || row.Body != "Орфей, привет" {
					t.Fatal(row)
				}
			} else if row.PendingVoice == nil || row.IsTrigger {
				t.Fatal("lost pending recording")
			}
		})
	}
}
