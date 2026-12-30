package event

import (
	"cmp"
	"strings"
)

const (
	osmhPrefix  = "com.oraclecloud.osmh."
	osmhExploit = osmhPrefix + "createevent.exploitattempt"
)

// osmhLabels names the event types that are routine or have a rule of their own
// (https://docs.oracle.com/en-us/iaas/osmh/doc/oci-events.htm).
var osmhLabels = map[string]string{
	osmhExploit: "Exploit attempt",
	osmhPrefix + "refreshsoftwareonmanagedinstance":             "Refresh software inventory",
	osmhPrefix + "createevent.softwareupdate.updateallpackages": "Update all packages job",
	osmhPrefix + "createevent.softwareupdate.updatebugfix":      "Update bugfix packages job",
	osmhPrefix + "createevent.softwareupdate.updateenhancement": "Update enhancement packages job",
	osmhPrefix + "createevent.softwareupdate.updateother":       "Update other packages job",
	osmhPrefix + "createevent.softwareupdate.updatepackages":    "Update selected packages job",
	osmhPrefix + "createevent.softwareupdate.updatesecurity":    "Update security packages job",
}

// ManagedInstance is what OS Management Hub knows about an instance.
type ManagedInstance struct {
	Name           string
	OS             string
	Updates        Updates
	RebootRequired bool
	// SecurityErrata and Packages are a few examples, not the full lists.
	SecurityErrata []string
	Packages       []string
}

// Updates counts the updates that are available for an instance.
type Updates struct {
	Total, Security, Bugfix, Enhancement, Other int
}

func (n OCI) isOSMH() bool {
	return strings.EqualFold(n.payload.str("source"), "osmh") || strings.HasPrefix(n.payload.str("eventType"), osmhPrefix)
}

// osmh formats an OS Management Hub event.
func (f Formatter) osmh(payload object, instance *ManagedInstance) Message {
	data := payload.object("data")
	kind := payload.str("eventType")
	label := cmp.Or(f.t(osmhLabels[kind]), trimPrefixFold(kind, osmhPrefix), f.t("OSMH event"))

	name := cmp.Or(data.str("resourceName"), data.str("resourceId"))
	what, os, reboot := label, "", ""
	extra := f.details(field{"resource_id", data.str("resourceId")})
	if instance != nil {
		name = cmp.Or(instance.Name, name)
		what = f.field("updates", f.updates(instance.Updates))
		os = instance.OS
		reboot = f.t("no")
		if instance.RebootRequired {
			reboot = f.t("yes")
		}
		extra = f.details(
			field{"security_errata", f.list(instance.SecurityErrata)},
			field{"package_examples", f.list(instance.Packages)},
		)
	}

	rank := osmhLevel(kind)
	next := "review this managed instance in OCI OS Management Hub before scheduling maintenance."
	word := ""
	switch {
	case kind == osmhExploit:
		next = "review the managed instance and investigate the related security advisory before changing packages."
	case rank == info && instance != nil && instance.Updates.Total == 0:
		rank, word = done, f.t("COMPLETED")
	}

	lines := []string{what, f.meta("OCI OS Management Hub",
		field{"object", name},
		field{"event", label},
		field{"time", f.time(cmp.Or(payload.str("eventTime"), payload.str("time")))},
		field{"os", os},
		field{"reboot_required", reboot},
	)}
	lines = append(lines, extra...)
	lines = append(lines, f.field("next_hop", f.t(next)))
	title := label
	if name != "" {
		title = name + f.t(": ") + label
	}
	return f.message(rank, word, title, lines)
}

func osmhLevel(kind string) level {
	switch strings.TrimPrefix(kind, osmhPrefix) {
	case "createevent.exploitattempt":
		return critical
	case "createevent.kerneloops",
		"createevent.managementstation.setmanagementstationhealthstate.unavailable",
		"createevent.managementstation.setmanagementstationhealthstate.unhealthy":
		return failure
	}
	switch {
	case strings.Contains(kind, "crash"), strings.Contains(kind, "fail"), strings.Contains(kind, "error"):
		// Also catches failures that Oracle adds later.
		return failure
	case osmhLabels[kind] != "":
		return info
	default:
		return notice
	}
}

func (f Formatter) updates(updates Updates) string {
	parts := []string{f.count("%d total", updates.Total), f.count("%d security", updates.Security)}
	if updates.Bugfix > 0 {
		parts = append(parts, f.count("%d bugfix", updates.Bugfix))
	}
	if updates.Enhancement > 0 {
		parts = append(parts, f.count("%d enhancement", updates.Enhancement))
	}
	if updates.Other > 0 {
		parts = append(parts, f.count("%d other", updates.Other))
	}
	return f.list(parts)
}
