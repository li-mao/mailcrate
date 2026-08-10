// Package shanghai centralizes the Asia/Shanghai calendar-date helpers used
// across the service, mail, and store layers so the business-day timezone is
// defined exactly once.
package shanghai

import (
	"fmt"
	"time"
	_ "time/tzdata"
)

// DateLayout is the canonical calendar date format.
const DateLayout = "2006-01-02"

// Location is the business-day timezone for mailbox lifecycles and quotas.
var Location = mustLoadLocation()

func mustLoadLocation() *time.Location {
	location, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		panic(fmt.Sprintf("load required Asia/Shanghai timezone: %v", err))
	}
	return location
}

// Date formats an instant as an Asia/Shanghai calendar date.
func Date(instant time.Time) string {
	return instant.In(Location).Format(DateLayout)
}

// ParseDate parses a canonical YYYY-MM-DD date in Asia/Shanghai and rejects
// non-canonical inputs such as "2026-8-1" or "2026-02-30".
func ParseDate(value string) (time.Time, error) {
	parsed, err := time.ParseInLocation(DateLayout, value, Location)
	if err != nil || parsed.Format(DateLayout) != value {
		return time.Time{}, fmt.Errorf("invalid Shanghai date %q", value)
	}
	return parsed, nil
}

// DayStart returns the Asia/Shanghai midnight of the instant's calendar day.
func DayStart(instant time.Time) time.Time {
	local := instant.In(Location)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, Location)
}

// Covers reports whether a rental window [start, end) includes day. All three
// values are canonical YYYY-MM-DD dates, so string comparison is chronological.
func Covers(day, start, end string) bool {
	return day >= start && day < end
}
