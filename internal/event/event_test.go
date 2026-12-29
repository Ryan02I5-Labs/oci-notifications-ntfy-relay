package event_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/internal/event"
)

func TestFromHCPRejectsOtherPayloads(t *testing.T) {
	formatter, _ := event.NewFormatter("", time.UTC)
	for _, body := range []string{"", "[1]", "null", "plain text", `{"run_id":"run-example"} {}`} {
		if message, err := formatter.FromHCP([]byte(body)); err == nil {
			t.Errorf("%q: got %+v, want an error", body, message)
		}
	}
}

func TestUnusualOCIMessages(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for name, test := range map[string]struct {
		body  string
		title string
		text  string
		id    string
	}{
		"plain text": {
			body: "Hello from OCI", title: "WARNING · OCI notification", text: "source: OCI Alarm\nHello from OCI",
		},
		"empty": {
			body: "", title: "WARNING · OCI notification", text: "source: OCI Alarm",
		},
		"not an object": {
			body: `["example"]`, title: "WARNING · OCI notification", text: "source: OCI Alarm\n[\"example\"]",
		},
		"fields of another type": {
			body:  `{"title":7,"body":"CPU high","severity":["CRITICAL"],"alarmMetaData":"none","dedupeKey":"key","timestampEpochMillis":1.5}`,
			title: "WARNING · OCI notification", text: "CPU high\nsource: OCI Alarm",
		},
		"time that does not parse": {
			body: `{"title":"CPU","body":"high","timestamp":"soon"}`, title: "WARNING · CPU", text: "high\nsource: OCI Alarm · time: soon",
		},
		"operator in a query": {
			body:  `{"title":"CPU | {{metricValues}}","body":"a > 1 || b > 1 | {{{query}}}"}`,
			title: "WARNING · CPU", text: "a > 1 || b > 1\nsource: OCI Alarm",
		},
	} {
		t.Run(name, func(t *testing.T) {
			notification := event.ParseOCI([]byte(test.body))
			got := formatter.FromOCI(notification, nil)
			if got.Title != test.title || got.Text != test.text {
				t.Errorf("got %q, %q\nwant %q, %q", got.Title, got.Text, test.title, test.text)
			}
			if id := notification.SequenceID(); id != test.id {
				t.Errorf("sequence ID: got %q, want %q", id, test.id)
			}
		})
	}
}

func TestLongTextIsCutBetweenCharacters(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	body := `{"title":"long","body":"a` + strings.Repeat("中", 2000) + `"}`
	got := formatter.FromOCI(event.ParseOCI([]byte(body)), nil).Text
	if want := "a" + strings.Repeat("中", 1365); got != want {
		t.Errorf("got %d bytes ending in %q, want %d", len(got), got[len(got)-4:], len(want))
	}
}

func TestUnknownLanguageIsEnglish(t *testing.T) {
	if _, ok := event.NewFormatter("ZH-hans", time.UTC); !ok {
		t.Error("language tags are case-insensitive")
	}
	formatter, ok := event.NewFormatter("xx", time.UTC)
	if ok {
		t.Error("xx was reported as supported")
	}
	if got := formatter.FromOCI(event.ParseOCI(nil), nil).Title; got != "WARNING · OCI notification" {
		t.Errorf("got %q", got)
	}
}

func TestUnknownOSMHEventIsNotSilent(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	body := `{"eventType":"com.oraclecloud.osmh.createevent.example","data":{"resourceName":"example-worker"}}`
	got := formatter.FromOCI(event.ParseOCI([]byte(body)), nil)
	if got.Title != "INFO · example-worker: createevent.example" || got.Priority != 3 {
		t.Errorf("got %q with priority %d", got.Title, got.Priority)
	}
}
