// Package transcription converts a bounded audio recording into text.
package transcription

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrFormat   = errors.New("unsupported audio format")
	ErrAccess   = errors.New("transcription access denied")
	ErrEmpty    = errors.New("empty transcript")
	ErrLimited  = errors.New("transcription rate limited")
	ErrProvider = errors.New("transcription failed")
)

type Client struct {
	http                 *http.Client
	endpoint, key, model string
}

func New(base, proxy, key, model string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("invalid TRANSCRIPTION_BASE_URL")
	}
	if strings.TrimSpace(key) == "" || strings.ContainsAny(key, " \t\r\n") || strings.TrimSpace(model) == "" {
		return nil, errors.New("invalid transcription credentials or model")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	if proxy != "" {
		p, err := url.Parse(proxy)
		if err != nil || p.Hostname() == "" || p.RawQuery != "" || p.Fragment != "" || p.Path != "" && p.Path != "/" {
			return nil, errors.New("invalid TRANSCRIPTION_PROXY_URL")
		}
		switch p.Scheme {
		case "http", "https", "socks5", "socks5h":
			tr.Proxy = http.ProxyURL(p)
		default:
			return nil, errors.New("invalid TRANSCRIPTION_PROXY_URL scheme")
		}
	}
	return &Client{http: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, endpoint: u.JoinPath("audio/transcriptions").String(), key: key, model: model}, nil
}

// Check the container header, independently of the sender's MIME type.
func filename(b []byte) string {
	switch {
	case len(b) >= 28 && bytes.HasPrefix(b, []byte("OggS\x00")) && b[26] > 0 && len(b) >= 27+int(b[26]) && bytes.HasPrefix(b[27+int(b[26]):], []byte("OpusHead")):
		return "voice.ogg"
	case len(b) >= 12 && string(b[4:12]) == "ftypM4A ":
		return "voice.m4a"
	case len(b) >= 10 && bytes.HasPrefix(b, []byte("ID3")), len(b) >= 4 && b[0] == 0xff && b[1]&0xe6 == 0xe2 && b[1]&0x18 != 0x08 && b[2]&0xf0 != 0xf0 && b[2]&12 != 12:
		return "voice.mp3"
	}
	return ""
}

// Transcribe shares the caller's deadline with the preceding download.
func (c *Client) Transcribe(ctx context.Context, audio []byte) (string, error) {
	name := filename(audio)
	if name == "" {
		return "", ErrFormat
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", c.model); err != nil {
		return "", ErrProvider
	}
	file, err := writer.CreateFormFile("file", name)
	if err != nil {
		return "", ErrProvider
	}
	if _, err = file.Write(audio); err != nil || writer.Close() != nil {
		return "", ErrProvider
	}
	for attempt := 0; ; attempt++ {
		text, retry, err := c.send(ctx, body.Bytes(), writer.FormDataContentType())
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if attempt != 0 || !errors.Is(err, ErrLimited) {
			return text, err
		}
		if deadline, ok := ctx.Deadline(); ok && retry >= time.Until(deadline) {
			return "", ErrLimited
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(retry):
		}
	}
}

func (c *Client) send(ctx context.Context, body []byte, contentType string) (string, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", 0, ErrProvider
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", contentType)
	res, err := c.http.Do(req)
	if err != nil {
		return "", 0, ErrProvider
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusTooManyRequests:
		return "", retryDelay(res.Header.Get("Retry-After")), ErrLimited
	case http.StatusUnauthorized, http.StatusForbidden:
		return "", 0, ErrAccess
	case http.StatusOK:
	default:
		return "", 0, ErrProvider
	}
	const limit = 1 << 20
	var out struct {
		Text string `json:"text"`
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &out) != nil || strings.ContainsRune(out.Text, 0) {
		return "", 0, ErrProvider
	}
	if strings.TrimSpace(out.Text) == "" {
		return "", 0, ErrEmpty
	}
	return out.Text, 0, nil
}

func retryDelay(value string) time.Duration {
	if n, err := strconv.ParseUint(value, 10, 31); err == nil {
		return time.Duration(n) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(date))
	}
	return time.Second
}
