package audit

import (
	"maps"
	"slices"
	"time"
)

// EventAlert is a detection, written to the stream of the event that raised
// it.
const EventAlert = "artex.alert"

// AlertSeverity is artex.alert.severity, the five-level detection severity.
type AlertSeverity string

const (
	AlertInfo     AlertSeverity = "info"
	AlertNotice   AlertSeverity = "notice"
	AlertWarning  AlertSeverity = "warning"
	AlertHigh     AlertSeverity = "high"
	AlertCritical AlertSeverity = "critical"
)

var alertSeverities = []AlertSeverity{AlertInfo, AlertNotice, AlertWarning, AlertHigh, AlertCritical}

func (s AlertSeverity) rank() int { return slices.Index(alertSeverities, s) }

// Severity is the record's OTel severity: info and notice are INFO, warning
// is WARN, high and critical are ERROR.
func (s AlertSeverity) Severity() Severity {
	switch s {
	case AlertInfo, AlertNotice:
		return SeverityInfo
	case AlertHigh, AlertCritical:
		return SeverityError
	default:
		return SeverityWarn
	}
}

// Rule is the security_rule.* fields. Name is the signal code, such as
// scope.out, and with the identity and registered domain it is the key
// repeats are deduplicated on.
type Rule struct {
	Name        string
	Description string
	Category    string
}

// Alert is a detection. Reason becomes the record's body. Detectors see raw
// values, but an alert carries only rule ids, sizes, hosts and digests such
// as HMAC: never a secret, credential or request content, in Reason or Attrs.
type Alert struct {
	Time           time.Time
	Rule           Rule
	Severity       AlertSeverity
	Reason         string
	Identity       string
	Domain         string
	SubjectEventID string
	ExchangeID     string
	// Attrs holds the detector's own fields.
	Attrs map[string]any
	// NoDedup writes every occurrence in full, for alerts whose details
	// matter each time, such as audit.tamper, or that their source already
	// rate-limits. It is still counted.
	NoDedup bool
}

// Event is the alert as an artex.alert record, without the dedup counters
// Log.Alert adds.
func (a Alert) Event() Event {
	attrs := make(map[string]any, len(a.Attrs)+8)
	maps.Copy(attrs, a.Attrs)
	attrs["security_rule.name"] = a.Rule.Name
	attrs["security_rule.description"] = a.Rule.Description
	attrs["security_rule.category"] = a.Rule.Category
	attrs["artex.alert.severity"] = string(a.Severity)
	for k, v := range map[string]string{
		"artex.identity":          a.Identity,
		"artex.registered_domain": a.Domain,
		"artex.subject_event_id":  a.SubjectEventID,
		"artex.exchange_id":       a.ExchangeID,
	} {
		if v != "" {
			attrs[k] = v
		}
	}
	return Event{Time: a.Time, Severity: a.Severity.Severity(), Name: EventAlert, Body: a.Reason, Attrs: attrs}
}
