// Package event turns OCI and HCP Terraform notifications into short messages for ntfy.
//
// It has no side effects: callers pass in everything a message needs.
package event

import (
	"cmp"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// The first tag of a message; ntfy shows its emoji in front of the title
// (https://docs.ntfy.sh/publish/#tags-emojis).
const (
	tagCritical = "rotating_light"
	tagWarning  = "warning"
	tagDone     = "white_check_mark"
	tagInfo     = "information_source"
	tagWaiting  = "hourglass_flowing_sand"
)

// ntfy priorities (https://docs.ntfy.sh/publish/#message-priority).
const (
	prioritySilent  = 2
	priorityDefault = 3
	priorityHigh    = 4
	priorityUrgent  = 5
)

const (
	// maxText is ntfy's default message size in bytes (message-size-limit,
	// https://docs.ntfy.sh/config/). ntfy turns a longer message into an attachment or
	// rejects it, so it is cut.
	maxText = 4096
	// maxRaw is how many characters of an unrecognized payload a message shows.
	maxRaw = 4000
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

// state is the word that opens a title.
func (f Formatter) state(tag string) string {
	switch tag {
	case tagCritical:
		return f.t("CRITICAL")
	case tagWarning:
		return f.t("WARNING")
	case tagDone:
		return f.t("RESOLVED")
	case tagWaiting:
		return f.t("NEEDS CONFIRMATION")
	default:
		return f.t("INFO")
	}
}

func priority(tag string) int {
	switch tag {
	case tagCritical:
		return priorityUrgent
	case tagWarning:
		return priorityHigh
	default:
		return prioritySilent
	}
}

func title(state, what string) string {
	return state + " · " + what
}

func text(lines []string) string {
	joined := strings.TrimSpace(strings.Join(lines, "\n"))
	if len(joined) <= maxText {
		return joined
	}
	end := maxText
	for !utf8.RuneStart(joined[end]) {
		end--
	}
	return joined[:end]
}
