// Package event turns OCI and HCP Terraform notifications into short messages for ntfy.
//
// It has no side effects: callers pass in everything a message needs.
package event

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// level says how urgent a message is.
type level int

const (
	notice level = iota // Not silent: the relay does not know how important it is.
	info
	done
	waiting
	warning // Needs a look, but can wait until the morning.
	failure
	critical
)

// levels holds what ntfy shows for a level. The tag is an emoji in front of the title
// (https://docs.ntfy.sh/publish/#tags-emojis). Priority 2 is silent and 3 is the default; 4
// and 5 are more intrusive (https://docs.ntfy.sh/publish/#message-priority). The last three and
// info are the severities of an OCI alarm
// (https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm).
var levels = [...]struct {
	tag, word string
	priority  int
}{
	notice:   {"information_source", "INFO", 3},
	info:     {"information_source", "INFO", 2},
	done:     {"white_check_mark", "RESOLVED", 2},
	waiting:  {"hourglass_flowing_sand", "NEEDS CONFIRMATION", 2},
	warning:  {"warning", "WARNING", 3},
	failure:  {"rotating_light", "ERROR", 4},
	critical: {"rotating_light", "CRITICAL", 5},
}

const (
	// maxText is ntfy's default message size in bytes (message-size-limit,
	// https://docs.ntfy.sh/config/). ntfy turns a longer message into an attachment or
	// rejects it, so it is cut. It is one less because ntfy before 2.39 treats a message of
	// exactly that size as too long
	// (Peek in https://github.com/binwiederhier/ntfy/blob/v2.38.4/util/peek.go).
	maxText  = 4096 - 1
	ellipsis = "…"
)

// Message is one ntfy message.
type Message struct {
	// Source names the service that the notification is about.
	Source   string
	Title    string
	Text     string
	Tag      string
	Priority int
	// Click is the URL that a tap on the notification opens. It may be empty.
	Click string
}

// Formatter writes messages in one language and time zone.
type Formatter struct {
	translations map[string]string
	zone         *time.Location
}

// NewFormatter returns a Formatter for a BCP 47 language tag and a time zone. The second
// result is false when the language is unknown; the messages are then in English.
func NewFormatter(language string, zone *time.Location) (Formatter, bool) {
	f := Formatter{zone: zone}
	if language == "" || strings.EqualFold(language, "en") {
		return f, true
	}
	for tag, texts := range translations {
		// Language tags are case-insensitive (RFC 5646, section 2.1.1).
		if strings.EqualFold(language, tag) {
			f.translations = texts
			return f, true
		}
	}
	return f, false
}

// t returns one of the package's own texts in the message language.
func (f Formatter) t(text string) string {
	return cmp.Or(f.translations[text], text)
}

func (f Formatter) count(format string, n int) string {
	return fmt.Sprintf(f.t(format), n)
}

func (f Formatter) list(items []string) string {
	return strings.Join(items, f.t(", "))
}

// time renders an ISO 8601 time in the display zone, such as "2026-11-16 16:43:30 JST".
// A value that does not parse is returned unchanged, so it is never hidden.
func (f Formatter) time(value string) string {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z0700", time.DateTime, "2006-01-02T15:04:05"} {
		if moment, err := time.Parse(layout, value); err == nil {
			return moment.In(f.zone).Format("2006-01-02 15:04:05 MST")
		}
	}
	return value
}

type field struct{ name, value string }

func (f Formatter) field(name, value string) string {
	return f.t(name) + f.t(": ") + value
}

// meta puts the source and the fields that have a value on one line.
func (f Formatter) meta(source string, fields ...field) string {
	parts := []string{f.field("source", source)}
	for _, each := range fields {
		if each.value != "" {
			parts = append(parts, f.field(each.name, each.value))
		}
	}
	return strings.Join(parts, " · ")
}

// details puts every field that has a value on a line of its own.
func (f Formatter) details(fields ...field) []string {
	var lines []string
	for _, each := range fields {
		if each.value != "" {
			lines = append(lines, f.field(each.name, each.value))
		}
	}
	return lines
}

// message puts the parts together. The title opens with word, or with the word of the level
// when word is empty.
func (f Formatter) message(rank level, word, what string, lines []string) Message {
	shown := levels[rank]
	return Message{
		Title:    cmp.Or(word, f.t(shown.word)) + " · " + what,
		Text:     text(lines),
		Tag:      shown.tag,
		Priority: shown.priority,
	}
}

// text joins the lines. When they are too long, it shortens the longest line, which is the
// notification's own text, so that the time, the source and the link stay.
func text(lines []string) string {
	lines = slices.Clone(lines)
	for i, line := range lines {
		// JSON would replace each invalid byte with three bytes after the text was cut.
		lines[i] = strings.ToValidUTF8(line, "\uFFFD")
	}
	joined := strings.TrimSpace(strings.Join(lines, "\n"))
	for range lines {
		excess := len(joined) - maxText
		if excess <= 0 {
			return joined
		}
		longest := 0
		for i, line := range lines {
			if len(line) > len(lines[longest]) {
				longest = i
			}
		}
		line := lines[longest]
		lines[longest] = cut(line, max(0, len(line)-excess-len(ellipsis))) + ellipsis
		joined = strings.TrimSpace(strings.Join(lines, "\n"))
	}
	return cut(joined, maxText)
}

// cut returns the start of valid UTF-8 text, at most limit bytes, without splitting a character.
func cut(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit]
}
