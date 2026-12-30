package event_test

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Ryan02I5-Labs/oci-notifications-ntfy-relay/v3/internal/event"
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

func TestAlarmNamesItsResources(t *testing.T) {
	english, _ := event.NewFormatter("en", time.UTC)
	chinese, _ := event.NewFormatter("zh-Hans", time.UTC)
	for name, test := range map[string]struct {
		kind, metadata string
		formatter      event.Formatter
		want           string
	}{
		"one": {
			"OK_TO_FIRING", `"totalMetricsFiring":1,"dimensions":[{"resourceDisplayName":"web-1","resourceId":"example-id"}]`, english,
			"resource: web-1\nCPU high\nsource: OCI Alarm · state: OK_TO_FIRING",
		},
		"recovered": {
			"FIRING_TO_OK", `"dimensions":[{"resourceDisplayName":"web-1"}]`, english,
			"resource: web-1\nsource: OCI Alarm",
		},
		"several, with the spelling of Oracle's example": {
			"OK_TO_FIRING", `"totalMetricsFiring":3,"dimensions":[{"resourceDisplayname":"web-1"},{"resourceDisplayname":"web-1"},{"resourceDisplayname":"web-2"}]`, chinese,
			"资源：web-1，web-2\nCPU high\n来源：OCI Alarm · 状态：触发中 · 指标流数量：3",
		},
		"more than are shown": {
			"OK_TO_FIRING", `"totalMetricsFiring":120,"dimensions":[{"resourceName":"a"},{"resourceName":"b"},{"resourceName":"c"},{"resourceName":"d"},{"resourceName":"e"}]`, english,
			"resource: a, b, c, …\nCPU high\nsource: OCI Alarm · state: OK_TO_FIRING · metric_streams: 120",
		},
		"split message that counts all metric streams": {
			"OK_TO_FIRING", `"notificationType":"Split messages per metric stream","totalMetricsFiring":4,"dimensions":[{"resourceDisplayName":"web-1"}]`, english,
			"resource: web-1\nCPU high\nsource: OCI Alarm · state: OK_TO_FIRING",
		},
		"split message with its type outside the metadata": {
			"OK_TO_FIRING", `"totalMetricsFiring":4,"dimensions":[{"resourceDisplayName":"web-1"}]}],"notificationType":"Split messages per metric stream","other":[{`, english,
			"resource: web-1\nCPU high\nsource: OCI Alarm · state: OK_TO_FIRING",
		},
		"grouped message with its type outside the metadata": {
			"OK_TO_FIRING", `"totalMetricsFiring":4,"dimensions":[{"resourceDisplayName":"web-1"}]}],"notificationType":"Grouped messages across metric streams","other":[{`, english,
			"resource: web-1\nCPU high\nsource: OCI Alarm · state: OK_TO_FIRING · metric_streams: 4",
		},
		"display name before name": {
			"OK_TO_FIRING", `"dimensions":[{"resourceName":"example-name","resourceDisplayName":"example display name"}]`, english,
			"resource: example display name\nCPU high\nsource: OCI Alarm · state: OK_TO_FIRING",
		},
		"no name": {
			"OK_TO_FIRING", `"totalMetricsFiring":"2","dimensions":[{"resourceId":"example-id","resourceName":7},"example",null]`, english,
			"CPU high\nsource: OCI Alarm · state: OK_TO_FIRING",
		},
		"dimensions of another type": {
			"OK_TO_FIRING", `"totalMetricsFiring":1.5,"dimensions":{"resourceName":"example"}`, english,
			"CPU high\nsource: OCI Alarm · state: OK_TO_FIRING",
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := `{"title":"example","body":"CPU high","type":"` + test.kind + `","alarmMetaData":[{` + test.metadata + `}]}`
			if got := test.formatter.FromOCI(event.ParseOCI([]byte(body)), nil).Text; got != test.want {
				t.Errorf("got  %q\nwant %q", got, test.want)
			}
		})
	}
}

func TestLongTextKeepsTheOtherLines(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	const link = "\nalarm_url: https://cloud.oracle.com/alarm"
	for name, test := range map[string]struct{ body, state, end string }{
		"long text": {"a" + strings.Repeat("中", 2000), "OK_TO_FIRING", "中…\nsource: OCI Alarm · state: OK_TO_FIRING" + link},
		// Shortening the longer line is not enough.
		"two long lines": {"a" + strings.Repeat("中", 2000), strings.Repeat("S", 9000), "中…\n…" + link},
	} {
		t.Run(name, func(t *testing.T) {
			payload := `{"title":"long","type":"` + test.state + `","body":"` + test.body + `","alarmMetaData":[{"alarmUrl":"https://cloud.oracle.com/alarm"}]}`
			got := formatter.FromOCI(event.ParseOCI([]byte(payload)), nil).Text
			// A character has at most three bytes here, so at most two bytes are left.
			if !utf8.ValidString(got) || len(got) > 4095 || len(got) < 4093 {
				t.Errorf("got %d bytes, valid UTF-8: %t; want 4093 to 4095", len(got), utf8.ValidString(got))
			}
			if !strings.HasPrefix(got, "a中") || !strings.HasSuffix(got, test.end) {
				t.Errorf("the message ends in %q, want %q", got[max(0, len(got)-120):], test.end)
			}
		})
	}
}

func TestLongUnrecognizedMessageShowsThatItWasCut(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	raw := strings.Repeat("a", 4096)
	oci := formatter.FromOCI(event.ParseOCI([]byte(raw)), nil)
	hcp, err := formatter.FromHCP([]byte(`{"other":"` + raw + `"}`))
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]string{"OCI": oci.Text, "HCP Terraform": hcp.Text} {
		if len(got) != 4095 || !strings.Contains(got, "a…") {
			t.Errorf("%s: got %d bytes that end in %q", name, len(got), got[max(0, len(got)-20):])
		}
	}
}

func TestInvalidCharactersCountAsWhatNtfyReceives(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	got := formatter.FromOCI(event.ParseOCI([]byte(strings.Repeat("a\xff", 4096))), nil).Text
	if !utf8.ValidString(got) || len(got) >= 4096 {
		t.Errorf("got %d bytes, valid UTF-8: %t", len(got), utf8.ValidString(got))
	}
}

func TestOSMHEventWithoutAResource(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	got := formatter.FromOCI(event.ParseOCI([]byte(`{"eventType":"com.oraclecloud.osmh.refreshsoftwareonmanagedinstance"}`)), nil).Title
	if want := "INFO · Refresh software inventory"; got != want {
		t.Errorf("got %q, want %q", got, want)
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

func TestLevels(t *testing.T) {
	const alarm, cloudGuard, hcp = "alarm", "Cloud Guard", "HCP Terraform"
	bodies := map[string]string{
		alarm:      `{"title":"example","body":"text","severity":"%s","type":"%s"}`,
		cloudGuard: `{"eventType":"com.oraclecloud.cloudguard.%[2]s","data":{"resourceName":"example","additionalDetails":{"riskLevel":"%[1]s"}}}`,
		hcp:        `{"workspace_name":"example","notifications":[{"trigger":"%[2]s","run_status":"%[1]s"}]}`,
	}
	english, _ := event.NewFormatter("en", time.UTC)
	chinese, _ := event.NewFormatter("zh-Hans", time.UTC)
	for _, test := range []struct {
		source, value, kind    string
		word, translation, tag string
		priority               int
	}{
		{alarm, "CRITICAL", "OK_TO_FIRING", "CRITICAL", "紧急", "rotating_light", 5},
		{alarm, "ERROR", "OK_TO_FIRING", "ERROR", "错误", "rotating_light", 4},
		{alarm, "ERROR", "REPEAT", "ERROR", "错误", "rotating_light", 4},
		{alarm, "WARNING", "OK_TO_FIRING", "WARNING", "警告", "warning", 3},
		{alarm, "INFO", "OK_TO_FIRING", "INFO", "提示", "information_source", 2},
		{alarm, "CRITICAL", "FIRING_TO_OK", "RESOLVED", "已恢复", "white_check_mark", 2},
		{alarm, "CRITICAL", "OK", "RESOLVED", "已恢复", "white_check_mark", 2},
		{alarm, "CRITICAL", "RESET", "RESET", "已结束（无数据）", "information_source", 3},
		{alarm, "INFO", "RESET", "RESET", "已结束（无数据）", "information_source", 2},
		{cloudGuard, "CRITICAL", "problemdetected", "CRITICAL", "紧急", "rotating_light", 5},
		{cloudGuard, "HIGH", "problemdetected", "HIGH RISK", "高风险", "rotating_light", 4},
		{cloudGuard, "LOW", "problemdetected", "INFO", "提示", "information_source", 2},
		{cloudGuard, "HIGH", "problemremediated", "RESOLVED", "已解决", "white_check_mark", 2},
		{cloudGuard, "HIGH", "problemdismissed", "DISMISSED", "已忽略", "white_check_mark", 2},
		{hcp, "applied", "run:completed", "COMPLETED", "已完成", "white_check_mark", 2},
		{hcp, "planned_and_finished", "run:completed", "COMPLETED", "已完成", "white_check_mark", 2},
		{hcp, "planned", "run:needs_attention", "NEEDS CONFIRMATION", "等待确认", "hourglass_flowing_sand", 2},
		{hcp, "errored", "run:errored", "WARNING", "警告", "warning", 3},
	} {
		body := []byte(fmt.Sprintf(bodies[test.source], test.value, test.kind))
		for _, language := range []struct {
			formatter event.Formatter
			word      string
		}{{english, test.word}, {chinese, test.translation}} {
			var got event.Message
			if test.source == hcp {
				var err error
				if got, err = language.formatter.FromHCP(body); err != nil {
					t.Fatal(err)
				}
			} else {
				got = language.formatter.FromOCI(event.ParseOCI(body), nil)
			}
			if !strings.HasPrefix(got.Title, language.word+" · ") || got.Tag != test.tag || got.Priority != test.priority {
				t.Errorf("%s %s %s: got %q, %s, %d, want %s, %s, %d", test.source, test.value, test.kind,
					got.Title, got.Tag, got.Priority, language.word, test.tag, test.priority)
			}
		}
	}
}

func TestOSMHLevels(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for kind, want := range map[string]struct {
		word     string
		priority int
	}{
		"createevent.exploitattempt": {"CRITICAL", 5},
		"createevent.kernelcrash":    {"ERROR", 4},
		"createevent.kerneloops":     {"ERROR", 4},
		"createevent.managementstation.setmanagementstationhealthstate.healthy":     {"INFO", 3},
		"createevent.managementstation.setmanagementstationhealthstate.unavailable": {"ERROR", 4},
		"createevent.managementstation.setmanagementstationhealthstate.unhealthy":   {"ERROR", 4},
		"createevent.reboot.rebootfailed":                                           {"ERROR", 4},
		"createevent.softwareupdate.updatesecurity":                                 {"INFO", 2},
		"createevent.sysadmin.failed":                                               {"ERROR", 4},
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
				Source: "events", Tag: "warning", Priority: 3,
				Title: "WARNING · budgets.createtriggeredalert",
				Text:  "source: OCI Event · event: budgets.createtriggeredalert\nbudgetId: example-budget",
			},
		},
		"without data": {
			body: `{"eventType":"com.oraclecloud.databaseservice.dbsystem.critical"}`,
			want: event.Message{
				Source: "events", Tag: "rotating_light", Priority: 4,
				Title: "ERROR · databaseservice.dbsystem.critical",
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
		"aiservicespeech.failedtranscriptionjob":         3,
		"computeapi.instancefailed":                      4,
		"computeapi.instancepreemptionaction":            3,
		"computeapi.schedulemaintenance":                 3,
		"databaseservice.autonomous.database.critical":   3,
		"databaseservice.dbnode.critical":                4,
		"disasterrecovery.createfailoverdrplanexecution": 3,
	} {
		body := `{"eventType":"com.oraclecloud.` + kind + `"}`
		if got := formatter.FromOCI(event.ParseOCI([]byte(body)), nil).Priority; got != want {
			t.Errorf("FromOCI(%s) has priority %d, want %d", kind, got, want)
		}
	}
}

func TestHCPFailuresThatAreNotErroredRuns(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	const workspace = `{"trigger":"%s","message":"%s","details":{"run_status":%s,"run_create_error_message":%s,"workspace_name":"example"}}`
	for name, test := range map[string]struct {
		body, title string
		priority    int
		text        string
	}{
		"policy": {
			`{"workspace_name":"example","notifications":[{"message":"Policy Soft Failed","trigger":"run:completed","run_status":"policy_soft_failed"}]}`,
			"WARNING · Policy Soft Failed · example", 3, "status: policy_soft_failed",
		},
		"assessment":            {fmt.Sprintf(workspace, "assessment:failed", "Assessment Failed", "null", "null"), "WARNING · example", 3, "Assessment Failed\n"},
		"check":                 {fmt.Sprintf(workspace, "assessment:check_failure", "Check Failed", "null", "null"), "WARNING · example", 3, "Check Failed\n"},
		"drift":                 {fmt.Sprintf(workspace, "assessment:drifted", "Drift Detected", "null", "null"), "INFO · example", 2, "Drift Detected\n"},
		"destroy run errored":   {fmt.Sprintf(workspace, "workspace:auto_destroy_results", "Auto Destroy Results", `"errored"`, "null"), "WARNING · errored · example", 3, "status: errored"},
		"destroy run applied":   {fmt.Sprintf(workspace, "workspace:auto_destroy_results", "Auto Destroy Results", `"applied"`, "null"), "COMPLETED · applied · example", 2, "status: applied"},
		"destroy run not begun": {fmt.Sprintf(workspace, "workspace:auto_destroy_results", "Auto Destroy Results", "null", `"Configuration version is missing"`), "WARNING · example", 3, "Auto Destroy Results\nConfiguration version is missing\n"},
	} {
		got, err := formatter.FromHCP([]byte(test.body))
		if err != nil || got.Title != test.title || got.Priority != test.priority || !strings.Contains(got.Text, test.text) {
			t.Errorf("%s: got %+v, %v, want %+v", name, got, err, test)
		}
	}
}

// The body has every field of HashiCorp's sample payload
// (https://developer.hashicorp.com/terraform/cloud-docs/api-docs/notification-configurations/workspace#notification-payload).
// A canceled run has the trigger run:errored too; only its status and trigger_type differ.
func TestHCPRunThatDidNotFinish(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	const url = "https://app.terraform.io/app/example-org/example-workspace/runs/run-example"
	for _, test := range []struct {
		reason, triggerType, status, title, tag string
		priority                                int
	}{
		{"Run Errored", "run:run_errored", "errored", "WARNING · Run Errored · example-workspace", "warning", 3},
		{"Run Canceled", "run:run_canceled", "canceled", "INFO · Run Canceled · example-workspace", "information_source", 2},
		{"Run Canceled", "run:run_canceled", "force_canceled", "INFO · Run Canceled · example-workspace", "information_source", 2},
	} {
		body := `{"payload_version":1,"notification_configuration_id":"nc-example","run_url":"` + url + `","run_id":"run-example",` +
			`"run_message":"Queued manually","run_created_at":"2026-01-02T03:04:05.000Z","run_created_by":"example-user",` +
			`"workspace_id":"ws-example","workspace_name":"example-workspace","organization_name":"example-org",` +
			`"notifications":[{"message":"` + test.reason + `","trigger":"run:errored","trigger_type":"` + test.triggerType +
			`","run_status":"` + test.status + `","run_updated_at":"2026-01-02T03:05:06.000Z","run_updated_by":"example-user"}]}`
		want := event.Message{
			Source: "hcp-terraform", Title: test.title, Tag: test.tag, Priority: test.priority, Click: url,
			Text: "Queued manually\nsource: HCP Terraform · status: " + test.status + " · trigger: run:errored\n" +
				"organization: example-org\nrun_id: run-example\nrun_url: " + url,
		}
		if got, err := formatter.FromHCP([]byte(body)); err != nil || got != want {
			t.Errorf("FromHCP(%s) = %+v, %v\nwant %+v", test.status, got, err, want)
		}
	}
}

// Two messages with the same sequence ID count as one, and the second would never be shown.
func TestDifferentMessagesHaveDifferentSequenceIDs(t *testing.T) {
	seen := map[string]string{}
	for _, body := range []string{
		`{"eventID":"example-1"}`,
		`{"eventID":"example-2"}`,
		`{"eventID":"example|12|REPEAT"}`, // The fields of the next alarm.
		`{"dedupeKey":"example","timestampEpochMillis":12,"type":"REPEAT"}`,
		`{"dedupeKey":"example","timestampEpochMillis":12,"type":"OK_TO_FIRING"}`,
		`{"dedupeKey":"example","timestampEpochMillis":12}`,
		`{"dedupeKey":"example","timestampEpochMillis":13,"type":"REPEAT"}`,
		`{"dedupeKey":"other","timestampEpochMillis":12,"type":"REPEAT"}`,
		// The same characters, divided differently between the fields.
		`{"dedupeKey":"example1","timestampEpochMillis":2,"type":"REPEAT"}`,
		`{"dedupeKey":"example","timestampEpochMillis":1,"type":"2REPEAT"}`,
	} {
		id := event.ParseOCI([]byte(body)).SequenceID()
		if id == "" {
			t.Errorf("%s has no sequence ID", body)
		}
		if other, ok := seen[id]; ok {
			t.Errorf("%s and %s have the same sequence ID", other, body)
		}
		seen[id] = body
	}
}

func TestBothSpellingsOfAnEventIDAreOneIdentity(t *testing.T) {
	want := event.ParseOCI([]byte(`{"eventID":"example"}`)).SequenceID()
	if got := event.ParseOCI([]byte(`{"eventId":"example"}`)).SequenceID(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Without a risk level that the relay knows, a problem is silent, but its text shows the level.
func TestCloudGuardRiskThatIsNotKnown(t *testing.T) {
	formatter, _ := event.NewFormatter("en", time.UTC)
	for details, risk := range map[string]string{
		`{}`:                      "UNKNOWN",
		`{"riskLevel":""}`:        "UNKNOWN",
		`{"riskLevel":null}`:      "UNKNOWN",
		`{"riskLevel":"example"}`: "EXAMPLE",
	} {
		body := `{"eventType":"com.oraclecloud.cloudguard.problemdetected","data":{"resourceName":"example","additionalDetails":` + details + `}}`
		want := event.Message{
			Source: "cloud-guard", Title: "INFO · example", Tag: "information_source", Priority: 2,
			Text: "problem: example\nsource: OCI Cloud Guard · risk: " + risk + " · event: detected",
		}
		if got := formatter.FromOCI(event.ParseOCI([]byte(body)), nil); got != want {
			t.Errorf("%s: got %+v\nwant %+v", details, got, want)
		}
	}
}
