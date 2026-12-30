package event_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
)

func FuzzFromOCI(f *testing.F) {
	addContractInputs(f)
	// ntfy accepts only these IDs; empty means that the message has no identity.
	validID := regexp.MustCompile(`^([-_A-Za-z0-9]{1,64})?$`)
	f.Fuzz(func(t *testing.T, body []byte) {
		notification := event.ParseOCI(body)
		if id := notification.SequenceID(); !validID.MatchString(id) {
			t.Errorf("invalid sequence ID %q", id)
		}
		if id, again := notification.SequenceID(), event.ParseOCI(body).SequenceID(); id != again {
			t.Errorf("the same message got the sequence IDs %q and %q", id, again)
		}
		for _, formatter := range formatters() {
			checkMessage(t, formatter.FromOCI(notification, nil))
			checkMessage(t, formatter.FromOCI(notification, &event.ManagedInstance{}))
		}
	})
}

func FuzzFromHCP(f *testing.F) {
	addContractInputs(f)
	f.Fuzz(func(t *testing.T, body []byte) {
		var object map[string]json.RawMessage
		isObject := json.Unmarshal(bytes.TrimSpace(body), &object) == nil && object != nil
		for _, formatter := range formatters() {
			message, err := formatter.FromHCP(body)
			if (err == nil) != isObject {
				t.Fatalf("got error %v for a body that is an object: %t", err, isObject)
			}
			if err == nil {
				checkMessage(t, message)
			}
		}
	})
}

func formatters() []event.Formatter {
	english, _ := event.NewFormatter("en", time.UTC)
	chinese, _ := event.NewFormatter("zh-Hans", time.UTC)
	return []event.Formatter{english, chinese}
}

func checkMessage(t *testing.T, message event.Message) {
	t.Helper()
	if message.Source == "" || message.Tag == "" || message.Title == "" || message.Text == "" {
		t.Errorf("a field is empty: %+v", message)
	}
	if !utf8.ValidString(message.Title) || !utf8.ValidString(message.Text) || !utf8.ValidString(message.Click) {
		t.Errorf("invalid UTF-8: %q, %q, %q", message.Title, message.Text, message.Click)
	}
	if message.Priority < 1 || message.Priority > 5 {
		t.Errorf("priority %d", message.Priority)
	}
	if len(message.Text) > 4095 {
		t.Errorf("the text has %d bytes", len(message.Text))
	}
}

// addContractInputs uses the input of every contract case as a seed.
func addContractInputs(f *testing.F) {
	f.Helper()
	paths, err := filepath.Glob("../../testdata/contract/*.json")
	if err != nil || len(paths) == 0 {
		f.Fatalf("no contract cases found: %v", err)
	}
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			f.Fatal(err)
		}
		var input struct {
			Payload json.RawMessage `json:"payload"`
			Body    string          `json:"body"`
		}
		if err := json.Unmarshal(content, &input); err != nil {
			f.Fatal(err)
		}
		if input.Payload != nil {
			f.Add([]byte(input.Payload))
		} else {
			f.Add([]byte(input.Body))
		}
	}
}
