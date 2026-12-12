// Package epoch reads and writes the times rex-board and the tools it reads
// keep in their files.
package epoch

import "time"

// Parse reads an RFC 3339 time, such as Rex's 2026-11-30T13:04:01.19981-08:00
// or Claude Code's 2026-11-30T21:04:01.199Z, as whole epoch seconds. The
// fraction is dropped, not rounded. ok is false for anything else.
func Parse(s string) (int64, bool) {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0, false
	}
	return t.Unix(), true
}

// Format writes epoch seconds the way records keep times: 2026-11-30T21:04:01Z.
func Format(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02T15:04:05Z") }

// Now is the current time as Format writes it.
func Now() string { return Format(time.Now().Unix()) }
