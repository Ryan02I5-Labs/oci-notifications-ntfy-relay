package event

import (
	"cmp"
	"strings"
)

const cloudGuardPrefix = "com.oraclecloud.cloudguard."

func (n OCI) isCloudGuard() bool {
	return strings.HasPrefix(n.payload.str("eventType"), cloudGuardPrefix)
}

// cloudGuard formats a Cloud Guard problem event
// (https://docs.oracle.com/en-us/iaas/Content/cloud-guard/using/export-notifs-config.htm).
// data.resourceName is the problem's name and data.resourceId its OCID; the affected
// resource is in data.additionalDetails.
func (f Formatter) cloudGuard(payload object) Message {
	data := payload.object("data")
	details := data.object("additionalDetails")
	risk := strings.ToUpper(details.str("riskLevel"))
	problem := cmp.Or(data.str("resourceName"), details.str("problemType"), f.t("problem"))

	event := trimPrefixFold(payload.str("eventType"), cloudGuardPrefix)
	switch event {
	case "problemdetected":
		event = "detected"
	case "problemdismissed":
		event = "dismissed"
	case "problemremediated":
		event = "resolved"
	}

	tag := tagInfo
	word := ""
	switch {
	case event == "dismissed", event == "resolved":
		// A dismissed problem was not fixed, so the title says which of the two it is.
		tag, word = tagDone, strings.ToUpper(f.t(event))
	case risk == "CRITICAL":
		tag = tagCritical
	case risk == "HIGH":
		tag = tagWarning
	}

	lines := []string{
		cmp.Or(details.str("problemDescription"), f.field("problem", problem)),
		f.meta("OCI Cloud Guard",
			field{"risk", f.t(cmp.Or(risk, "UNKNOWN"))},
			field{"event", f.t(event)},
			field{"resource", details.str("resourceName")},
			field{"resource_type", details.str("resourceType")},
			field{"region", details.str("region")},
		),
	}
	lines = append(lines, f.details(
		field{"recommendation", details.str("problemRecommendation")},
		field{"compartment", data.str("compartmentName")},
		field{"status", details.str("status")},
		field{"first_detected", f.time(details.str("firstDetected"))},
		field{"last_detected", f.time(details.str("lastDetected"))},
		field{"problem_id", data.str("resourceId")},
	)...)
	return Message{Title: title(cmp.Or(word, f.state(tag)), problem), Text: text(lines), Tag: tag, Priority: priority(tag)}
}
