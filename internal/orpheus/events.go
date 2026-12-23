package orpheus

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	api "github.com/orpheus-agents/orpheus/client"
)

// FindRun reconciles a possibly accepted creation after cancellation.
// Never substitute the most recent run for an ambiguous match.
func (c *Client) FindRun(ctx context.Context, op Operation) (*api.Run, error) {
	if op.Key == uuid.Nil || op.ExternalKey == "" || op.RunID != uuid.Nil {
		return nil, errors.New("invalid run lookup")
	}
	key := op.Key.String()
	var res *http.Response
	var err error
	if op.SessionID != uuid.Nil {
		res, err = c.api.ListRuns(ctx, op.SessionID, &api.ListRunsParams{InputFingerprint: &key, Limit: new(2)})
	} else {
		res, err = c.api.ListAllRuns(ctx, &api.ListAllRunsParams{Namespace: op.Namespace, ExternalKey: &op.ExternalKey, InputFingerprint: &key, Limit: new(2)})
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	// A missing next_cursor must not be mistaken for an explicit null.
	page, err := decode[struct {
		Items      []api.Run      `json:"items"`
		NextCursor jsontext.Value `json:"next_cursor"`
	}](res)
	if e, ok := errors.AsType[*Error](err); ok && op.SessionID != uuid.Nil && e.Status == http.StatusNotFound && e.Code == "session_not_found" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK || page.Items == nil || page.NextCursor.Kind() != 'n' || len(page.Items) > 1 {
		return nil, errors.New("ambiguous Orpheus lookup")
	}
	if len(page.Items) == 0 {
		return nil, nil
	}
	r := page.Items[0]
	if r.ID == uuid.Nil || r.SessionID == uuid.Nil || r.InputFingerprint == nil || *r.InputFingerprint != key || op.SessionID != uuid.Nil && op.SessionID != r.SessionID || r.Status == "" {
		return nil, errors.New("mismatched Orpheus run")
	}
	return &r, nil
}

type Event struct {
	ID      string
	Run     *api.Run
	Message *api.Message
	Sandbox *api.SandboxState
}

func parseEvent(sid uuid.UUID, id string, data []byte) (Event, error) {
	var raw struct {
		ID        string         `json:"id"`
		SessionID uuid.UUID      `json:"session_id"`
		Type      string         `json:"type"`
		Data      jsontext.Value `json:"data"`
	}
	invalid := errors.New("invalid Orpheus event")
	if _, err := strconv.ParseUint(id, 10, 63); err != nil || len(id) > 19 {
		return Event{}, invalid
	}
	if err := json.Unmarshal(data, &raw); err != nil || id == "" || raw.ID != id || raw.SessionID != sid || raw.Data.Kind() != '{' {
		return Event{}, invalid
	}
	e := Event{ID: id}
	switch raw.Type {
	case "run.updated":
		e.Run = new(api.Run)
		if json.Unmarshal(raw.Data, e.Run) != nil || e.Run.ID == uuid.Nil || e.Run.SessionID != sid || e.Run.Status == "" {
			return Event{}, invalid
		}
	case "message.updated":
		e.Message = new(api.Message)
		if json.Unmarshal(raw.Data, e.Message) != nil || e.Message.ID == uuid.Nil || e.Message.SessionID != sid || e.Message.RunID == uuid.Nil || e.Message.Role == "" {
			return Event{}, invalid
		}
	case "sandbox.updated":
		e.Sandbox = new(api.SandboxState)
		if json.Unmarshal(raw.Data, e.Sandbox) != nil || e.Sandbox.State == "" {
			return Event{}, invalid
		}
	case "compaction.updated", "tool_call.updated": // Advance the cursor without retaining the payload.
	default:
		return Event{}, invalid
	}
	return e, nil
}

// Watch resumes from a durable cursor. The callback commits a complete
// event together with its effects. On failure the caller reconnects from
// the last successful commit. Never advance on a truncated frame.
func (c *Client) Watch(ctx context.Context, sid uuid.UUID, after string, apply func(Event) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(45*time.Second, cancel)
	defer timer.Stop()
	res, err := c.stream.StreamEvents(ctx, sid, &api.StreamEventsParams{After: new(cmp.Or(after, "0"))})
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusNotFound {
		_, err := decode[struct{}](res)
		return err
	}
	typ, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || typ != "text/event-stream" || res.StatusCode != http.StatusOK {
		return errors.New("unavailable Orpheus stream")
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 4096), 64<<20)
	var id string
	var data []byte
	for scanner.Scan() {
		timer.Reset(45 * time.Second)
		line := scanner.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				e, err := parseEvent(sid, id, data)
				if err != nil {
					return err
				}
				if err := apply(e); err != nil {
					return err
				}
			}
			id, data = "", nil
		case strings.HasPrefix(line, "id:"):
			id = strings.TrimSpace(line[3:])
		case strings.HasPrefix(line, "data:"):
			if len(data)+len(line) > 64<<20 {
				return errors.New("oversized Orpheus event")
			}
			data = append(data, line[5:]...)
			data = append(data, '\n')
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

// FindMessage checks one clarification key. It never loads conversation
// history to construct a replacement session.
func (c *Client) FindMessage(ctx context.Context, op Operation) (*api.Message, error) {
	key := op.Key.String()
	res, err := c.api.GetHistory(ctx, op.SessionID, &api.GetHistoryParams{RunID: &op.RunID, MessageExternalKey: &key, Limit: new(2)})
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	page, err := decode[struct {
		Items []api.MessageItem `json:"items"`
		Next  jsontext.Value    `json:"next_cursor"`
	}](res)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK || page.Next.Kind() != 'n' || page.Items == nil || len(page.Items) > 1 {
		return nil, errors.New("ambiguous clarification lookup")
	}
	if len(page.Items) == 0 {
		return nil, nil
	}
	m := page.Items[0].Message
	if m.ID == uuid.Nil || m.SessionID != op.SessionID || m.RunID != op.RunID || m.ExternalKey == nil || *m.ExternalKey != key || m.Role != api.User {
		return nil, errors.New("mismatched clarification")
	}
	return &m, nil
}
