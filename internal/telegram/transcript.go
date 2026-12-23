package telegram

import (
	"fmt"
	"unicode"
	"unicode/utf16"

	"github.com/orpheus-agents/orpheus-telegram/internal/localize"
)

func units(text string) int {
	n := 0
	for _, r := range text {
		n += utf16.RuneLen(r)
	}
	return n
}

// Transcript sends plain text with a single expandable quote. A missing
// original or failed part stops the remaining best-effort publication.
func Transcript(c *localize.Catalog, seconds int, text string, send func(string, int) bool) {
	data := localize.Data{Duration: fmt.Sprintf("%d:%02d", seconds/60, seconds%60)}
	for text != "" {
		header, err := c.Text(localize.Transcript, data)
		if err != nil {
			return
		}
		header += "\n"
		offset := units(header)
		n, space, left := len(text), 0, 4096-offset
		for i, r := range text {
			left -= utf16.RuneLen(r)
			if left < 0 {
				n = i
				if space > i/2 {
					n = space
				}
				break
			}
			if unicode.IsSpace(r) {
				space = i + len(string(r))
			}
		}
		if data.Part == 0 && n < len(text) {
			data.Part = 1
			continue
		}
		if n == 0 || !send(header+text[:n], offset) {
			return
		}
		text = text[n:]
		data.Part++
	}
}
