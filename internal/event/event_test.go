package event_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/internal/event"
)

// contractCase holds the fields of testdata/contract/README.md that concern the message.
type contractCase struct {
	Env     map[string]string `json:"env"`
	Payload json.RawMessage   `json:"payload"`
	Body    string            `json:"body"`
	Gateway json.RawMessage   `json:"gateway"`
	OSMH    []struct {
		Call  string `json:"call"`
		Reply struct {
			Status int             `json:"status"`
			JSON   json.RawMessage `json:"json"`
		} `json:"reply"`
	} `json:"osmh"`
	Ntfy []struct {
		Call string `json:"call"`
		JSON *struct {
			Title      string   `json:"title"`
			Message    string   `json:"message"`
			Tags       []string `json:"tags"`
			Priority   int      `json:"priority"`
			Click      string   `json:"click"`
			SequenceID string   `json:"sequence_id"`
		} `json:"json"`
	} `json:"ntfy"`
}

// TestContractMessages compares the message of every contract case that publishes one.
func TestContractMessages(t *testing.T) {
	paths, err := filepath.Glob("../../testdata/contract/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatalf("no contract cases found: %v", err)
	}
	published := 0
	for _, path := range paths {
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var c contractCase
		if err := json.Unmarshal(content, &c); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if len(c.Ntfy) == 0 || c.Ntfy[len(c.Ntfy)-1].JSON == nil {
			continue
		}
		published++
		t.Run(strings.TrimSuffix(filepath.Base(path), ".json"), func(t *testing.T) {
			want := c.Ntfy[len(c.Ntfy)-1].JSON
			got, sequenceID := c.message(t)
			if wantMessage := (event.Message{
				Title: want.Title, Text: want.Message, Tag: want.Tags[0], Priority: want.Priority, Click: want.Click,
			}); got != wantMessage {
				t.Errorf("message\n got %+v\nwant %+v", got, wantMessage)
			}
			if sequenceID != want.SequenceID {
				t.Errorf("sequence ID: got %q, want %q", sequenceID, want.SequenceID)
			}
		})
	}
	if published == 0 {
		t.Fatal("no contract case publishes a message")
	}
}

func (c contractCase) message(t *testing.T) (event.Message, string) {
	t.Helper()
	body := []byte(c.Body)
	if c.Payload != nil {
		body = c.Payload
	}
	zone, err := time.LoadLocation(c.Env["TZ"])
	if err != nil {
		t.Fatal(err)
	}
	formatter, ok := event.NewFormatter(c.Env["NTFY_LANGUAGE"], zone)
	if !ok {
		t.Fatalf("unknown language %q", c.Env["NTFY_LANGUAGE"])
	}
	if c.Gateway != nil {
		message, err := formatter.FromHCP(body)
		if err != nil {
			t.Fatal(err)
		}
		return message, ""
	}
	notification := event.ParseOCI(body)
	return formatter.FromOCI(notification, c.instance(t)), notification.SequenceID()
}

// instance builds the managed instance from the case's OS Management Hub replies.
func (c contractCase) instance(t *testing.T) *event.ManagedInstance {
	t.Helper()
	var instance *event.ManagedInstance
	for _, exchange := range c.OSMH {
		if exchange.Reply.Status != 200 {
			continue
		}
		var reply struct {
			DisplayName                 string
			OSName                      string
			OSVersion                   string
			UpdatesAvailable            int
			SecurityUpdatesAvailable    int
			BugUpdatesAvailable         int
			EnhancementUpdatesAvailable int
			OtherUpdatesAvailable       int
			IsRebootRequired            bool
			Items                       []struct{ Name string }
		}
		if err := json.Unmarshal(exchange.Reply.JSON, &reply); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, item := range reply.Items {
			names = append(names, item.Name)
		}
		switch {
		case strings.HasSuffix(exchange.Call, "/errata"):
			instance.SecurityErrata = names
		case strings.HasSuffix(exchange.Call, "/updatablePackages"):
			instance.Packages = names
		default:
			instance = &event.ManagedInstance{
				Name: reply.DisplayName,
				OS:   strings.TrimSpace(reply.OSName + " " + reply.OSVersion),
				Updates: event.Updates{
					Total: reply.UpdatesAvailable, Security: reply.SecurityUpdatesAvailable, Bugfix: reply.BugUpdatesAvailable,
					Enhancement: reply.EnhancementUpdatesAvailable, Other: reply.OtherUpdatesAvailable,
				},
				RebootRequired: reply.IsRebootRequired,
			}
		}
	}
	return instance
}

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
