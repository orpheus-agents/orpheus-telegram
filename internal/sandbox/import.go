package sandbox

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
)

// ImportScript uses stdin for file bytes. No bot credentials enter an
// already running agent's sandbox during a clarification.
func ImportScript() string { return source }

type Download func(context.Context, string, int64, int64) ([]byte, error)

// Stream writes a bounded frame for each manifest entry. Negative lengths
// distinguish unavailable files from files exceeding the budget.
func (m Manifest) Stream(ctx context.Context, w io.Writer, download Download, tooLarge error) error {
	remaining := m.Limit
	for _, f := range m.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		limit := min(remaining, f.Limit, 20<<20)
		var data []byte
		size := int64(-1)
		if limit >= 0 && f.Size <= limit {
			b, err := download(ctx, f.FileID, f.Size, limit)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			switch {
			case err != nil && !errors.Is(err, tooLarge):
				size = -2
			case err != nil || int64(len(b)) > limit:
			case f.Size != 0 && int64(len(b)) != f.Size:
				size = -2
			default:
				data = b
				size = int64(len(b))
				remaining -= size
			}
		}
		if err := binary.Write(w, binary.BigEndian, size); err != nil {
			return err
		}
		for len(data) > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			n := min(len(data), 32<<10)
			written, err := w.Write(data[:n])
			if err != nil {
				return err
			}
			if written != n {
				return io.ErrShortWrite
			}
			data = data[n:]
		}
	}
	return ctx.Err()
}
