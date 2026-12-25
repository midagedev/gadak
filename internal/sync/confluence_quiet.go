package sync

import (
	"sync"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
)

// quietSpaceAfter is how long a space goes without a page or comment change
// before a watch loop stops asking it on every tick. Measured on a real
// workspace: 26 of 102 spaces had changed in the last seven days, and 58 had
// not changed in six months — all 102 were asked every minute.
const quietSpaceAfter = 7 * 24 * time.Hour

// quietScanEvery is how often a quiet space is walked by the reconcile scan
// (deletions, moves, attachment and comment sets). An active space is walked
// on every reconcile.
const quietScanEvery = 24 * time.Hour

// wikiMemo is what one Watch loop remembers about its quiet spaces between
// ticks: when it last asked them and when it last scanned them. A one-shot
// pass has none and asks every space, so `gadak sync` is the way to see a
// quiet space's change now.
type wikiMemo struct {
	mu       sync.Mutex
	lastAsk  time.Time
	lastScan time.Time
	// answered is the child listing each page was last read for, and when:
	// see pageFetchGate.answered.
	answered map[string]answeredListing
	now      func() time.Time // the clock, swapped in tests
}

type answeredListing struct {
	listing string
	at      time.Time
}

// answers returns the listings answered within quietScanEvery and forgets the
// older ones, so that a page is still read once a day.
func (m *wikiMemo) answers() map[string]string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]string{}
	for id, a := range m.answered {
		if m.clock().Sub(a.at) >= quietScanEvery {
			delete(m.answered, id)
			continue
		}
		out[id] = a.listing
	}
	return out
}

func (m *wikiMemo) remember(asked map[string]string) {
	if m == nil || len(asked) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.answered == nil {
		m.answered = map[string]answeredListing{}
	}
	for id, listing := range asked {
		m.answered[id] = answeredListing{listing, m.clock()}
	}
}

func (m *wikiMemo) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// due reports whether every has passed since *last. A zero *last is the
// loop's first pass: due. It does not mark the turn as taken; done does, once
// the pass has asked. A pass that fails on an active space first would
// otherwise spend the quiet ones' turn, an hour or a day, without asking them.
func (m *wikiMemo) due(last *time.Time, now time.Time, every time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return last.IsZero() || now.Sub(*last) >= every
}

// took marks a turn as taken, when this pass had one.
func took(turn func()) {
	if turn != nil {
		turn()
	}
}

func (m *wikiMemo) done(last *time.Time, at time.Time) {
	m.mu.Lock()
	*last = at
	m.mu.Unlock()
}

func (m *wikiMemo) reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.lastAsk, m.lastScan = time.Time{}, time.Time{}
	m.answered = nil
	m.mu.Unlock()
}

// planQuiet decides which incremental spaces this pass leaves alone. A space
// is quiet when the mirror holds no page or comment change in it newer than
// quietSpaceAfter; quiet spaces are asked once per quietSpaceIntervalSec
// instead of once per tick, and scanned once per quietScanEvery instead of on
// every reconcile. The two answers land on the pass as quietSkipAsk and
// quietSkipScan — nil when nothing is held back.
//
// Nothing is held back without a loop memory (a one-shot pass), when the
// setting is at or under the sync interval (the way back to asking every
// space every tick), or when the mirror cannot say when its spaces last
// changed. The bound this puts on staleness is the setting, and only for a
// space that had been still for a week.
func (p *confluencePass) planQuiet(incremental []string) {
	m := p.opts.wikiMemo
	every := time.Duration(p.cfg.EffectiveQuietSpaceIntervalSec()) * time.Second
	if m == nil || every <= time.Duration(p.cfg.EffectiveSyncIntervalSec())*time.Second {
		return
	}
	last, err := p.db.ConfluenceSpaceLastActivity(p.ctx, ConfluenceSourceID)
	if err != nil {
		p.opts.logf("confluence: quiet spaces not told apart (%v) — asking every space", err)
		return
	}
	now := m.clock()
	cutoff := now.Add(-quietSpaceAfter).UTC().Format(config.TimeMilli)
	quiet := map[string]bool{}
	for _, key := range incremental {
		// A space with no page at all has no activity to report: quiet.
		if jira.ISOTime(last[key]) < cutoff {
			quiet[key] = true
		}
	}
	if len(quiet) == 0 {
		return
	}
	if m.due(&m.lastAsk, now, every) {
		p.quietNow = quiet
		p.quietAsked = func() { m.done(&m.lastAsk, now) }
		p.opts.logf("confluence: asking %d quiet spaces (no change in %s; asked every %s)", len(quiet), quietSpaceAfter, every)
	} else {
		p.quietSkipAsk = quiet
	}
	if p.opts.Reconcile {
		if m.due(&m.lastScan, now, max(quietScanEvery, every)) {
			p.quietScanned = func() { m.done(&m.lastScan, now) }
		} else {
			p.quietSkipScan = quiet
		}
	}
}

// incrementalChunks is the pass's incremental rounds: the active spaces, and
// — when they are due — the quiet ones in chunks of their own. Kept apart so
// a quiet space's old watermark never becomes the floor an active chunk is
// asked over.
func (p *confluencePass) incrementalChunks(incremental []string) []spaceChunk {
	p.planQuiet(incremental)
	var active, quiet []string
	for _, key := range incremental {
		switch {
		case p.quietSkipAsk[key]:
		case p.quietNow[key]:
			quiet = append(quiet, key)
		default:
			active = append(active, key)
		}
	}
	return append(chunkConfluenceSpaces(active, p.wms), chunkConfluenceSpaces(quiet, p.wms)...)
}
