package epoch

import "testing"

func TestParse(t *testing.T) {
	for in, want := range map[string]int64{
		"2026-11-30T13:04:01.19981-08:00": 1796072641, // Rex
		"2026-11-30T21:04:01.199Z":        1796072641, // Claude Code
		"2026-11-30T21:04:01Z":            1796072641, // rex-board' records
		"2026-12-01T02:34:01+05:30":       1796072641,
	} {
		got, ok := Parse(in)
		if !ok || got != want {
			t.Errorf("Parse(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "yesterday", "2026-11-30 21:04:01", "2026-11-30T21:04:01"} {
		if _, ok := Parse(in); ok {
			t.Errorf("Parse(%q) succeeded", in)
		}
	}
}

func TestFormat(t *testing.T) {
	if got := Format(1796072641); got != "2026-11-30T21:04:01Z" {
		t.Errorf("Format = %q", got)
	}
}
