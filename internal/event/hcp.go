package event

import (
	"cmp"
	"fmt"
	"strings"
)

// FromHCP formats an HCP Terraform notification
// (https://developer.hashicorp.com/terraform/cloud-docs/api-docs/notification-configurations/workspace#notification-payload).
// Run notifications describe the event in notifications[]; workspace notifications, such as
// assessment:drifted, use trigger, message and details.
func (f Formatter) FromHCP(body []byte) (Message, error) {
	raw := strings.TrimSpace(string(body))
	payload, err := parseObject([]byte(raw))
	if err != nil {
		return Message{}, fmt.Errorf("unexpected HCP Terraform payload: %w", err)
	}
	notification := payload.first("notifications")
	details := payload.object("details")
	reason := notification.str("message")
	trigger := cmp.Or(notification.str("trigger"), payload.str("trigger"))
	workspace := cmp.Or(payload.str("workspace_name"), details.str("workspace_name"))
	organization := cmp.Or(payload.str("organization_name"), details.str("organization_name"))
	// A run from version control carries the whole commit message; its subject is enough.
	message, _, _ := strings.Cut(cmp.Or(payload.str("run_message"), payload.str("message"), reason), "\n")
	message = strings.TrimSpace(message)

	if strings.EqualFold(trigger, "verification") {
		id := payload.str("notification_configuration_id")
		target := cmp.Or(trimPrefixFold(message, "Verification of"), workspace, id, f.t("notification"))
		lines := []string{
			cmp.Or(message, f.t("HCP Terraform notification verification")),
			f.meta("HCP Terraform", field{"trigger", "verification"}, field{"organization", organization}, field{"workspace", workspace}),
		}
		lines = append(lines, f.details(field{"notification_configuration_id", id})...)
		return Message{Source: "hcp-terraform", Title: title(f.t("TEST NOTIFICATION"), target), Text: text(lines), Tag: tagInfo, Priority: prioritySilent}, nil
	}

	status := notification.str("run_status")
	tag := hcpTag(strings.ToLower(status), strings.ToLower(trigger))
	word := f.state(tag)
	reason = cmp.Or(reason, status)

	var lines []string
	if tag == tagWaiting {
		// HCP's own reason ("Cost Estimated - Needs Confirmation") names a stage of the run,
		// not what to do.
		reason = ""
		lines = append(lines, f.t("The run waits for confirmation: confirm or discard the apply (or override the policy check) in HCP Terraform."))
	}
	if tag == tagDone {
		// Nothing was reported broken before a finished run, so it is not a recovery.
		word = f.t("COMPLETED")
	}
	if message != "" {
		lines = append(lines, message)
	}
	lines = append(lines, f.meta("HCP Terraform", field{"status", status}, field{"trigger", trigger}))
	if message == "" {
		lines = append(lines, firstRunes(raw, maxRaw))
	}
	url := payload.str("run_url")
	lines = append(lines, f.details(field{"organization", organization}, field{"run_id", payload.str("run_id")}, field{"run_url", url})...)

	// The reason comes first because a phone cuts a long title at the end.
	what := cmp.Or(workspace, f.t("HCP Terraform notification"))
	if reason != "" {
		what = reason + " · " + what
	}
	return Message{Source: "hcp-terraform", Title: title(word, what), Text: text(lines), Tag: tag, Priority: priority(tag), Click: url}, nil
}

// hcpTag looks at both the run status and the trigger, because a run:needs_attention
// notification can carry a status such as "planned".
func hcpTag(status, trigger string) string {
	either := func(word string) bool {
		return strings.Contains(status, word) || strings.Contains(trigger, word)
	}
	switch {
	case either("error"):
		return tagCritical
	case either("attention"):
		return tagWaiting
	case status == "applied", status == "planned_and_finished", status == "completed",
		status == "" && strings.Contains(trigger, "completed"):
		return tagDone
	default:
		return tagInfo
	}
}
