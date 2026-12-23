package dialog

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/config"
	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
	"github.com/orpheus-agents/orpheus-telegram/internal/store"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
	"github.com/orpheus-agents/orpheus-telegram/internal/telegram"
	"github.com/orpheus-agents/orpheus-telegram/internal/telemetry"
	"github.com/orpheus-agents/orpheus-telegram/internal/transcription"
)

type VoiceWorker struct {
	Shutdown   <-chan struct{}
	Metrics    *telemetry.Metrics
	Router     *telegram.Router
	Slots      chan struct{}
	Transcribe func(context.Context, []byte, func(bool)) (string, error)
}

type recording struct {
	Quoted    bool `json:",omitzero"`
	FileID    string
	Seconds   int
	Size      int64
	Addressed bool
}

// Drain the in-flight provider call and its transaction together, within
// the same five seconds as delivery receipts. Only a process shutdown gets
// this grace period. Losing ownership or stopping a dialog cancels at once.
func (v *VoiceWorker) workContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		select {
		case <-v.Shutdown:
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
			}
		default:
		}
		cancel()
	})
	return ctx, func() { stop(); cancel() }
}

func (x *Executor) processVoice(ctx context.Context, s State, m db.Message) (State, error) {
	var v recording
	var selected, allowed bool
	if x.Voice != nil && m.AuthorID != nil && json.Unmarshal(m.PendingVoice, &v) == nil {
		selected, allowed = x.Voice.Router.VoiceAccess(s.Workflow, config.Topic{ChatID: s.ChatID, TopicID: s.TopicID}, config.Sender{ID: *m.AuthorID, IsBot: m.IsBot}, v.Addressed)
	}
	w := x.Policies[s.Workflow].Workflow
	result := db.FinishVoiceParams{DialogID: s.ID, Seq: m.Seq, PendingVoice: m.PendingVoice, Excluded: true}
	var notice localize.Key
	if selected && (!v.Quoted || allowed) {
		var text string
		var err error
		if v.Quoted && m.ReplyTo != nil {
			text, err = db.New(x.DB).VoiceText(ctx, db.VoiceTextParams{DialogID: m.DialogID, TelegramMessageID: *m.ReplyTo})
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return s, err
			}
		}
		if text == "" {
			select {
			case x.Voice.Slots <- struct{}{}:
			default:
				return s, nil
			}
			if ctx.Err() != nil {
				<-x.Voice.Slots
				return s, ctx.Err()
			}
			var cancel context.CancelFunc
			ctx, cancel = x.Voice.workContext(ctx)
			defer cancel()
			text, err = x.recognize(ctx, v, w)
			<-x.Voice.Slots
		}
		if ctx.Err() != nil {
			return s, ctx.Err()
		}
		switch {
		case err == nil && v.Quoted:
			var quote telegram.Quote
			if err := json.Unmarshal(m.ReplyContext, &quote); err != nil {
				return s, err
			}
			quote.Text = text
			result.ReplyContext, err = json.Marshal(quote)
			if err != nil {
				return s, err
			}
			result.Body, result.IsTrigger, result.Excluded = m.Body, true, false
		case err == nil:
			result.Excluded = false
			result.VoiceSeconds = v.Seconds
			result.Body = text
			if m.Body != "" {
				result.Body = m.Body + "\n" + text
			}
			result.ReplyContext = m.ReplyContext
			result.IsTrigger = allowed && x.Voice.Router.VoiceTrigger(s.Workflow, text, v.Addressed, len(m.ForwardOrigin) > 0)
		case allowed && v.Addressed:
			notice = localize.VoiceFailed
			if errors.Is(err, telegram.ErrTooLarge) {
				notice = localize.VoiceLimit
			}
		}
	}
	return x.locked(ctx, s.ID, func(q *db.Queries, current *State) error {
		if current.Generation != s.Generation {
			return nil
		}
		n, err := q.FinishVoice(ctx, result)
		if err != nil || n == 0 {
			return err
		}
		store.Wake(&current.Dialog, time.Now())
		if err := current.notice(ctx, q, x.Catalog, notice, "rejection", uuid.New(), uuid.Nil); err != nil {
			return err
		}
		return store.Prune(ctx, q, current.Dialog, w.InitialContextTokens, time.Now())
	})
}

func (x *Executor) recognize(ctx context.Context, v recording, w config.Workflow) (text string, err error) {
	start := time.Now()
	metrics := x.Voice.Metrics
	if metrics != nil {
		defer func() { metrics.VoiceTime.WithLabelValues(voiceResult(err)).Observe(time.Since(start).Seconds()) }()
	}
	if v.Seconds <= 0 || v.Seconds > int(w.Voice.MaxDuration/time.Second) || v.Size > min(w.Files.MaxFileBytes, 20<<20) {
		return "", telegram.ErrTooLarge
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	audio, err := x.Telegram.Download(ctx, v.FileID, v.Size, w.Files.MaxFileBytes)
	if err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return x.Voice.Transcribe(ctx, audio, func(first bool) {
		if metrics != nil {
			metrics.VoiceRequests.Inc()
			if first {
				metrics.VoiceAudio.Add(float64(v.Seconds))
			}
		}
	})
}

func voiceResult(err error) string {
	switch {
	case err == nil:
		return "success"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, telegram.ErrTooLarge):
		return "limit"
	case errors.Is(err, transcription.ErrFormat):
		return "format"
	case errors.Is(err, transcription.ErrAccess):
		return "access"
	case errors.Is(err, transcription.ErrEmpty):
		return "empty"
	case errors.Is(err, transcription.ErrLimited):
		return "rate_limit"
	case errors.Is(err, transcription.ErrProvider):
		return "provider"
	default:
		return "download"
	}
}
