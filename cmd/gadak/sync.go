package main

// gadak sync — mirrors Jira into SQLite; Confluence runs when configured.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/fields"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
)

func cmdSync(args []string) error {
	fs := newFlagSet("sync")
	full := fs.Bool("full", false, "force a full sync")
	watch := fs.Bool("watch", false, "keep syncing on an interval")
	source := fs.String("source", "all", "which source to sync: jira, linear, confluence, or all")
	ifStale := fs.String("if-stale", "", "sync a source only when its last successful run is older than DUR (e.g. 15m, 1h) or its last run failed")
	concurrency := fs.Int("concurrency", syncer.DefaultFetchConcurrency,
		fmt.Sprintf("parallel width for per-item origin fetches, 1 to %d (1 is the old serial behaviour)", syncer.MaxFetchConcurrency))
	issue := fs.String("issue", "", "import or refresh one issue by key, even one outside the synced projects (e.g. PROJ-123)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	issueSet := false
	fs.Visit(func(f *flag.Flag) { issueSet = issueSet || f.Name == "issue" })
	if issueSet && strings.TrimSpace(*issue) == "" {
		// A script's unset variable must not turn into a whole sync pass.
		return usageError("sync", "--issue needs a key, e.g. --issue PROJ-123")
	}
	if issueSet && (*full || *watch || *ifStale != "" || *source != "all") {
		return usageError("sync", "--issue cannot be combined with --full, --watch, --if-stale or --source")
	}
	switch *source {
	case "jira", "linear", "confluence", "all":
	default:
		return fmt.Errorf("unknown --source %q (want jira, linear, confluence, or all)", *source)
	}
	if *watch && *ifStale != "" {
		return usageError("sync", "--watch and --if-stale cannot be combined")
	}
	var staleEvery time.Duration
	ifStaleRaw := strings.TrimSpace(*ifStale)
	if ifStaleRaw != "" {
		d, err := time.ParseDuration(ifStaleRaw)
		if err != nil {
			return usageError("sync", fmt.Sprintf("invalid --if-stale %q (want a duration like 15m or 1h)", *ifStale))
		}
		// GDK-2055: "0s" parses, so "want a duration" did not say what was
		// wrong. A threshold of zero or less means "always", which is what
		// the flag's absence already does.
		if d <= 0 {
			return usageError("sync", fmt.Sprintf(`invalid --if-stale %q (must be positive; plain "gadak sync" always runs one pass)`, *ifStale))
		}
		staleEvery = d
	}
	if *concurrency < 1 || *concurrency > syncer.MaxFetchConcurrency {
		return usageError("sync", fmt.Sprintf("invalid --concurrency %d (want 1 to %d)", *concurrency, syncer.MaxFetchConcurrency))
	}
	// The fetch-pool width (GDK-1673), read once per pass. Set before any
	// pass so the watch loop inherits it too.
	syncer.FetchConcurrency = *concurrency
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if cfg.SyncFrozen() {
		return frozenSyncError()
	}
	// HasCredential is the single configured-or-not owner and now counts a
	// Linear apiKey. A Linear-only profile is legitimate.
	if !cfg.HasCredential() {
		return config.ErrNotConfigured
	}
	db, err := openStore()
	if err != nil {
		return err
	}
	defer db.Close()

	opts := syncer.Options{Full: *full, Log: func(s string) { log.Print(s) }}
	if issueSet {
		return syncOneIssue(cfg, db, *issue)
	}
	if *watch {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		// Same reload seam as serve: a `sync --watch` left running all day must
		// notice a settings edit, not mirror yesterday's scope until restarted.
		opts.Reload = config.Load
		return translateFrozen(syncer.Watch(ctx, cfg, db, opts))
	}
	runJira := *source == "all" || *source == "jira"
	runLinear := (*source == "all" || *source == "linear") && cfg.Linear != nil
	runConf := (*source == "all" || *source == "confluence") && cfg.Confluence != nil
	if !cfg.HasAtlassianCredential() {
		if *source == "jira" || *source == "confluence" && cfg.Confluence != nil {
			// Asked for by name: running nothing and exiting 0 would read as
			// a pass that found no changes (GDK-2045).
			return fmt.Errorf("this workspace has no Jira site, so there is no %s source to sync — `gadak sync` runs what it has", *source)
		}
		// Linear-only profile: HasCredential admitted it; the Jira and
		// Confluence passes still need the Atlassian credential.
		runJira, runConf = false, false
	}
	if *source == "linear" && cfg.Linear == nil {
		return fmt.Errorf("linear is off for this workspace — add a \"linear\" block (apiKey, optional teamIds) to config.json")
	}
	if *source == "confluence" && cfg.Confluence == nil {
		// `gadak config set` works on every workspace kind; `gadak init
		// --spaces` is refused on a paired one (GDK-1276).
		return fmt.Errorf("confluence is off for this workspace — turn it on with `gadak config set confluence.enabled true`\n(then `gadak config set confluence.spaces '[\"ENG\",\"PROD\"]'` to narrow it), or in Settings → Sources")
	}
	if staleEvery > 0 {
		now := time.Now()
		ctx := context.Background()
		var fresh []string
		skipFresh := func(id string, run *bool) error {
			if !*run {
				return nil
			}
			st, err := db.SyncState(ctx, id)
			if err != nil {
				return err
			}
			if syncStale(derefOrEmpty(st.SyncedAt, ""), derefOrEmpty(st.LastError, ""), now, staleEvery) {
				return nil
			}
			*run = false
			fresh = append(fresh, id+" synced "+relativeAge(derefOrEmpty(st.SyncedAt, ""), now))
			return nil
		}
		if err := skipFresh(syncer.SourceID, &runJira); err != nil {
			return err
		}
		if err := skipFresh(syncer.LinearSourceID, &runLinear); err != nil {
			return err
		}
		if err := skipFresh(syncer.ConfluenceSourceID, &runConf); err != nil {
			return err
		}
		if !runJira && !runLinear && !runConf && len(fresh) > 0 {
			fmt.Printf("sync: fresh — %s (threshold %s)\n", strings.Join(fresh, ", "), ifStaleRaw)
			return nil
		}
	}
	if runJira {
		res, err := syncer.Run(context.Background(), cfg, db, opts)
		if err != nil {
			// GDK-485: the stored last_error is already folded (sync.record);
			// the printed line gets the same first sentence.
			return translateFrozen(origin.FoldPairedError(cfg, store.WithBusyHint(err)))
		}
		kind := "incremental"
		if res.Full {
			kind = "full"
		}
		unchanged := ""
		if res.Skips > 0 {
			unchanged = fmt.Sprintf(" (%d unchanged)", res.Skips)
		}
		fmt.Printf("%s sync: fetched %d, changed %d, deleted %d%s, watermark %s\n",
			kind, res.Fetched, res.Changed, res.Deleted, unchanged, res.Watermark)
	}
	if runLinear {
		lres, err := syncer.RunLinear(context.Background(), cfg, db, opts)
		if err != nil {
			if runJira {
				log.Printf("linear sync failed: %v", err)
			}
			return translateFrozen(store.WithBusyHint(err))
		}
		kind := "incremental"
		if lres.Full {
			kind = "full"
		}
		fmt.Printf("linear %s sync: fetched %d, changed %d, watermark %s\n",
			kind, lres.Fetched, lres.Changed, lres.Watermark)
	}
	if runConf {
		cres, err := syncer.RunConfluence(context.Background(), cfg, db, opts)
		if err != nil {
			if runJira {
				// Jira already succeeded; log confluence failure but still exit non-zero.
				log.Printf("confluence sync failed: %v", err)
			}
			return translateFrozen(store.WithBusyHint(err))
		}
		kind := "incremental"
		if cres.Full {
			kind = "full"
		}
		// bodies/unchanged is the tick's body-read tally: a quiet tick over an
		// unchanged wiki must read 0 bodies. It is printed so "how many bodies
		// did that tick fetch?" is answerable from the command (GDK-113).
		fmt.Printf("confluence %s sync: fetched %d pages (%d bodies read, %d unchanged), changed %d, watermark %s\n",
			kind, cres.Fetched, cres.PageBodies, cres.PageSkips, cres.Changed, cres.Watermark)
	}
	printProjectScopeWarnings(cfg, db)
	return nil
}

// syncOneIssue runs the same single-issue re-read a write uses
// (syncer.RefreshIssue): a key read with no project filter, stored through the
// scheduled sync's mapping. The issue need not be in the configured scope.
func syncOneIssue(cfg *config.Config, db *store.DB, key string) error {
	ctx := context.Background()
	key = fields.CanonicalKey(key)
	src, err := db.KeySource(ctx, key)
	if err != nil {
		return store.WithBusyHint(err)
	}
	if src == "" && !cfg.HasAtlassianCredential() {
		// A key this mirror has never seen names no source; a workspace with
		// only a Linear credential has one answer.
		if !cfg.HasLinearCredential() {
			return fmt.Errorf("sync --issue needs a tracker: %w", config.ErrNotConfigured)
		}
		src = syncer.LinearSourceID
	}
	err = syncer.RefreshIssue(ctx, cfg, db, key, src)
	if errors.Is(err, syncer.ErrNotFound) {
		return fmt.Errorf("%s not found on this workspace's origin (it does not exist, or this credential cannot see it)", key)
	}
	if err != nil {
		return translateFrozen(origin.FoldPairedError(cfg, store.WithBusyHint(err)))
	}
	fmt.Printf("synced %s\n", key)
	return nil
}

// syncStale reports whether --if-stale should run this source. last_error
// always retries, regardless of age; a missing or unparseable SyncedAt is
// never-synced; a successful run older than threshold is stale. Equal to
// threshold is fresh (the same > comparison warnIfStale uses).
func syncStale(syncedAt, lastErr string, now time.Time, threshold time.Duration) bool {
	if lastErr != "" {
		return true
	}
	if syncedAt == "" {
		return true
	}
	t, ok := config.ParseTimestamp(syncedAt)
	if !ok {
		return true
	}
	return now.Sub(t) > threshold
}

// frozenSyncError is the CLI translation of sync.ErrFrozen: cause plus how
// to unfreeze. config.Path is the on-disk file (internal/config/config.go).
func frozenSyncError() error {
	path := "config.json"
	if p, err := config.Path(); err == nil && p != "" {
		path = p
	}
	return fmt.Errorf("this workspace is frozen — nothing goes to the origin, syncs or writes (config \"frozen\": true in %s); unfreeze with `gadak config set frozen false`", path)
}

func translateFrozen(err error) error {
	if errors.Is(err, syncer.ErrFrozen) {
		return frozenSyncError()
	}
	return err
}
