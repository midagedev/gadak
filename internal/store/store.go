// Package store owns the SQLite mirror: schema, migrations, transactions,
// full-text index and the derived fields the source does not provide.
//
// 0.x promises three things, documented in specs/000-product/data-model.md:
// the issues_full view plus the RECIPES queries, gadak sql stdout, and
// views open --keys - semantics. Everything else in the schema is
// documented so you can read it, not promised so you can build on it.
package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/fsperm"

	_ "modernc.org/sqlite" // pure-Go driver: the binary must build with CGO_ENABLED=0
)

// ErrNotFound means a single-row lookup (Detail, etc.) found no matching key.
// Callers map it to 404 / "not in the mirror"; store code still uses
// sql.ErrNoRows internally and wraps at the package boundary.
var ErrNotFound = errors.New("not found")

// ErrInvalidCursor means a pagination cursor did not parse. The server's
// history handler maps it to HTTP 400 by identity — errors.Is against this
// value, not message text (GDK-609) — so cursor parsing must return this
// sentinel and never a fresh errors.New with a similar sentence.
var ErrInvalidCursor = errors.New("invalid cursor")

// SchemaTooNewError means the file was migrated by a gadak that reads a later
// schema than this build does — the app and the CLI ship as separately
// versioned formulae, so one build opening the mirror once is enough to lock
// the other out of that workspace (GDK-498).
//
// It is a type, not a string, because more than one surface has to say the
// same true thing about it: nothing is lost, since the mirror is a cache the
// origin can rebuild. Recognise it with errors.As rather than matching text.
type SchemaTooNewError struct {
	Path      string // the mirror file
	Have      int    // schema version found in the file
	Supported int    // highest schema version this build migrates to
}

func (e *SchemaTooNewError) Error() string {
	return fmt.Sprintf("%s: mirror schema %d was written by a newer gadak (this build reads up to %d); "+
		"the mirror is a cache the origin can rebuild — run the newer gadak, or set this file aside and re-sync: "+
		"mv %s %s.bak && gadak sync",
		e.Path, e.Have, e.Supported, e.Path, e.Path)
}

// ForwardMigration says whether an open may move a mirror's schema forward.
// It is a parameter at the open boundary because the decision has one owner
// outside this package: the caller knows whether this binary is a release or
// a checkout build (skillinstall.IsDevBuild), and store must not import that
// knowledge (dev-lockout, GDK-1687).
type ForwardMigration int

const (
	// MigrateForward migrates a mirror behind this build up to head. Release
	// builds pass this: an installed upgrade must keep working with no prompt.
	MigrateForward ForwardMigration = iota
	// RefuseForward refuses the open of a behind mirror with
	// SchemaForwardRefusedError — reading a v44 file with v47 code is not
	// safe either. A dev build passes this so one `gadak status` from a
	// checkout cannot lock the installed release out of the workspace
	// (the 2026-09-09 incident: 44→46, 11,880 issues, full re-sync to
	// recover).
	RefuseForward
)

// String names the policy in test failures and logs.
func (f ForwardMigration) String() string {
	switch f {
	case MigrateForward:
		return "MigrateForward"
	case RefuseForward:
		return "RefuseForward"
	}
	return "ForwardMigration(" + strconv.Itoa(int(f)) + ")"
}

// OpenOptions is the open policy plus the facts the policy's errors print.
type OpenOptions struct {
	// ForwardMigration defaults to MigrateForward (the zero value), so
	// OpenOptions{} behaves exactly like Open.
	ForwardMigration ForwardMigration

	// BuildVersion is the caller's version string; it lands in
	// SchemaForwardRefusedError so the error says which build refused.
	BuildVersion string
}

// SchemaForwardRefusedError means this open refused to migrate a mirror
// forward because the binary is a dev build and the mirror may still belong
// to an installed release (dev-lockout). Migrating anyway would leave the file
// at a schema the release rejects with SchemaTooNewError — the lockout the
// refusal exists to prevent. Recognise it with errors.As.
type SchemaForwardRefusedError struct {
	Path         string // the mirror file
	Have         int    // schema version found in the file
	Head         int    // schema version this build would migrate this file to, holds applied
	BuildVersion string // the dev build's own version string
	// FullHead is len(migrations) at refusal time. Greater than Head exactly
	// when a localCopyMigrations hold lowered the target below the build's
	// own head, and then the message says so: a "writes 52" with no word
	// about the hold reads like this build's head is 52 (GDK-1933).
	FullHead int
}

func (e *SchemaForwardRefusedError) Error() string {
	bv := e.BuildVersion
	if bv == "" {
		bv = "unversioned"
	}
	hold := ""
	if e.FullHead > e.Head {
		hold = fmt.Sprintf(" (this build's head is %d — the copy migration is waiting on the local database)", e.FullHead)
	}
	return fmt.Sprintf("%s: this is a dev build (%s); the mirror is at schema %d, this build writes %d%s. "+
		"Migrating it forward would lock the installed release out of this workspace. "+
		"Either set GADAK_DEV_MIGRATE=1 and re-run to migrate it anyway, or work on a copy: %s",
		e.Path, bv, e.Have, e.Head, hold, e.copyHint())
}

// copyHint is the "work on a copy" recipe for the mirror's own directory.
func (e *SchemaForwardRefusedError) copyHint() string {
	return DevCopyHint(filepath.Dir(e.Path))
}

// DevCopyHint is the "work on a copy" recipe for a versioned file a dev
// build refused to migrate forward, derived from the workspace directory
// that owns it so it stays true without naming files that may not exist: a
// named profile is self-contained under profiles/<name> (its config.json
// travels with the directory), and the root profile's directory is itself
// a whole GADAK_HOME. rootDir is the directory to copy — the mirror's own,
// or the persist's workspace (its origin/ parent). The copy is still
// behind, so the recipe carries the same override once — after it, the
// copy is at head and opens without it. Shared by the mirror and persist
// refusals (GDK-1967) so the prose has one owner.
func DevCopyHint(rootDir string) string {
	if filepath.Base(filepath.Dir(rootDir)) == "profiles" {
		name := filepath.Base(rootDir)
		return fmt.Sprintf("cp -R %s %s-dev && GADAK_DEV_MIGRATE=1 gadak --workspace %s-dev status", rootDir, rootDir, name)
	}
	return fmt.Sprintf("cp -R %s %s-dev && GADAK_HOME=%s-dev GADAK_DEV_MIGRATE=1 gadak status", rootDir, rootDir, rootDir)
}

// DB is a handle on the mirror. Safe for concurrent use; writes are serialized.
type DB struct {
	sql           *sql.DB
	path          string
	schemaVersion int

	mu               sync.Mutex // process-local writer serialisation, see write()
	writeBusyRetries atomic.Uint64
}

// Now returns UTC now in config.ISOMilli. The server hands this value to
// clients as the `delta` cursor; see that constant for why milliseconds
// are required.
func Now() string { return time.Now().UTC().Format(config.ISOMilli) }

// Open opens or creates the mirror at path and migrates it forward. A database
// written by a newer gadak is refused rather than used.
//
// The data directory is created (and existing owner-writable dirs tightened)
// to 0700; an owner-locked directory (0555) is left locked. The DB file and
// any -wal/-shm sidecars are set to 0600. Chmod failures are logged and
// ignored so unsupported filesystems (or Windows) still work.
func Open(path string) (*DB, error) {
	return OpenWith(path, defaultOpenOptions())
}

// defaultOpen is the process-wide policy Open applies. The zero value is
// MigrateForward, so tests and tools that never set it get today's
// behaviour; a binary's main sets it once at boot (GDK-1687, dev-lockout) so
// every Open caller that cannot see the version — the workspace registry,
// the MCP server, originbind — inherits the dev-build refusal instead of
// each one needing the enum threaded through.
var (
	defaultOpenMu sync.RWMutex
	defaultOpen   OpenOptions
)

// SetDefaultOpenOptions installs the policy Open applies from now on.
// Call it once, at boot, before any workspace is opened.
func SetDefaultOpenOptions(opts OpenOptions) {
	defaultOpenMu.Lock()
	defer defaultOpenMu.Unlock()
	defaultOpen = opts
}

// defaultOpenOptions is the policy Open currently applies.
func defaultOpenOptions() OpenOptions {
	defaultOpenMu.RLock()
	defer defaultOpenMu.RUnlock()
	return defaultOpen
}

// DefaultOpenOptions is the process default Open and OpenArtifact apply —
// the policy a binary's main installed at boot (GDK-1687). The built-in
// origin reads it too, so "is this a dev build refusing forward moves" has
// one answer for both of a workspace's versioned files, gadak.db and
// issuetap.db, instead of two judgments that can drift (GDK-1967).
func DefaultOpenOptions() OpenOptions { return defaultOpenOptions() }

// OpenWith is Open with an explicit open policy. Everything else — directory
// and file modes, local.db handling, the too-new refusal — is exactly Open's.
func OpenWith(path string, opts OpenOptions) (*DB, error) {
	return open(path, opts, false)
}

// OpenArtifact opens a file this process is building as a standalone,
// shareable artifact — the snapshot pipeline's temp and published files
// (GDK-1934). Such an open never adopts, migrates or creates a local.db
// beside the file: connections get a private in-memory `local` instead
// (attachMemoryLocal), so the artifact's schema is decided by this build
// alone, not by whatever local.db sits in the output directory. The open
// policy is the process default, exactly like Open — an artifact build must
// not silently flip the dev-lockout decision either way.
func OpenArtifact(path string) (*DB, error) {
	return open(path, defaultOpenOptions(), true)
}

func open(path string, opts OpenOptions, artifact bool) (*DB, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := fsperm.EnsurePrivateDir(dir); err != nil {
			if errors.Is(err, fsperm.ErrChmod) {
				log.Printf("store: %v", err)
			} else {
				return nil, err
			}
		}
	}
	dsn := mirrorDSN(path)
	if artifact {
		dsn += "&" + ArtifactDSNParam + "=1"
	}
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db := &DB{sql: sqlDB, path: path}
	if !artifact {
		// Personal history is a sibling file (local.db), ATTACHed as `local`
		// by attachLocalHook on every connection. Create/migrate it first so
		// the hook finds the file; a failure here must not refuse the mirror.
		// The open policy travels with it — a refused open must leave both of
		// the workspace's versioned files where the release left them
		// (GDK-1806), and EnsureLocal cannot read that from the path.
		// An artifact owns no sibling local.db: there is nothing to ensure.
		if err := EnsureLocalWith(path, opts); err != nil {
			log.Printf("store: local.db: %v", err)
		}
	}
	if err := db.enforceForwardPolicy(opts); err != nil {
		sqlDB.Close()
		return nil, err
	}
	if err := db.migrate(); err != nil {
		sqlDB.Close()
		return nil, err
	}
	// After migrate: a copied or externally-produced database can carry an
	// items_fts whose DDL this build cannot write to (GDK-112). One row read
	// on a healthy mirror; a rebuild only when the shape disagrees.
	if err := db.repairItemsFTS(context.Background()); err != nil {
		sqlDB.Close()
		return nil, err
	}
	// After migrate so -wal/-shm (created on first use under WAL) are present
	// when they exist. SQLite mints new sidecars with the main file's mode, so
	// 0600 on the DB is enough for later writes; we still chmod any that exist.
	secureDBFiles(path)
	if !artifact {
		// And the sibling local.db — which an artifact open never touched:
		// beside an output path it may be a stranger's file, or not exist.
		secureDBFiles(LocalPath(path))
	}
	return db, nil
}

// secureDBFiles sets the mirror and its WAL/SHM sidecars to 0600 when present.
// Missing sidecars are ignored; chmod errors are warnings only.
func secureDBFiles(path string) {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := os.Chmod(p, 0o600); err != nil {
			log.Printf("store: chmod %s: %v", p, err)
		}
	}
}

func (db *DB) Close() error { return db.sql.Close() }

// QueryRow runs a single-row read on the mirror. It exists so a caller that
// already holds this connection (the CLI's staleness warning, GDK-314) does
// not open a second one — writes still go through the store API only.
func (db *DB) QueryRow(query string, args ...any) *sql.Row {
	return db.sql.QueryRow(query, args...)
}

// QueryRowContext is QueryRow with a deadline — for reads against a mirror
// another process owns, where a lock wait must not outlive the request
// (GDK-1032 cross-workspace hydration).
func (db *DB) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return db.sql.QueryRowContext(ctx, query, args...)
}

// Query runs a multi-row read on the same held connection (GDK-635 parent
// hierarchy hint). Same rule as QueryRow: do not open a second handle.
func (db *DB) Query(query string, args ...any) (*sql.Rows, error) {
	return db.sql.Query(query, args...)
}

// SchemaVersion is the migration level this binary applied.
func (db *DB) SchemaVersion() int { return db.schemaVersion }

// enforceForwardPolicy is the dev-lockout gate, applied before migrate(): under
// RefuseForward, a mirror this open would move forward is not migrated but
// refused — one open from a dev checkout must not decide a schema bump for a
// file an installed release still reads. "Would move" is targetVersion's
// answer, the same single owner migrate() applies (GDK-1933): a file this
// build holds one version short of head is not moved by opening it, so there
// is no bump to decide and nothing a release could be locked out of — the
// first shape this gate refused was a mirror the refusing build had itself
// just written. Two exceptions keep dev builds usable: a brand-new file never
// belonged to a release (created at head, as Open always did), and
// GADAK_DEV_MIGRATE=1 is the explicit operator override, logged so the
// migration leaves a trail on stderr.
func (db *DB) enforceForwardPolicy(opts OpenOptions) error {
	if opts.ForwardMigration != RefuseForward {
		return nil
	}
	ctx := context.Background()
	var have int
	if err := db.sql.QueryRowContext(ctx, "PRAGMA user_version").Scan(&have); err != nil {
		return err
	}
	if have >= len(migrations) {
		// Up to date, or ahead — migrate() owns the too-new error unchanged.
		return nil
	}
	want := db.targetVersion(ctx, have)
	if have >= want {
		// This open would apply nothing (at want, or held there by an
		// earlier open of any build), so the refusal's premise — that
		// migrating would lock a release out — does not hold.
		return nil
	}
	if have == 0 && db.emptyMirror(ctx) {
		return nil
	}
	if os.Getenv("GADAK_DEV_MIGRATE") != "1" {
		return &SchemaForwardRefusedError{Path: db.path, Have: have, Head: want, FullHead: len(migrations), BuildVersion: opts.BuildVersion}
	}
	log.Printf("store: migrating %s %d→%d under GADAK_DEV_MIGRATE", db.path, have, want)
	return nil
}

// emptyMirror reports whether the file holds no tables at all — the shape
// only a brand-new (or never-migrated) mirror has. user_version 0 with
// tables present is ambiguous provenance, not a fresh file.
func (db *DB) emptyMirror(ctx context.Context) bool {
	var n int
	return db.sql.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table'").Scan(&n) == nil && n == 0
}

// localCopyMigrations lists the mirror migrations that write into local.* —
// the copy class (v26, GDK-105; v53, GDK-1906). Each entry pairs the version
// the copy lands on with a probe for its local-side tables; migrate() holds
// a mirror whose probe fails one version below so the copy re-runs on a
// later Open instead of failing it. The third copy migration is one more
// line here, not a third if-statement in migrate — the same single-owner
// shape originScopedTables gave its list (GDK-418). Iteration order does not
// matter: a guard keys on the file's own user_version and its own probe,
// and a hold only lowers `want`.
var localCopyMigrations = []struct {
	version int
	ready   func(*DB, context.Context) bool
}{
	{personalStateCopyVersion, (*DB).localPersonalTablesReady},
	{apiUsageCopyVersion, (*DB).localAPIUsageReady},
}

// targetVersion is the single owner of "what schema version would this open
// take this file to": len(migrations), lowered by every applicable
// localCopyMigrations hold. migrate() applies it, and enforceForwardPolicy
// refuses on it (GDK-1933) — the two decisions must agree, or a build ends
// up refusing to re-open the very file it just held below head.
//
// A copy migration writes into local.* in the same transaction that advances
// user_version. When local.db cannot be attached or migrated, Open's contract
// still holds — a local.db failure "must not refuse the mirror" (see Open) —
// so each copy waits instead of failing: stay a version below it, and
// user_version still gates the copy onto the next Open once local answers.
// Nothing is lost in the gap; the mirror-side tables keep the rows because
// the copy migrations deliberately do not drop them.
func (db *DB) targetVersion(ctx context.Context, have int) int {
	want := len(migrations)
	for _, m := range localCopyMigrations {
		if want >= m.version && have < m.version && !m.ready(db, ctx) {
			want = m.version - 1
		}
	}
	return want
}

func (db *DB) migrate() error {
	ctx := context.Background()
	var have int
	if err := db.sql.QueryRowContext(ctx, "PRAGMA user_version").Scan(&have); err != nil {
		return err
	}
	if have > len(migrations) {
		return &SchemaTooNewError{Path: db.path, Have: have, Supported: len(migrations)}
	}
	want := db.targetVersion(ctx, have)
	db.schemaVersion = want
	// The hold is invisible in the file: user_version 52 could have come from
	// any build, and finding which one meant bisecting by directory
	// (GDK-1933). One line when this open writes below head because of a
	// hold. want+1 names the held copy: a hold only ever sets want to some
	// entry's version-1, and once one sticks the higher entries' want >=
	// version guard is false, so exactly one entry is the holder. Files
	// already resting at `want` print nothing: the hold re-derives on every
	// open, and a line per open of a held mirror is noise on a normal dev
	// session, the same measurement that made the local.db notices
	// once-per-path (GDK-596).
	if have < want && want < len(migrations) {
		log.Printf("store: %s: schema stops at %d, below this build's head %d — copy migration %d is waiting on the local database (attached and migrated for the copy); it runs on a later open",
			db.path, want, len(migrations), want+1)
	}
	if have == want {
		return nil
	}
	rewrote, err := db.migrateTx(ctx, have, want)
	if err != nil {
		return err
	}
	if rewrote {
		db.compactAfterRewrite(ctx)
	}
	return nil
}

// rewriteVersion is the one migration that rewrites most of the file
// (schemaV57 moves the large documents out of issues_raw and pages).
// rewriteNoticeBytes is the size below which that is too quick to mention.
const rewriteVersion = 57

var rewriteNoticeBytes int64 = 256 << 20 // var: a test crosses it with a small file

// planRewrite reports whether this open carries an existing mirror across
// rewriteVersion, and announces it when the file is large enough for a person
// to notice. It is called
// under the write lock with the level read there, so a process that only
// waited for another's migration plans nothing: it neither announces work it
// will not do, nor measures a volume the other's WAL has filled, nor
// compacts a second time. It refuses
// before anything is written when the volume cannot hold the rewrite: an
// out-of-space failure halfway would roll back cleanly and then fail the
// same way on every later open, with nothing saying why. Measured on a
// 2.06 GB mirror: 1.58 GB of WAL at the peak and a file 1.45 GB larger
// before compaction, so the floor is 1.5 times the file.
func (db *DB) planRewrite(have, want int) (bool, error) {
	if have == 0 || have >= rewriteVersion || want < rewriteVersion {
		return false, nil
	}
	fi, err := os.Stat(db.path)
	if err != nil {
		return false, nil
	}
	if fi.Size() < rewriteNoticeBytes {
		return true, nil // too quick to announce, compacted all the same
	}
	size := uint64(fi.Size())
	need := size + size/2
	if free, ok := volumeFree(filepath.Dir(db.path)); ok && free < need {
		return false, fmt.Errorf("store: %s: this version reorganises the cache once and needs about %s free on its volume to do it; %s is free. "+
			"Free the space and run gadak again, or delete the cache file and let the next sync refill it — nothing is lost, the origin has every row",
			db.path, HumanBytes(int64(need)), HumanBytes(int64(free)))
	}
	log.Printf("store: %s: reorganising the cache for this version (%s, one time) — this can take a minute; other gadak commands wait for it",
		db.path, HumanBytes(int64(size)))
	return true, nil
}

// compactAfterRewrite hands the pages the rewrite freed back to the volume.
// Best effort: a mirror that is not compacted is correct, only larger, and
// the free pages are reused as it grows. VACUUM builds a second copy and
// replays it through the WAL, so it is skipped when the volume is short, and
// its failure (another process holding the file) is a log line.
func (db *DB) compactAfterRewrite(ctx context.Context) {
	start := time.Now()
	db.mu.Lock()
	defer db.mu.Unlock()
	if _, err := db.sql.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		log.Printf("store: %s: checkpoint after reorganising: %v", db.path, err)
	}
	fi, err := os.Stat(db.path)
	if err != nil {
		return
	}
	size := uint64(fi.Size())
	if free, ok := volumeFree(filepath.Dir(db.path)); ok && free < 2*size {
		log.Printf("store: %s: reorganised; not compacting (%s free, %s needed) — the file stays %s and reuses the space as it grows",
			db.path, HumanBytes(int64(free)), HumanBytes(int64(2*size)), HumanBytes(int64(size)))
		return
	}
	if _, err := db.sql.ExecContext(ctx, `VACUUM`); err != nil {
		log.Printf("store: %s: reorganised; compacting skipped: %v", db.path, err)
		return
	}
	if _, err := db.sql.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		log.Printf("store: %s: checkpoint after compacting: %v", db.path, err)
	}
	after := size
	if fi, err := os.Stat(db.path); err == nil {
		after = uint64(fi.Size())
	}
	log.Printf("store: %s: cache reorganised (%s -> %s, compacted in %s)",
		db.path, HumanBytes(int64(size)), HumanBytes(int64(after)), time.Since(start).Round(time.Second))
}

// volumeFree is diskFree behind a seam, so a test can stand in a short volume.
var volumeFree = diskFree

// migrationWait bounds how long an open waits for another process's
// migration. The rewrite holds the write lock for tens of seconds on a large
// mirror; busy_timeout alone (5s) made every gadak command started meanwhile
// fail with "database is locked".
const migrationWait = 5 * time.Minute

// migrateTx reports whether this process carried the file across the
// rewrite (and so owes it the compaction).
func (db *DB) migrateTx(ctx context.Context, have, want int) (rewrote bool, err error) {
	deadline := time.Now().Add(migrationWait)
	said := false
	for {
		rewrote, err = db.migrateOnce(ctx, want)
		if err == nil || !sqliteBusy(err) || time.Now().After(deadline) {
			return rewrote, err
		}
		if !said {
			log.Printf("store: %s: another gadak process is upgrading this cache (schema %d -> %d) — waiting for it", db.path, have, want)
			said = true
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (db *DB) migrateOnce(ctx context.Context, want int) (rewrote bool, err error) {
	err = db.write(ctx, func(tx *sql.Tx) error {
		rewrote = false // a retried attempt starts over
		// Read the level again under the write lock: the read in migrate
		// was taken before it, and a second process that migrated in
		// between left nothing to do. Replaying from the stale number ran
		// a migration twice ("table already exists").
		var have int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&have); err != nil {
			return err
		}
		if have >= want {
			return nil
		}
		plan, err := db.planRewrite(have, want)
		if err != nil {
			return err
		}
		rewrote = plan
		// The identity temp views read issues_full, which several migrations
		// drop and rebuild; a temp view outliving its table fails the whole
		// migration (GDK-1438, whoami.go). Down for the duration, back up on
		// this same connection before the transaction ends.
		if err := dropIdentityViews(tx); err != nil {
			return err
		}
		for i := have; i < want; i++ {
			if _, err := tx.Exec(migrations[i]); err != nil {
				return fmt.Errorf("migration %d: %w", i+1, err)
			}
			// v15: derive pages.excerpt from body_adf for rows already mirrored.
			if i+1 == 15 {
				if err := backfillPageExcerpts(tx); err != nil {
					return fmt.Errorf("migration 15 backfill: %w", err)
				}
			}
			// v16: derive item_refs (page↔issue text cross-refs) for existing rows.
			if i+1 == 16 {
				if err := backfillItemRefs(tx); err != nil {
					return fmt.Errorf("migration 16 backfill: %w", err)
				}
			}
			// v43: derive started_at / cycle_hours / last_activity_at and
			// sweep open_blockers for existing rows (flow.go).
			if i+1 == 43 {
				if err := backfillFlow(tx); err != nil {
					return fmt.Errorf("migration 43 backfill: %w", err)
				}
			}
			// v48: recognise the sprint changelog rows an existing mirror
			// stored under the site's custom field id, then derive the
			// carry-over columns from them (flow.go).
			if i+1 == 48 {
				if err := backfillCarryover(tx); err != nil {
					return fmt.Errorf("migration 48 backfill: %w", err)
				}
			}
			// v49: recompute the reopen triple under the rule that grew an
			// inprogress→new axis — backfillFlow again, so a
			// migrated mirror and a freshly synced one agree.
			if i+1 == 49 {
				if err := backfillFlow(tx); err != nil {
					return fmt.Errorf("migration 49 backfill: %w", err)
				}
			}
			// v51: derive the flagged/blocked columns from the changelog rows
			// already normalised to `flagged` (flow.go). Pre-v51 rows under a
			// per-site custom field id are not guessed at here — see schemaV51
			// — and, unlike v48, an issue with no readable rows is left NULL
			// rather than claimed as never flagged (GDK-1805, hence the
			// migration's own entry point rather than BackfillBlockedTx).
			if i+1 == 51 {
				if err := backfillBlockedMigration(tx); err != nil {
					return fmt.Errorf("migration 51 backfill: %w", err)
				}
			}
			// v59: the carry-over rule grew the sprint an issue was created in
			// (GDK-2184), and the index holds NFC (GDK-2187).
			if i+1 == 59 {
				if err := backfillCarryover(tx); err != nil {
					return fmt.Errorf("migration 59 backfill: %w", err)
				}
				if err := reindexDecomposed(ctx, tx); err != nil {
					return fmt.Errorf("migration 59 index: %w", err)
				}
			}
		}
		// user_version is the migration level; sync_state.schema_version is the
		// documented mirror of it and has to move with it.
		if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", want)); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE sync_state SET schema_version = ?`, want); err != nil {
			return err
		}
		return createIdentityViewsTx(tx)
	})
	if err != nil {
		rewrote = false
	}
	return rewrote, err
}

// mirrorDSN is the Open DSN. _txlock=immediate makes BeginTx take the write
// lock up front so a read-then-write callback cannot upgrade a deferred
// transaction (that upgrade returns SQLITE_BUSY without consulting
// busy_timeout). modernc.org/sqlite v1.56.0: driver.go documents _txlock,
// sqlite.go stores it as conn.beginMode, tx.go issues "begin "+beginMode.
func mirrorDSN(path string) string {
	return "file:" + path + "?" + strings.Join([]string{
		"_pragma=busy_timeout(5000)",
		"_pragma=journal_mode(WAL)",
		"_pragma=foreign_keys(1)",
		"_pragma=synchronous(NORMAL)",
		"_txlock=immediate",
	}, "&")
}

// writeBusyAttempts is 2 because each attempt can already block for the 5s
// busy_timeout. One retry covers SQLITE_BUSY_SNAPSHOT (which does not wait)
// and a writer that dropped the lock on the timeout edge. A third attempt
// would stack another 5s onto a request that already waited 10s.
const writeBusyAttempts = 2

// writeBusyBackoff is 1% of busy_timeout(5000). Code 5 has already waited 5s;
// code 517 returns immediately and needs a beat for the other transaction
// to commit.
const writeBusyBackoff = 50 * time.Millisecond

// sqliteCodeError is the modernc.org/sqlite v1.56.0 *Error surface: Code()
// returns the SQLite result code. That driver's Error() string appends
// " (SQLITE_BUSY)" only for primary 5, so 517 is "database is locked (517)"
// with no suffix — do not match the prose.
type sqliteCodeError interface {
	error
	Code() int
}

func sqliteBusy(err error) bool {
	var se sqliteCodeError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code() {
	case 5: // SQLITE_BUSY
		return true
	case 517: // SQLITE_BUSY_SNAPSHOT
		return true
	default:
		return false
	}
}

func retryBusy(ctx context.Context, retries *atomic.Uint64, fn func() error) error {
	var last error
	for attempt := 1; attempt <= writeBusyAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		last = fn()
		if last == nil || !sqliteBusy(last) || attempt == writeBusyAttempts {
			// GDK-754: every busy write() result names the holder, so
			// sync's death path and the mirror-stale warning share one
			// sentence without each caller wrapping on its own.
			return WithBusyHint(last)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		retries.Add(1)
		timer := time.NewTimer(writeBusyBackoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return WithBusyHint(last)
}

// write runs fn in a transaction. db.mu serialises writers in this process.
// Other processes (serve, desktop, CLI, plugins) are separate connections:
// SQLite's lock, busy_timeout, BEGIN IMMEDIATE, and a bounded SQLITE_BUSY
// retry cover those. Short overlapping writes are fine; the failure mode this
// retry exists for is another process holding the write lock.
//
// Mirror-content writes that must move the ETag go through mutate, not write:
// write does not bump sync_state.version. Local.db (visits, saved views),
// bookkeeping (RecordSync, watermarks, sync_runs) and schema migrations
// stay here because a version bump would be wrong, not forgotten (GDK-579).
func (db *DB) write(ctx context.Context, fn func(*sql.Tx) error) error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return retryBusy(ctx, &db.writeBusyRetries, func() error {
		return db.writeOnce(ctx, fn)
	})
}

// mutate is the only path that writes mirrored content and advances
// sync_state.version. fn runs inside write(); if it succeeds, each returned
// source id is bumped once. Returning no sources is how a no-op (unchanged
// upsert, empty delete) leaves the ETag alone. bumpVersion is not called
// from anywhere else, so a new mirror writer cannot forget the ETag
// (GDK-562 / GDK-579).
func (db *DB) mutate(ctx context.Context, fn func(tx *sql.Tx) ([]string, error)) error {
	return db.write(ctx, func(tx *sql.Tx) error {
		sources, err := fn(tx)
		if err != nil {
			return err
		}
		seen := make(map[string]struct{}, len(sources))
		for _, id := range sources {
			if id == "" {
				continue
			}
			if _, ok := seen[id]; ok {
				continue
			}
			seen[id] = struct{}{}
			if err := bumpVersion(tx, id, db.schemaVersion); err != nil {
				return err
			}
		}
		return nil
	})
}

func (db *DB) writeOnce(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// WriteBusyRetries is how many times write() has retried SQLITE_BUSY (5 or
// 517) on this handle. Same shape as PoolStats: a cheap accessor, no logs.
func (db *DB) WriteBusyRetries() uint64 {
	return db.writeBusyRetries.Load()
}

// nz maps an absent string to SQL NULL. data-model.md defines NULL as "unknown
// or absent", which is what the documented COALESCE queries assume.
func nz(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nzInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// jsonArray keeps array columns json_each-able: absent is "[]", never NULL.
func jsonArray(v []string) string {
	if len(v) == 0 {
		return "[]"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func jsonObject(v map[string]any) string {
	if len(v) == 0 {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func jsonRaw(v json.RawMessage) any {
	if len(v) == 0 {
		return nil
	}
	return string(v)
}

func parseArray(s *string) []string {
	out := []string{}
	if s == nil || *s == "" {
		return out
	}
	_ = json.Unmarshal([]byte(*s), &out)
	if out == nil {
		out = []string{}
	}
	return out
}

func rawOrNull(s *string) json.RawMessage {
	if s == nil || *s == "" {
		return nil
	}
	return json.RawMessage(*s)
}

// RewritePending reports whether opening the mirror at path will run the
// one-time rewrite a person can notice (see planRewrite): the file exists, is
// large enough, and sits below rewriteVersion. It reads the level from the
// file header instead of opening the database, so a caller can ask before the
// open that would block on it — the desktop app does, to put a window up
// first. Any doubt answers false: the open itself still decides.
func RewritePending(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() < rewriteNoticeBytes {
		return false
	}
	// SQLite header: magic at 0, user_version big-endian at offset 60.
	var hdr [64]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil || string(hdr[:16]) != "SQLite format 3\x00" {
		return false
	}
	have := int(binary.BigEndian.Uint32(hdr[60:64]))
	return have > 0 && have < rewriteVersion
}
