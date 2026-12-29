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

func TestOSMHLevels(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for kind, want := range map[string]struct {
		word     string
		priority int
	}{
		"createevent.exploitattempt": {"CRITICAL", 5},
		"createevent.kernelcrash":    {"WARNING", 4},
		"createevent.kerneloops":     {"WARNING", 4},
		"createevent.managementstation.setmanagementstationhealthstate.healthy":     {"INFO", 3},
		"createevent.managementstation.setmanagementstationhealthstate.unavailable": {"WARNING", 4},
		"createevent.managementstation.setmanagementstationhealthstate.unhealthy":   {"WARNING", 4},
		"createevent.reboot.rebootfailed":                                           {"WARNING", 4},
		"createevent.softwareupdate.updatesecurity":                                 {"INFO", 2},
		"createevent.sysadmin.failed":                                               {"WARNING", 4},
		"createevent.example":                                                       {"INFO", 3},
	} {
		body := `{"eventType":"com.oraclecloud.osmh.` + kind + `","data":{"resourceName":"example-worker"}}`
		got := formatter.FromOCI(event.ParseOCI([]byte(body)), nil)
		if !strings.HasPrefix(got.Title, want.word+" · example-worker: ") || got.Priority != want.priority {
			t.Errorf("FromOCI(%s) = %q with priority %d, want %s with %d", kind, got.Title, got.Priority, want.word, want.priority)
		}
	}
}

func TestOCIEvents(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for name, test := range map[string]struct {
		body string
		want event.Message
	}{
		"other event": {
			body: `{"eventType":"com.oraclecloud.objectstorage.deletebucket","eventTime":"2026-01-02T03:04:05Z",` +
				`"data":{"resourceName":"example-bucket","resourceId":"example-id","compartmentName":"example",` +
				`"additionalDetails":{"versioning":"Enabled","objects":2,"public":false,"empty":"","nested":{"a":"b"},"none":null}}}`,
			want: event.Message{
				Source: "events", Tag: "information_source", Priority: 3,
				Title: "INFO · example-bucket: objectstorage.deletebucket",
				Text: "source: OCI Event · object: example-bucket · event: objectstorage.deletebucket · compartment: example · time: 2026-01-02 03:04:05 UTC\n" +
					"resource_id: example-id\nobjects: 2\npublic: false\nversioning: Enabled",
			},
		},
		"budget alert without a resource name": {
			body: `{"eventType":"com.oraclecloud.budgets.createtriggeredalert","data":{"additionalDetails":{"budgetId":"example-budget"}}}`,
			want: event.Message{
				Source: "events", Tag: "warning", Priority: 4,
				Title: "WARNING · budgets.createtriggeredalert",
				Text:  "source: OCI Event · event: budgets.createtriggeredalert\nbudgetId: example-budget",
			},
		},
		"without data": {
			body: `{"eventType":"com.oraclecloud.databaseservice.dbsystem.critical"}`,
			want: event.Message{
				Source: "events", Tag: "warning", Priority: 4,
				Title: "WARNING · databaseservice.dbsystem.critical",
				Text:  "source: OCI Event · event: databaseservice.dbsystem.critical",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := formatter.FromOCI(event.ParseOCI([]byte(test.body)), nil); got != test.want {
				t.Errorf("FromOCI() =\n%+v\nwant\n%+v", got, test.want)
			}
		})
	}
}

func TestOCIEventLevels(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for kind, want := range map[string]int{
		"aiservicespeech.failedtranscriptionjob":         4,
		"computeapi.instancefailed":                      4,
		"computeapi.instancepreemptionaction":            4,
		"computeapi.schedulemaintenance":                 4,
		"databaseservice.dbnode.critical":                4,
		"disasterrecovery.createfailoverdrplanexecution": 3,
	} {
		body := `{"eventType":"com.oraclecloud.` + kind + `"}`
		if got := formatter.FromOCI(event.ParseOCI([]byte(body)), nil).Priority; got != want {
			t.Errorf("FromOCI(%s) has priority %d, want %d", kind, got, want)
		}
	}
}

func TestHCPRunThatDidNotFinish(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for _, test := range []struct {
		reason, status, title, tag string
		priority                   int
	}{
		{"Run Errored", "errored", "WARNING · Run Errored · example", "warning", 3},
		{"Run Canceled", "canceled", "INFO · Run Canceled · example", "information_source", 2},
		{"Run Canceled", "force_canceled", "INFO · Run Canceled · example", "information_source", 2},
	} {
		body := `{"workspace_name":"example","notifications":[{"message":"` + test.reason +
			`","trigger":"run:errored","run_status":"` + test.status + `"}]}`
		got, err := formatter.FromHCP([]byte(body))
		if err != nil || got.Title != test.title || got.Tag != test.tag || got.Priority != test.priority {
			t.Errorf("FromHCP(%s) = %+v, %v, want %+v", test.status, got, err, test)
		}
	}
}
