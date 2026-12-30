package event

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const eventPrefix = "com.oraclecloud."

// isEvent reports whether the message comes from OCI Events. A Monitoring alarm has no
// eventType.
func (n OCI) isEvent() bool {
	return strings.HasPrefix(n.payload.str("eventType"), eventPrefix)
}

// ociEvent formats an event from a service that has no formatter of its own. The fields in
// data differ by service, and some events have no resourceName
// (https://docs.oracle.com/en-us/iaas/Content/Events/Reference/eventenvelopereference.htm).
func (f Formatter) ociEvent(payload object) Message {
	data := payload.object("data")
	kind := strings.TrimPrefix(payload.str("eventType"), eventPrefix)
	name := data.str("resourceName")

	lines := []string{f.meta("OCI Event",
		field{"object", name},
		field{"event", kind},
		field{"compartment", data.str("compartmentName")},
		field{"time", f.time(payload.str("eventTime"))},
	)}
	lines = append(lines, f.details(field{"resource_id", data.str("resourceId")})...)
	extra := data.object("additionalDetails")
	for _, key := range slices.Sorted(maps.Keys(extra)) {
		switch value := extra[key].(type) {
		case string, json.Number, bool:
			lines = append(lines, f.details(field{key, fmt.Sprint(value)})...)
		}
	}

	what := kind
	if name != "" {
		what = name + f.t(": ") + kind
	}
	return f.message(eventLevel(kind), "", what, lines)
}

// eventLevel keeps the events that report a problem or need action above the rest
// (https://docs.oracle.com/en-us/iaas/Content/Events/Reference/eventsproducers.htm).
func eventLevel(kind string) level {
	switch kind {
	case "computeapi.instancefailed":
		return failure
	case "aiservicespeech.failedtranscriptionjob",
		"budgets.createtriggeredalert",
		"computeapi.instancepreemptionaction",
		"computeapi.schedulemaintenance",
		// Also sent when the database is up again
		// (https://docs.oracle.com/en-us/iaas/autonomous-database-serverless/doc/autonomous-database-events.html).
		"databaseservice.autonomous.database.critical":
		return warning
	}
	// https://docs.oracle.com/en-us/iaas/base-database/doc/database-service-events.html
	if strings.HasPrefix(kind, "databaseservice.") && strings.HasSuffix(kind, ".critical") {
		return failure
	}
	return notice
}
