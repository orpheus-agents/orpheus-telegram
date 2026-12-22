// Package telemetry defines safe log fields.
package telemetry

import (
	"fmt"
	"hash/maphash"
	"strconv"
)

var seed = maphash.MakeSeed()

// Chat identifies a group for the operator. A private chat ID is also
// the user's ID, so use a process-local pseudonym for correlation.
func Chat(id int64) string {
	value := strconv.FormatInt(id, 10)
	if id < 0 {
		return value
	}
	return fmt.Sprintf("private-%016x", maphash.String(seed, value))
}
