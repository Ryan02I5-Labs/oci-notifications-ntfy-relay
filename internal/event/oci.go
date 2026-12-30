package event

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// OCI is a message that OCI Notifications delivered.
type OCI struct {
	payload object
	raw     string
}

// ParseOCI reads a delivered message. OCI Notifications can deliver any text, so a body
// that is not a JSON object is kept and shown as it came.
func ParseOCI(body []byte) OCI {
	raw := strings.TrimSpace(string(body))
	payload, err := parseObject([]byte(raw))
	if err != nil {
		payload = nil
	}
	return OCI{payload: payload, raw: raw}
}

// SequenceID identifies the message across deliveries, or is "" when it has no identity.
//
// OCI Notifications delivers at least once. Oracle asks the consumer to de-duplicate on
// dedupeKey and timestampEpochMillis for alarms and on eventID for events
// (https://docs.oracle.com/en-us/iaas/Content/Notification/Concepts/notificationbestpractices.htm).
// ntfy accepts [-_A-Za-z0-9]{1,64}, so the identity is hashed.
func (n OCI) SequenceID() string {
	identity := ""
	// Most of Oracle's event examples spell it eventID, some eventId
	// (https://docs.oracle.com/en-us/iaas/Content/Events/Reference/eventsproducers.htm).
	if id := cmp.Or(n.payload.str("eventID"), n.payload.str("eventId")); id != "" {
		identity = "event|" + id
	} else {
		// Oracle's message examples spell it dedupeKey, its parameter reference dedupekey.
		key := cmp.Or(n.payload.str("dedupeKey"), n.payload.str("dedupekey"))
		millis := n.payload.str("timestampEpochMillis")
		if number, ok := n.payload["timestampEpochMillis"].(json.Number); ok && !strings.ContainsAny(number.String(), ".eE") {
			millis = number.String()
		}
		if key == "" || millis == "" {
			return ""
		}
		identity = "alarm|" + key + "|" + millis + "|" + n.payload.str("type")
	}
	sum := sha256.Sum256([]byte(identity))
	return "oci-" + hex.EncodeToString(sum[:])[:40]
}

// ManagedInstanceID returns the instance that an OS Management Hub event is about. It is
// "" for every other message.
func (n OCI) ManagedInstanceID() string {
	if !n.isOSMH() {
		return ""
	}
	return n.payload.object("data").str("resourceId")
}

// FromOCI formats a message from OCI Notifications. The instance adds details to an OS
// Management Hub event; it is nil when it is not known.
func (f Formatter) FromOCI(n OCI, instance *ManagedInstance) Message {
	var message Message
	switch {
	case n.isOSMH():
		message = f.osmh(n.payload, instance)
		message.Source = "osmh"
	case n.isCloudGuard():
		message = f.cloudGuard(n.payload)
		message.Source = "cloud-guard"
	case n.isEvent():
		message = f.ociEvent(n.payload)
		message.Source = "events"
	default:
		message = f.alarm(n.payload, n.raw)
		message.Source = "monitoring"
	}
	return message
}
