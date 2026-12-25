package sync

import (
	"context"
	"sync"
	"time"
	_ "time/tzdata" // zone names must load on Windows, which ships none

	"github.com/midagedev/gadak/internal/jira"
)

// zoneMemo remembers the zone Jira reads a bare JQL time in: the one in the
// account's profile, on Cloud, Server and the built-in tracker alike. The
// offset of an `updated` stamp is not it. A stamp carries the offset the
// profile had when it was written, and on Server the server's own (GDK-2145,
// GDK-2146). A Watch loop keeps the memo, so a quiet tick spends no request;
// a reconcile reads the profile again.
type zoneMemo struct {
	mu    sync.Mutex
	known bool           // the origin has answered, if only with a refusal
	loc   *time.Location // nil: the profile names no zone this machine knows
}

// refresh has the next resolve read the profile again. The old answer stays
// until a new one arrives.
func (m *zoneMemo) refresh() {
	m.mu.Lock()
	m.known = false
	m.mu.Unlock()
}

// reset forgets the answer too: another credential is another profile.
func (m *zoneMemo) reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.known, m.loc = false, nil
	m.mu.Unlock()
}

// resolve returns the zone, or nil when it cannot be told.
func (m *zoneMemo) resolve(ctx context.Context, c *jira.Client, opts Options) *time.Location {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.known {
		return m.loc
	}
	me, err := c.Myself(ctx)
	if err != nil {
		opts.logf("time zone: the profile could not be read (%v)", err)
		m.known = !passing(err)
		return m.loc
	}
	m.known, m.loc = true, nil
	if me.TimeZone != "" {
		if m.loc, err = time.LoadLocation(me.TimeZone); err != nil {
			m.loc = nil
			opts.logf("time zone: %v", err)
		}
	}
	return m.loc
}

const jqlMinute = "2006/01/02 15:04"

// clockFloor puts t on the zone's clock so that every reading of the minute
// lies at or before t. The hour that comes twice when summer time ends has
// two readings, and the origin does not say which one it takes.
func clockFloor(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	for {
		if _, last := readings(t); !last.After(t) {
			return t
		}
		t = t.Add(-30 * time.Minute)
	}
}

// clockCeil is the other bound: no reading of the minute lies before t.
func clockCeil(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	for {
		if first, _ := readings(t); !first.Before(t) {
			return t
		}
		t = t.Add(30 * time.Minute)
	}
}

// readings are the first and last instants the zone's clock shows as it does
// at t. Clocks go back by an hour, on Lord Howe Island by half of one.
func readings(t time.Time) (first, last time.Time) {
	first, last = t, t
	const wall = "2006-01-02 15:04:05"
	for d := -2 * time.Hour; d <= 2*time.Hour; d += 30 * time.Minute {
		if o := t.Add(d); o.Format(wall) == t.Format(wall) {
			if o.Before(first) {
				first = o
			}
			if o.After(last) {
				last = o
			}
		}
	}
	return first, last
}
