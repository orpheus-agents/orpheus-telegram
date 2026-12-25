// Package orpheus adapts the versioned Orpheus client to the Telegram connector.
package orpheus

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	api "github.com/orpheus-agents/orpheus/client"
)

type Client struct{ api, stream *api.Client }

func New(baseURL, token string) (*Client, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("invalid Orpheus endpoint or credential")
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, errors.New("invalid ORPHEUS_BASE_URL port")
		}
	}
	if strings.TrimSpace(token) == "" || strings.IndexFunc(token, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return nil, errors.New("invalid ORPHEUS_API_KEY for bearer authorization")
	}
	transport := &http.Client{Timeout: apiTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	client, err := api.NewClient(baseURL, api.WithHTTPClient(transport), api.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		// The coordinator must recheck the dialog before a replay.
		if r.Method == http.MethodPost {
			r.GetBody = nil
		}
		return nil
	}))
	if err != nil {
		return nil, err
	}
	stream := *client
	stream.Client = &http.Client{CheckRedirect: transport.CheckRedirect}
	return &Client{api: client, stream: &stream}, nil
}

type Error struct {
	Status int
	Code   string
}

func (e *Error) Error() string { return fmt.Sprintf("Orpheus HTTP %d: %s", e.Status, e.Code) }

var codePattern = regexp.MustCompile(`^[a-z0-9_]{1,128}$`)

func decode[T any](res *http.Response) (T, error) {
	var result T
	const maxBytes = 64 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return result, err
	}
	if len(body) > maxBytes {
		return result, errors.New("response exceeds Orpheus client limit")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var p api.ErrorResponse
		if err := json.Unmarshal(body, &p); err != nil || !codePattern.MatchString(p.Error.Code) {
			p.Error.Code = "invalid_error"
		}
		return result, &Error{Status: res.StatusCode, Code: p.Error.Code}
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return result, errors.New("invalid Orpheus response")
	}
	return result, nil
}

// Submit sends the persisted bytes as-is, including on retry.
func (c *Client) Submit(ctx context.Context, op Operation) (api.Accepted, error) {
	var zero api.Accepted
	if op.Key == uuid.Nil || len(op.Body) == 0 || op.SessionID == uuid.Nil && op.RunID != uuid.Nil {
		return zero, errors.New("invalid admission operation")
	}
	key := op.Key.String()
	body := bytes.NewReader(op.Body)
	const mime = "application/json"
	var res *http.Response
	var err error
	switch {
	case op.SessionID == uuid.Nil:
		res, err = c.api.CreateSessionWithBody(ctx, &api.CreateSessionParams{IdempotencyKey: &key}, mime, body)
	case op.RunID == uuid.Nil:
		res, err = c.api.CreateRunWithBody(ctx, op.SessionID, &api.CreateRunParams{IdempotencyKey: &key}, mime, body)
	default:
		res, err = c.api.SendMessageWithBody(ctx, op.SessionID, op.RunID, &api.SendMessageParams{IdempotencyKey: &key}, mime, body)
	}
	if err != nil {
		return zero, err
	}
	defer func() { _ = res.Body.Close() }()
	accepted, err := decode[api.Accepted](res)
	if err != nil {
		return zero, err
	}
	if res.StatusCode != http.StatusAccepted || accepted.SessionID == uuid.Nil || accepted.RunID == uuid.Nil || accepted.MessageID == uuid.Nil ||
		op.SessionID != uuid.Nil && accepted.SessionID != op.SessionID || op.RunID != uuid.Nil && accepted.RunID != op.RunID {
		return zero, errors.New("invalid Orpheus acceptance")
	}
	return accepted, nil
}

func (c *Client) Cancel(ctx context.Context, sid, rid uuid.UUID) (api.Cancelled, error) {
	res, err := c.api.CancelRun(ctx, sid, rid)
	if err != nil {
		return api.Cancelled{}, err
	}
	defer func() { _ = res.Body.Close() }()
	cancelled, err := decode[api.Cancelled](res)
	if err == nil && (cancelled.RunID != rid || cancelled.Status == "") {
		return api.Cancelled{}, errors.New("invalid Orpheus cancellation")
	}
	return cancelled, err
}

// Run is used to follow cancellation when no stream remains attached or
// verify that the agent still accepts a direct file import.
func (c *Client) Run(ctx context.Context, sid, rid uuid.UUID) (api.Run, error) {
	res, err := c.api.GetRun(ctx, sid, rid)
	if err != nil {
		return api.Run{}, err
	}
	defer func() { _ = res.Body.Close() }()
	r, err := decode[api.Run](res)
	if err == nil && (res.StatusCode != http.StatusOK || r.SessionID != sid || r.ID != rid || r.Status == "") {
		return api.Run{}, errors.New("invalid Orpheus run")
	}
	return r, err
}
