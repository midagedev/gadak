// Package calendar is the single owner of "which calendar day is this?".
//
// Two stored shapes exist:
//
//   - Instant — created_at, updated_at, resolved_at, status_changed_at,
//     reopened_at, assignee_changed_at. UTC timestamps. The calendar day is
//     the day in the given zone (local for the UI / Match).
//   - Date — duedate. A YYYY-MM-DD calendar date stored as written. Never
//     parse it as UTC midnight.
//
// Go and the web (web/src/lib/calendar.ts) implement the same rules.
// Explain reports the decision so a mismatch is observable.
package calendar

import (
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
)

// Kind selects how a stored value is read.
type Kind int

const (
	// Instant is a UTC timestamp (RFC3339 / ISO-8601).
	Instant Kind = iota
	// Date is a calendar day stored as YYYY-MM-DD.
	Date
)

func (k Kind) String() string {
	if k == Date {
		return "date"
	}
	return "instant"
}

// Zone is the calendar used for Instant → day. Date values ignore it.
type Zone struct {
	loc *time.Location
}

// Local is the process local zone (the viewer's zone in the UI / CLI).
func Local() Zone { return Zone{time.Local} }

// UTC is the UTC zone.
func UTC() Zone { return Zone{time.UTC} }

// In wraps a location. nil falls back to Local.
func In(loc *time.Location) Zone {
	if loc == nil {
		return Local()
	}
	return Zone{loc}
}

// Named loads an IANA zone (tests pin Asia/Seoul so CI UTC cannot hide a miss).
func Named(name string) (Zone, error) {
	loc, err := time.LoadLocation(name)
	if err != nil {
		return Zone{}, err
	}
	return Zone{loc}, nil
}

func (z Zone) locOrLocal() *time.Location {
	if z.loc == nil {
		return time.Local
	}
	return z.loc
}

// Location is the zone as the time package takes it.
func (z Zone) Location() *time.Location { return z.locOrLocal() }

// Name is the IANA / Local identifier Explain reports.
func (z Zone) Name() string {
	return z.locOrLocal().String()
}

// Decision is one Day conversion, for tests and debugging.
type Decision struct {
	Raw         string `json:"raw"`
	Kind        string `json:"kind"`
	Zone        string `json:"zone"`
	CalendarDay string `json:"calendar_day"`
	OK          bool   `json:"ok"`
}

// Explain reports how Day classified raw.
func Explain(raw string, kind Kind, z Zone) Decision {
	d := Decision{Raw: raw, Kind: kind.String(), Zone: z.Name()}
	day, ok := Day(raw, kind, z)
	d.CalendarDay = day
	d.OK = ok
	return d
}

// Day returns YYYY-MM-DD for raw, or false when it cannot be read.
func Day(raw string, kind Kind, z Zone) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if kind == Date {
		return dateOnly(raw)
	}
	if ymd, ok := dateOnly(raw); ok && len(raw) == 10 {
		// Date-only string passed as Instant: do not parse as UTC midnight.
		return ymd, true
	}
	t, ok := parseInstant(raw)
	if !ok {
		return dateOnly(raw)
	}
	return t.In(z.locOrLocal()).Format("2006-01-02"), true
}

// InRange is an inclusive compare. A bound is a day (YYYY-MM-DD, compared
// after Day) or, on an Instant, a UTC time as FormatInstant writes it.
// An empty raw fails when any bound is set; with no bounds it still passes.
func InRange(raw string, kind Kind, from, to string, z Zone) bool {
	if strings.TrimSpace(raw) == "" {
		return strings.TrimSpace(from) == "" && strings.TrimSpace(to) == ""
	}
	day, ok := Day(raw, kind, z)
	if !ok {
		return false
	}
	return (from == "" || compareBound(raw, day, kind, from, z) >= 0) &&
		(to == "" || compareBound(raw, day, kind, to, z) <= 0)
}

func compareBound(raw, day string, kind Kind, bound string, z Zone) int {
	if kind == Instant && len(bound) > len("2006-01-02") {
		at, okAt := instantOf(raw, z)
		limit, okLimit := parseInstant(bound)
		if okAt && okLimit {
			return at.Compare(limit)
		}
	}
	return strings.Compare(day, bound)
}

// instantOf reads raw as a point in time; a bare day is its first moment in z.
func instantOf(raw string, z Zone) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if t, err := time.ParseInLocation("2006-01-02", raw, z.locOrLocal()); err == nil {
		return t, true
	}
	return parseInstant(raw)
}

// FirstMoment and LastMoment are the instants a range bound stands for: a day
// begins at midnight in z and ends one millisecond before the next.
func FirstMoment(bound string, z Zone) (time.Time, bool) { return instantOf(bound, z) }

func LastMoment(bound string, z Zone) (time.Time, bool) {
	t, ok := instantOf(bound, z)
	if ok && len(bound) == len("2006-01-02") {
		t = t.AddDate(0, 0, 1).Add(-time.Millisecond)
	}
	return t, ok
}

// FormatInstant is the range bound for a point in time, to the millisecond the
// origins stamp.
func FormatInstant(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// FormatDay is YYYY-MM-DD of t in z. compileDate uses this so JQL
// startOfDay() / -7d land on the same calendar the matcher uses.
func FormatDay(t time.Time, z Zone) string {
	return t.In(z.locOrLocal()).Format("2006-01-02")
}

func dateOnly(raw string) (string, bool) {
	if len(raw) < 10 {
		return "", false
	}
	ymd := raw[:10]
	if _, err := time.Parse("2006-01-02", ymd); err != nil {
		return "", false
	}
	return ymd, true
}

func parseInstant(raw string) (time.Time, bool) {
	// The ISO spellings — including the Jira no-colon stamps this table
	// used to reject outright (GDK-1130) — come from the single parse
	// owner. The space-separated shapes are this package's own and are
	// added here, beside the owner, never inside it.
	if t, ok := config.ParseTimestamp(raw); ok {
		return t, true
	}
	for _, layout := range []string{
		"2006-01-02 15:04:05Z07:00",
		"2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
