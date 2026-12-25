package main

// gadak snapshot — writes a shareable mirror copy (no personal tables, no credentials).

import (
	"fmt"
	"os"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/snapshot"
	"github.com/midagedev/gadak/internal/store"
)

// cmdSnapshot writes a shareable mirror copy (no personal tables, no credentials).
// See specs/000-product/contracts/sync.md "Snapshot generation".
//
// Flags may appear before or after <out.db> (same ergonomics as `gadak sql`).
func cmdSnapshot(args []string) error {
	const snapshotUsage = "usage: gadak snapshot <out.db> [--from db] [--spread 90d] [--scale N] [--seed N] [--now RFC3339] [--force]"
	fs := newFlagSet("snapshot")
	from := fs.String("from", "", "source database path (default: this workspace's mirror)")
	spread := fs.String("spread", "", "restate timestamps across this window, keeping every issue's own order (e.g. 90d)")
	scale := fs.Int("scale", 0, "clone issues onto new keys until the snapshot holds this many")
	seed := fs.Int64("seed", 1, "reserved for --scale determinism")
	nowArg := fs.String("now", "", "pin the clock to an RFC3339 timestamp for reproducible builds")
	force := fs.Bool("force", false, "overwrite out.db if it already exists")
	deriveSprints := fs.Bool("derive-sprints", false, "invent sprints from fix versions named 'Sprint N' when the source has none (demo fixture)")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("snapshot", fs))
		return nil
	}
	pos, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageError("snapshot", snapshotUsage)
	}
	// --now pins the clock the spread window ends at, so a snapshot can be
	// rebuilt byte-for-byte. Left unset, a snapshot is dated now, which is what
	// keeps a regenerated demo from looking abandoned.
	var now time.Time
	if *nowArg != "" {
		t, err := time.Parse(time.RFC3339, *nowArg)
		if err != nil {
			return fmt.Errorf("--now %q: want RFC3339 (e.g. 2026-08-05T00:00:00Z)", *nowArg)
		}
		now = t
	}
	out := pos[0]
	src := *from
	if src == "" {
		path, err := config.DBPath()
		if err != nil {
			return err
		}
		src = path
	}
	var window time.Duration
	if *spread != "" {
		d, err := snapshot.ParseWindow(*spread)
		if err != nil {
			return err
		}
		window = d
	}
	res, err := snapshot.Build(snapshot.Options{
		From:   src,
		Out:    out,
		Spread: window,
		Scale:  *scale,
		Seed:   *seed,
		Force:  *force,
		Now:    now,

		DeriveSprints: *deriveSprints,
	})
	if err != nil {
		return err
	}
	extra := ""
	if res.Spread > 0 {
		extra = fmt.Sprintf(", spread %s", res.Spread)
	}
	if *scale > 0 {
		extra += fmt.Sprintf(", scale %d", *scale)
		// GDK-1558: clones rotate assignee and priority through the source's
		// own values, weighted so the output keeps the source's shape. Saying
		// so here is what makes "did it rotate, and over what" answerable from
		// the command that did it rather than from SQLite.
		if res.Assignees > 0 && res.Priorities > 0 {
			extra += fmt.Sprintf(" (%d assignees × %d priorities, histogram-weighted over %d)",
				res.Assignees, res.Priorities, res.SequenceLen)
		}
	}
	fmt.Printf("snapshot %s: %d issues, %d comments, %d changelog%s (%s)\n",
		res.Path, res.Issues, res.Comments, res.Changelog, extra, store.HumanBytes(res.Bytes))
	// GDK-1739: how work moves through the file that was just written. Printed
	// unconditionally rather than behind a flag — the fixture shipped for weeks
	// with two-month-old WIP beside a one-day cycle time, and nothing in the
	// pipeline said so out loud.
	fmt.Println(res.Flow.String())
	if res.RestrictedIssues+res.RestrictedComments > 0 {
		fmt.Fprintf(os.Stderr, "warning: %s holds restricted content (issues with a security level: %d, restricted comments: %d); anybody you give the file to can read it\n",
			res.Path, res.RestrictedIssues, res.RestrictedComments)
	}
	return nil
}
