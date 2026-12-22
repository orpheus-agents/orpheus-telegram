// Package sandbox embeds the Telegram service hook in each new session.
package sandbox

import (
	_ "embed"
	"encoding/json/v2"
	"fmt"
)

//go:embed files.py
var source string

func BeforeRun() string {
	return "#!/bin/sh\nset -eu\nexec python3 -I - <<'PY'\n" + source + "\nPY\n"
}

type Attachment struct {
	MessageID int64  `json:"message_id"`
	FileID    string `json:"file_id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Limit     int64  `json:"limit"`
}

type Manifest struct {
	Timeout int          `json:"timeout_seconds"`
	BotID   int64        `json:"bot_id"`
	Batch   string       `json:"batch"`
	Limit   int64        `json:"limit"`
	Files   []Attachment `json:"files"`
}

func (m Manifest) Encode() (string, error) {
	body, err := json.Marshal(m)
	return string(body), err
}

// Reference points at a result file that exists even for a skipped attachment.
func (m Manifest) Reference(messageID int64) string {
	return fmt.Sprintf(".orpheus/telegram/%s/%d.json", m.Batch, messageID)
}
