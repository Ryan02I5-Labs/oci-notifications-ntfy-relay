package event

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// OCI Monitoring leaves a dynamic variable such as {{metricValues}} as literal text when it
// has no value. The triple-brace form turns off HTML escaping
// (https://docs.oracle.com/en-us/iaas/Content/Monitoring/Tasks/update-alarm-dynamic-variables.htm).
var (
	unresolvedVariable = regexp.MustCompile(`\{\{\{[^{}\n]*\}\}\}|\{\{[^{}\n]*\}\}`)
	repeatedSpace      = regexp.MustCompile(`\s{2,}`)
)

const resetExplanation = "The metric stopped reporting, so the alarm ended without a confirmed recovery." +
	" Check that the resource is healthy. Its text from when it fired:"

// alarm formats an OCI Monitoring alarm
// (https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-format.htm), and any
// message that no other formatter knows.
func (f Formatter) alarm(payload object, raw string) Message {
	metadata := payload.first("alarmMetaData")
	severity := strings.ToUpper(payload.str("severity"))
	kind := strings.ToUpper(payload.str("type"))
	click := metadata.str("alarmUrl")
	// Each candidate is cleaned before the choice, so a body made only of unresolved
	// variables gives way to the summary.
	summary := cmp.Or(dropUnresolved(payload.str("body")), dropUnresolved(metadata.str("alarmSummary")))

	recovered := kind == "OK" || kind == "FIRING_TO_OK"
	// RESET ends an alarm because its metric stopped reporting. The resource needs a check,
	// so it is not silent like a recovery, unless the alarm was silent too.
	reset := kind == "RESET"

	rank := alarmLevel(severity)
	switch {
	case recovered:
		rank = done
	case reset && rank != info:
		rank = notice
	}
	word := f.t(levels[rank].word)
	if reset {
		word = f.t("RESET")
	}

	// The title carries the state of an ended alarm and the severity of a firing one; the
	// metadata line adds only the other.
	shownSeverity, shownState := f.t(severity), ""
	if shownSeverity == word {
		shownSeverity = ""
	}
	if !recovered && !reset {
		shownState = f.alarmType(kind)
	}
	meta := f.meta("OCI Alarm",
		field{"severity", shownSeverity},
		field{"state", shownState},
		field{"metric_streams", metricStreams(payload, metadata)},
		field{"region", payload.str("region")},
		field{"time", f.time(payload.str("timestamp"))},
	)

	// A phone may show only the first line, and the title does not say which resource it is.
	lines := f.details(field{"resource", f.resources(metadata)})
	switch {
	case recovered:
		// An alarm has one body for all its messages, so here it would still describe the
		// problem as present. The title says what recovered.
		lines = append(lines, meta)
	case summary == "":
		lines = append(lines, meta, raw)
	case reset:
		lines = append(lines, f.t(resetExplanation), summary, meta)
	default:
		lines = append(lines, summary, meta)
	}
	lines = append(lines, f.details(field{"alarm_url", click})...)

	name := cmp.Or(dropUnresolved(payload.str("title")), f.t("OCI notification"))
	message := f.message(rank, word, name, lines)
	message.Click = click
	return message
}

// alarmLevel returns the level of a firing alarm. Text that is not an alarm has no severity.
func alarmLevel(severity string) level {
	switch severity {
	case "CRITICAL":
		return critical
	case "ERROR":
		return failure
	case "INFO":
		return info
	default:
		return warning
	}
}

func (f Formatter) alarmType(kind string) string {
	switch kind {
	case "OK_TO_FIRING", "REPEAT":
		return f.t(kind)
	default:
		return kind
	}
}

// resources names the resources that an alarm is about, from the dimensions of its metric
// streams. It is "" when no dimension holds a name.
func (f Formatter) resources(metadata object) string {
	const limit = 3
	var names []string
	streams, _ := metadata["dimensions"].([]any)
	for _, stream := range streams {
		dimensions, _ := stream.(map[string]any)
		name := resourceName(dimensions)
		if name == "" || slices.Contains(names, name) {
			continue
		}
		if len(names) == limit {
			return f.list(append(names, ellipsis))
		}
		names = append(names, name)
	}
	return f.list(names)
}

// resourceName looks for the two dimensions in which OCI's services put a resource's name, such
// as Compute (https://docs.oracle.com/en-us/iaas/Content/Compute/References/computemetrics.htm)
// and API Gateway (https://docs.oracle.com/en-us/iaas/Content/APIGateway/Reference/apigatewaymetrics.htm).
// Oracle's message example spells the first one resourceDisplayname.
func resourceName(dimensions object) string {
	for _, wanted := range []string{"resourceDisplayName", "resourceName"} {
		for _, key := range slices.Sorted(maps.Keys(dimensions)) {
			if name := dimensions.str(key); name != "" && strings.EqualFold(key, wanted) {
				return name
			}
		}
	}
	return ""
}

// metricStreams returns how many metric streams a message stands for when there are several.
// A split message stands for one, but in most of Oracle's examples it counts all of them
// (https://docs.oracle.com/en-us/iaas/Content/Monitoring/alarm-message-examples.htm). They have
// notificationType next to alarmMetaData, Oracle's parameter reference lists it inside.
func metricStreams(payload, metadata object) string {
	kind := cmp.Or(payload.str("notificationType"), metadata.str("notificationType"))
	if strings.HasPrefix(kind, "Split") {
		return ""
	}
	total, _ := metadata["totalMetricsFiring"].(json.Number)
	if count, err := total.Int64(); err != nil || count < 2 {
		return ""
	}
	return total.String()
}

// dropUnresolved removes dynamic variables that have no value, with the " | " separators
// around them.
func dropUnresolved(value string) string {
	lines := strings.Split(strings.ReplaceAll(value, "\r\n", "\n"), "\n")
	for i, line := range lines {
		if !unresolvedVariable.MatchString(line) {
			continue
		}
		var kept []string
		for _, part := range splitSeparator(unresolvedVariable.ReplaceAllString(line, "")) {
			part = strings.TrimSpace(repeatedSpace.ReplaceAllString(part, " "))
			if strings.Trim(part, " .,;:。，；：") != "" {
				kept = append(kept, part)
			}
		}
		lines[i] = strings.Join(kept, " | ")
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// splitSeparator splits on a single "|". "||" is an operator in alarm queries, not a separator.
func splitSeparator(line string) []string {
	var parts []string
	start := 0
	for i := range len(line) {
		if line[i] != '|' || i > 0 && line[i-1] == '|' || i+1 < len(line) && line[i+1] == '|' {
			continue
		}
		parts = append(parts, line[start:i])
		start = i + 1
	}
	return append(parts, line[start:])
}
