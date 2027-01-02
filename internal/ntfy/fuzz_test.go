package ntfy

import (
	"strings"
	"testing"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
)

func FuzzPublishCutsTheText(f *testing.F) {
	for _, text := range []string{
		"",
		"a < b",
		strings.Repeat("a", 4095),
		strings.Repeat(`"`, 4095),
		strings.Repeat("\x01", 4095),
		strings.Repeat("中\x01", 1023),
		strings.Repeat("🚨\n", 819),
		strings.Repeat("\u2028", 1365),
	} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		text = strings.ToValidUTF8(text, "\uFFFD") // As package event does.
		s := statuses(200)
		long := event.Message{Title: strings.Repeat("中", 341), Text: text, Tag: "bell", Priority: 3, Click: "https://example.com/" + strings.Repeat("a", 500)}
		if err := s.client().Publish(t.Context(), long, "oci-1"); err != nil {
			t.Fatal(err)
		}
		got := s.calls[0]
		if got.size > maxBody {
			t.Errorf("sent %d bytes, want at most %d", got.size, maxBody)
		}
		// Half a character would arrive as U+FFFD in place of the original one.
		sent, _ := got.body["message"].(string)
		if !strings.HasPrefix(text, sent) {
			t.Errorf("the text is not the start of the original: %q", sent)
		}
		// Each cut removes at most five bytes of JSON more than needed.
		if sent != text && got.size < maxBody-5 {
			t.Errorf("cut the text to %d bytes of JSON, although %d fit", got.size, maxBody)
		}
	})
}
