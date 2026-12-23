// Package store applies dialog changes under the caller's row lock.
package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/orpheus-agents/orpheus-telegram/internal/store/db"
)

// Record appends a new position, joins an open album or edits a known
// message. A submitted operation freezes its input before the first POST.
func Record(ctx context.Context, q *db.Queries, d *db.Dialog, frozen int64, m db.InsertMessageParams, edit bool, now time.Time) error {
	frozen = max(frozen, d.ProcessedThrough)
	m.DialogID = d.ID
	if m.Tags == nil {
		m.Tags = []string{}
	}
	if edit {
		old, err := q.MessageByTelegramID(ctx, db.MessageByTelegramIDParams{DialogID: d.ID, TelegramMessageID: m.TelegramMessageID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		count, err := q.EditMessage(ctx, db.EditMessageParams{DialogID: d.ID, TelegramMessageID: m.TelegramMessageID, Body: m.Body, PendingVoice: m.PendingVoice, ReplyTo: m.ReplyTo, ReplyContext: m.ReplyContext, Attachments: m.Attachments, IsTrigger: m.IsTrigger, Tags: m.Tags, ReadyAt: old.ReadyAt, FrozenThrough: frozen})
		if err == nil && count != 0 && (old.IsTrigger || m.IsTrigger || old.PendingVoice != nil || m.PendingVoice != nil) {
			Wake(d, now)
		}
		return err
	}
	m.Seq, m.Part = d.LastSeq+1, 1
	if m.MediaGroupID != nil {
		tail, err := q.AlbumTail(ctx, db.AlbumTailParams{DialogID: d.ID, MediaGroupID: m.MediaGroupID, FrozenThrough: frozen})
		if err == nil {
			if tail.Withdrawn {
				return nil
			}
			m.Seq, m.Part = tail.Seq, tail.Part+1
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		m.ReadyAt = new(now.Add(time.Second))
	}
	count, err := q.InsertMessage(ctx, m)
	if err != nil || count == 0 {
		return err
	}
	d.LastSeq = max(d.LastSeq, m.Seq)
	if m.IsTrigger || m.PendingVoice != nil {
		Wake(d, now)
	} else if m.ReadyAt != nil {
		Wake(d, *m.ReadyAt)
	}
	return nil
}

func Wake(d *db.Dialog, at time.Time) {
	if d.NextActionAt == nil || at.Before(*d.NextActionAt) {
		d.NextActionAt = &at
	}
}

func Save(ctx context.Context, q *db.Queries, d db.Dialog) error {
	return q.SaveDialog(ctx, db.SaveDialogParams{
		ID: d.ID, Generation: d.Generation, LastSeq: d.LastSeq, ProcessedThrough: d.ProcessedThrough,
		SessionState: d.SessionState, EventCursor: d.EventCursor, PendingOperation: d.PendingOperation,
		PendingCancel: d.PendingCancel, NextActionAt: d.NextActionAt,
	})
}
