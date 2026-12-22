package telegram

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strings"

	"github.com/mymmrac/telego"
)

var (
	ErrTooLarge    = errors.New("file exceeds download limit")
	ErrUnavailable = errors.New("file unavailable")
)

// Download fetches a single active-run attachment for import via AgentBox.
// Never forward a token-bearing URL or a raw transport error to the sandbox.
func (c *Client) Download(ctx context.Context, id string, size, limit int64) ([]byte, error) {
	limit = min(limit, 20<<20)
	if size > limit || limit < 0 {
		return nil, ErrTooLarge
	}
	if size < 0 || id == "" {
		return nil, ErrUnavailable
	}
	f, err := c.bot.GetFile(ctx, &telego.GetFileParams{FileID: id})
	if err != nil {
		return nil, safeError(ctx, err)
	}
	if f == nil || f.FileSize < 0 || strings.ContainsAny(f.FilePath, "\\\x00") || !fs.ValidPath(f.FilePath) || f.FilePath == "." {
		return nil, ErrUnavailable
	}
	if f.FileSize > limit {
		return nil, ErrTooLarge
	}
	segments := strings.Split(f.FilePath, "/")
	for i, v := range segments {
		segments[i] = url.PathEscape(v)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.bot.FileDownloadURL(strings.Join(segments, "/")), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, safeError(ctx, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	if res.ContentLength > limit {
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil {
		return nil, safeError(ctx, err)
	}
	n := int64(len(data))
	if n > limit {
		return nil, ErrTooLarge
	}
	if size > 0 && n != size || f.FileSize > 0 && n != f.FileSize {
		return nil, ErrUnavailable
	}
	return data, nil
}
