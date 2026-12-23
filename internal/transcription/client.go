// Package transcription converts a bounded audio recording into text.
package transcription

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json/v2"
	"errors"
	"io"
	"iter"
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
	Shutdown             <-chan struct{} // Prevent a new attempt while an existing POST drains.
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
	case len(b) >= 12 && string(b[4:8]) == "ftyp" && audioTrack(b):
		return "voice.m4a"
	}
	if len(b) >= 10 && bytes.HasPrefix(b, []byte("ID3")) {
		// ID3v2 encodes the payload size in four seven-bit bytes.
		n := 0
		for _, v := range b[6:10] {
			if v >= 128 {
				return ""
			}
			n = n<<7 | int(v)
		}
		if b[3] == 4 && b[5]&16 != 0 {
			n += 10
		}
		if 10+n > len(b) {
			return ""
		}
		b = b[10+n:]
	}
	if len(b) >= 4 && b[0] == 0xff && b[1]&0xe6 == 0xe2 && b[1]&0x18 != 0x08 && b[2]&0xf0 != 0xf0 && b[2]&12 != 12 {
		return "voice.mp3"
	}
	return ""
}

// Inspect the media handler, since M4A can use a generic ISO brand.
func audioTrack(b []byte) bool {
	for movie := range boxes(b, "moov") {
		for track := range boxes(movie, "trak") {
			for media := range boxes(track, "mdia") {
				for h := range boxes(media, "hdlr") {
					if len(h) >= 12 && string(h[8:12]) == "soun" {
						return true
					}
				}
			}
		}
	}
	return false
}

func boxes(b []byte, kind string) iter.Seq[[]byte] {
	return func(yield func([]byte) bool) {
		for len(b) >= 8 {
			size, header := int(binary.BigEndian.Uint32(b)), 8
			switch size {
			case 0:
				size = len(b)
			case 1:
				if len(b) < 16 {
					return
				}
				size, header = int(binary.BigEndian.Uint64(b[8:])), 16
			}
			if size < header || size > len(b) {
				return
			}
			if string(b[4:8]) == kind && !yield(b[header:size]) {
				return
			}
			b = b[size:]
		}
	}
}

// Transcribe shares the caller's deadline with the preceding download.
func (c *Client) Transcribe(ctx context.Context, audio []byte, onAttempt func(first bool)) (string, error) {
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
		text, retry, err := c.send(ctx, body.Bytes(), writer.FormDataContentType(), attempt == 0, onAttempt)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if retry >= 2*time.Minute || attempt != 0 || !errors.Is(err, ErrLimited) {
			return text, err
		}
		if deadline, ok := ctx.Deadline(); ok && retry >= time.Until(deadline) {
			return "", ErrLimited
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-c.Shutdown:
			return "", context.Canceled
		case <-time.After(retry):
		}
	}
}

func (c *Client) send(ctx context.Context, body []byte, contentType string, first bool, onAttempt func(bool)) (string, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", 0, ErrProvider
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", contentType)
	if err := ctx.Err(); err != nil {
		return "", 0, err
	}
	select {
	case <-c.Shutdown:
		return "", 0, context.Canceled
	default:
	}
	if onAttempt != nil {
		onAttempt(first)
	}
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
	if n, err := strconv.ParseUint(value, 10, 31); errors.Is(err, strconv.ErrRange) {
		return 2 * time.Minute
	} else if err == nil {
		return time.Duration(n) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(0, time.Until(date))
	}
	return time.Second
}
