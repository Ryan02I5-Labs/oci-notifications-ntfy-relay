package event

import (
	"testing"
	"time"
)

func TestTime(t *testing.T) {
	formatter, _ := NewFormatter("en", time.FixedZone("JST", 9*60*60))
	for value, want := range map[string]string{
		"2026-11-16T07:43:30Z":           "2026-11-16 16:43:30 JST",
		"2026-11-16T07:43:30.123456789Z": "2026-11-16 16:43:30 JST",
		"2026-11-16T07:43:30-05:00":      "2026-11-16 21:43:30 JST",
		"2026-11-16T07:43:30+0000":       "2026-11-16 16:43:30 JST",
		"2026-11-16T07:43:30.123-0500":   "2026-11-16 21:43:30 JST",
		// Without a zone, the time is UTC.
		"2026-11-16 07:43:30":           "2026-11-16 16:43:30 JST",
		"2026-11-16T07:43:30":           "2026-11-16 16:43:30 JST",
		"2026-11-16T07:43:30.123456789": "2026-11-16 16:43:30 JST",
		// The date changes with the zone.
		"2026-12-31T15:00:00Z": "2027-01-01 00:00:00 JST",
		// Values that do not parse.
		"":                     "",
		"soon":                 "soon",
		"2026-11-16":           "2026-11-16",
		"1794814710000":        "1794814710000",
		"2026-02-30T07:43:30Z": "2026-02-30T07:43:30Z",
	} {
		if got := formatter.time(value); got != want {
			t.Errorf("time(%q) = %q, want %q", value, got, want)
		}
	}
}
