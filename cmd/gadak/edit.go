package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/create"
	"github.com/midagedev/gadak/internal/fields"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/jirafields"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
	"github.com/midagedev/gadak/internal/transition"
)

const editUsage = "usage: gadak edit <KEY> [--summary S] [-m <text|->|--adf-file F] [--force-plain] [--label +x|-x]... [--component +x|-x]... [--fix-version +id-or-name|-id-or-name]... [--type NAME-or-id] [--priority NAME-or-id] [--due YYYY-MM-DD|none] [--parent KEY|none] [--field alias=value]... [--json] [--dry-run] | --batch - [--dry-run]"

// fieldFlagUsage is the FlagSet description for create/edit --field.
// Parse rule matches parseTransitionFieldFlags: JSON if valid, otherwise a string.
const fieldFlagUsage = "configured field alias=value; JSON is parsed, otherwise a string. Repeat the flag to add values to a multi-valued field; an option is matched by id or display label"

func cmdEdit(args []string) error {
	fs := newFlagSet("edit")
	summary := fs.String("summary", "", "replace the summary")
	text := fs.String("m", "", "replace the description with markdown; `-` reads stdin; empty clears")
	forcePlain := fs.Bool("force-plain", false, "with -m: replace or clear a description that has formatting markdown cannot carry (panels, media, mentions, colours), or that somebody changed since your copy was read, anyway — what is there is discarded")
	adfFile := fs.String("adf-file", "", "replace the description with an ADF JSON document file, sent to the origin as it is (the raw round trip: `gadak issue KEY --json` → description_adf → edit); exclusive with -m and --force-plain")
	var labels labelFlags
	fs.Var(&labels, "label", "`+name` or `-name` (repeatable)")
	var components labelFlags
	fs.Var(&components, "component", "`+name` or `-name` (repeatable)")
	var fixVersions labelFlags
	fs.Var(&fixVersions, "fix-version", "`+id-or-name` or `-id-or-name` (repeatable)")
	typeFlag := fs.String("type", "", "issue type name or id from the issue's project createmeta")
	priority := fs.String("priority", "", "priority name or id")
	due := fs.String("due", "", "due date (YYYY-MM-DD); `none` clears")
	parent := fs.String("parent", "", "parent issue key; `none` clears")
	var fieldFlags labelFlags
	fs.Var(&fieldFlags, "field", fieldFlagUsage)
	asJSON := fs.Bool("json", false, "emit JSON")
	dryRun := fs.Bool("dry-run", false, "print the request this edit would send and exit; nothing reaches the origin")
	batch := fs.String("batch", "", "JSON lines from stdin (`-` only); each object needs key, plus any edit axis")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("edit", fs))
		return nil
	}
	pos, err := parseAround(fs, args)
	if err != nil {
		return err
	}

	var hasSummary, hasM, hasLabel, hasComponent, hasFixVersion, hasType, hasPriority, hasParent, hasDue, hasField bool
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "summary":
			hasSummary = true
		case "m":
			hasM = true
		case "label":
			hasLabel = true
		case "component":
			hasComponent = true
		case "fix-version":
			hasFixVersion = true
		case "type":
			hasType = true
		case "priority":
			hasPriority = true
		case "parent":
			hasParent = true
		case "due":
			hasDue = true
		case "field":
			hasField = true
		}
	})
	hasADF := *adfFile != ""
	if hasADF && (hasM || *forcePlain) {
		return usageError("edit", "usage: gadak edit: --adf-file is exclusive with -m and --force-plain — the file is the whole description, sent as it is")
	}

	if *batch != "" {
		if hasADF {
			return usageError("edit", "usage: gadak edit: --adf-file is a single-key write; --batch takes description text per line")
		}
		if err := rejectBatchFlag(*batch, func() string {
			if hasM {
				return *text
			}
			return ""
		}()); err != nil {
			return err
		}
		if len(pos) != 0 {
			return usageError("edit", "usage: gadak edit: --batch and a key are mutually exclusive")
		}
		base, err := parseEditChange(hasSummary, hasM, hasLabel, hasComponent, hasFixVersion, hasType, hasPriority, hasParent, hasDue, hasField,
			*summary, *text, *typeFlag, *priority, *due, *parent, labels, components, fixVersions, fieldFlags)
		if err != nil {
			return err
		}
		base.forcePlain = *forcePlain
		return runEditBatch(*asJSON, *dryRun, base)
	}

	if len(pos) != 1 {
		return usageError("edit", editUsage)
	}
	key := fields.CanonicalKey(pos[0])

	if !hasSummary && !hasM && !hasADF && !hasLabel && !hasComponent && !hasFixVersion && !hasType && !hasPriority && !hasParent && !hasDue && !hasField {
		return usageError("edit", editUsage)
	}
	var adfRaw json.RawMessage
	if hasADF {
		adfRaw, err = readADFFile(*adfFile)
		if err != nil {
			return fmt.Errorf("edit %s: %w", key, err)
		}
	}

	body := *text
	if hasM && body == "-" {
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		body = string(buf)
		// GDK-1360: an empty stdin on `-m -` is almost always the step
		// before this one having failed (a sed that errored, a file that was
		// never written), and the write it would perform is the destructive
		// one — the description replaced by nothing, with the ordinary
		// success line as the only output. Clearing stays available, spelled
		// as itself.
		if strings.TrimSpace(body) == "" {
			return fmt.Errorf("edit %s: -m - read an empty stdin — the description would be cleared; pass -m '' to clear it on purpose (--force-plain too if it is formatted)", key)
		}
	}
	ch, err := parseEditChange(hasSummary, hasM, hasLabel, hasComponent, hasFixVersion, hasType, hasPriority, hasParent, hasDue, hasField,
		*summary, body, *typeFlag, *priority, *due, *parent, labels, components, fixVersions, fieldFlags)
	if err != nil {
		return err
	}
	ch.key = key
	ch.forcePlain = *forcePlain
	ch.adfRaw = adfRaw
	// withKeyWriteSession (not mutate) so --type can verify the issue's
	// project against the mirror before resolving createmeta; the tail is
	// mutate's, unchanged.
	return withKeyWriteSession(key, func(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src string) error {
		pre := lookupOne(db, key)
		if err := applyEditChange(ctx, cfg, db, c, src, ch, *dryRun); err != nil {
			if errors.Is(err, errDryRun) {
				return nil
			}
			return err
		}
		// The re-read is the write's evidence (GDK-1645): compare before
		// printing it, so a field the origin dropped is an error, not a row.
		if err := syncer.RefreshIssue(ctx, cfg, db, key, src); err != nil {
			return emitWriteAppliedMirrorStale(db, key, *asJSON, nil, err)
		}
		if err := verifyEditLanded(pre, lookupOne(db, key), ch); err != nil {
			return err
		}
		return emitAfterWrite(ctx, cfg, db, src, key, *asJSON, nil)
	})
}

// editChange is one edit write, shared by the single-key path and --batch.
type editChange struct {
	key                                                   string
	hasSummary, hasM, hasLabel, hasComponent              bool
	hasFixVersion, hasType, hasPriority                   bool
	hasParent, hasDue, hasField                           bool
	summary, body, typeWant, priority, dueDate, parentKey string
	clearDue, clearParent                                 bool
	// forcePlain replaces the description without descriptionEdit's read and
	// checks: whatever is there may go (GDK-1001, GDK-2159).
	forcePlain bool
	// adfRaw is --adf-file's document (GDK-1395): the user holds the ADF, so
	// it replaces the description as it is and guardDescriptionReplace does
	// not run — there is nothing markdown would drop when no markdown is
	// involved. nil when -m (or nothing) was given.
	adfRaw                          json.RawMessage
	labels, components, fixVersions []string
	labelOps, componentOps          []any
	fieldRaws                       map[string]json.RawMessage
	fieldCfg                        *config.Config
}

func (e editChange) empty() bool {
	return !e.hasSummary && !e.hasM && e.adfRaw == nil && !e.hasLabel && !e.hasComponent && !e.hasFixVersion && !e.hasType && !e.hasPriority && !e.hasParent && !e.hasDue && !e.hasField
}

func parseEditChange(hasSummary, hasM, hasLabel, hasComponent, hasFixVersion, hasType, hasPriority, hasParent, hasDue, hasField bool,
	summary, body, typ, priority, due, parent string, labels, components, fixVersions, fieldFlags []string) (editChange, error) {
	var ch editChange
	ch.hasSummary, ch.hasM, ch.hasLabel, ch.hasComponent = hasSummary, hasM, hasLabel, hasComponent
	ch.hasFixVersion, ch.hasType, ch.hasPriority = hasFixVersion, hasType, hasPriority
	ch.hasParent, ch.hasDue, ch.hasField = hasParent, hasDue, hasField
	ch.summary, ch.body, ch.typeWant, ch.priority = summary, body, typ, priority
	ch.labels, ch.components, ch.fixVersions = labels, components, fixVersions

	if hasSummary && strings.TrimSpace(summary) == "" {
		return ch, usageError("edit", editUsage)
	}
	// Empty is refused here, not inside create.Type: Type's empty-want path
	// applies create-only fallbacks (configured default id, sole type) that
	// must never refile an existing issue the user did not name a type for.
	if hasType && strings.TrimSpace(typ) == "" {
		return ch, usageError("edit", editUsage)
	}
	if hasDue {
		if strings.TrimSpace(due) == "none" {
			ch.clearDue = true
		} else {
			dueDate, derr := parseDueDate(due, "edit")
			if derr != nil {
				return ch, derr
			}
			if dueDate == "" {
				return ch, usageError("edit", editUsage)
			}
			ch.dueDate = dueDate
		}
	}
	if hasParent {
		if strings.TrimSpace(parent) == "none" {
			ch.clearParent = true
		} else {
			parentKey, perr := parseParentKey(parent, "edit")
			if perr != nil {
				return ch, perr
			}
			if parentKey == "" {
				return ch, usageError("edit", editUsage)
			}
			ch.parentKey = parentKey
		}
	}
	var err error
	if hasLabel {
		ch.labelOps, err = labelUpdateOps(labels)
		if err != nil {
			return ch, err
		}
	}
	if hasComponent {
		ch.componentOps, err = componentUpdateOps(components)
		if err != nil {
			return ch, err
		}
	}
	if hasFixVersion {
		// +/- is local, same as --label/--component, so a bare value never
		// opens a write session or fetches the catalog.
		if _, err = signedUpdateOps("--fix-version", fixVersions, func(op, name string) any {
			return nil
		}); err != nil {
			return ch, err
		}
	}
	if hasField {
		ch.fieldRaws, err = parseAliasFieldRaws(fieldFlags)
		if err != nil {
			return ch, err
		}
		ch.fieldCfg, err = config.Load()
		if err != nil {
			return ch, err
		}
		if err := checkConfiguredAliases(ch.fieldCfg, ch.fieldRaws); err != nil {
			return ch, err
		}
	}
	return ch, nil
}

func applyEditChange(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src string, ch editChange, dryRun bool) error {
	key := ch.key
	fields := map[string]any{}
	update := map[string]any{}
	if ch.hasSummary {
		fields["summary"] = strings.TrimSpace(ch.summary)
	}
	if ch.hasM || ch.adfRaw != nil {
		doc, send, err := descriptionEdit(ctx, cfg, db, src, ch, dryRun)
		if err != nil {
			return err
		}
		if send && doc == nil {
			fields["description"] = nil // an untyped nil: what every writer reads as clear
		} else if send {
			fields["description"] = doc
		}
	}
	if ch.hasLabel {
		update["labels"] = ch.labelOps
	}
	if ch.hasComponent {
		update["components"] = ch.componentOps
	}
	if ch.hasFixVersion {
		ops, ferr := fixVersionUpdateOps(ctx, c, key, ch.fixVersions)
		if ferr != nil {
			return ferr
		}
		update["fixVersions"] = ops
	}
	if ch.hasPriority {
		list, err := c.PriorityCatalog(ctx)
		if err != nil {
			return err
		}
		id, err := create.Priority(ch.priority, list)
		if err != nil {
			return formatCreateError(err)
		}
		fields["priority"] = map[string]string{"id": id}
	}
	if ch.hasType {
		id, terr := resolveEditType(ctx, cfg, db, c, src, key, ch.typeWant)
		if terr != nil {
			return terr
		}
		fields["issuetype"] = map[string]string{"id": id}
	}
	if ch.hasParent {
		if ch.clearParent {
			fields["parent"] = nil
		} else {
			fields["parent"] = map[string]string{"key": ch.parentKey}
		}
	}
	if ch.hasDue {
		if ch.clearDue {
			fields["duedate"] = nil
		} else {
			fields["duedate"] = ch.dueDate
		}
	}
	if len(ch.fieldRaws) > 0 {
		meta, merr := c.EditMeta(ctx, key)
		if merr != nil {
			return merr
		}
		custom, cerr := resolveEditAliasFields(ctx, c, src, ch.fieldCfg, meta, ch.fieldRaws, key)
		if cerr != nil {
			return cerr
		}
		for id, v := range custom {
			fields[id] = v
		}
	}
	// A --parent the origin refuses gets the mirror's hierarchy answer,
	// the same one create gives. withParentHint owns the "is this a
	// parent rejection" test because the field key differs by verb
	// (create: parent/parentId, edit: pid — GDK-525).
	//
	// The dry-run split sits after every resolution above (priority
	// catalog, type createmeta, EditMeta, fix-version ops) so the plan is
	// the request the origin would actually receive — ids, not the typed
	// names (GDK-1446). A would-refuse dry-run still refuses here.
	if dryRun {
		if err := emitDryRun("edit", map[string]any{"fields": fields, "update": update}, key); err != nil {
			return err
		}
		return errDryRun
	}
	if len(fields)+len(update) == 0 {
		return nil // the origin already holds the one thing asked for
	}
	err := c.EditIssue(ctx, key, fields, update)
	err = withParentHint(ctx, err, ch.parentKey)
	err = withComponentHint(ctx, c, key, err, ch.hasComponent)
	if err == nil {
		recordAgentWrite(ctx, db, key, "edit")
	}
	return err
}

// resolveEditType turns edit --type into the issuetype id the PUT carries.
// Matching is create.Type's — the GDK-741 single owner, so edit accepts ids,
// localized names, and structural aliases on exactly create's terms. The
// catalog is createmeta for the issue's own project: the mirror's
// project_key first (a key prefix that is not the project key cannot
// misroute), the key prefix when the mirror has no row — the origin's
// createmeta is the final verifier either way. Linear has no issue types,
// so the write is refused before any catalog is fetched (GDK-962).
func resolveEditType(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src, key, want string) (string, error) {
	if src == "linear" {
		return "", origin.ErrNoIssueTypes
	}
	project := projectKeyFromIssueKey(key)
	if db != nil {
		if lites, err := lookup(db, []string{key}); err == nil && len(lites) > 0 && strings.TrimSpace(lites[0].ProjectKey) != "" {
			project = lites[0].ProjectKey
		}
	}
	if project == "" {
		return "", fmt.Errorf("cannot derive project key from %q", key)
	}
	meta, err := c.CreateMeta(ctx, []string{project})
	if err != nil {
		return "", err
	}
	_, types, err := create.MetaForWithCatalog(ctx, c, meta, project, cfg)
	if err != nil {
		return "", err
	}
	typeRes, err := create.Type(want, types, cfg, project)
	if err != nil {
		return "", formatCreateError(err)
	}
	return typeRes.Value, nil
}

var editBatchFields = []string{"key", "summary", "description", "labels", "components", "fix_versions", "label", "component", "fix_version", "type", "priority", "due", "parent", "fields"}

// batchSingulars: the flags say --label/--component/--fix-version, the batch
// JSON said labels/components/fix_versions, and a line written in the flag's
// vocabulary failed whole (GDK-1259). Either spelling is one axis; both on
// one line is a contradiction, not a merge.
var batchSingulars = map[string]string{"label": "labels", "component": "components", "fix_version": "fix_versions"}

func foldBatchSingulars(obj map[string]json.RawMessage) error {
	for one, many := range batchSingulars {
		v, ok := obj[one]
		if !ok {
			continue
		}
		if _, both := obj[many]; both {
			return fmt.Errorf("%s and %s name the same axis — send one", one, many)
		}
		obj[many] = v
		delete(obj, one)
	}
	return nil
}

func runEditBatch(asJSON, dryRun bool, base editChange) error {
	return runWriteBatch("edit", asJSON, dryRun, func(raw string) batchResult {
		obj, key, err := parseBatchLine(raw, editBatchFields)
		if err != nil {
			return batchErr(key, false, err)
		}
		ch, err := overlayEditJSON(base, obj)
		if err != nil {
			return batchErr(key, false, err)
		}
		ch.key = key
		if ch.empty() {
			return batchErr(key, false, errors.New("nothing to edit — JSON line needs one of summary, description, labels, components, fix_versions, type, priority, due, parent, fields"))
		}
		var wrote bool
		err = withKeyWriteSession(key, func(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src string) error {
			pre := lookupOne(db, key)
			if err := applyEditChange(ctx, cfg, db, c, src, ch, dryRun); err != nil {
				if errors.Is(err, errDryRun) {
					// The plan is already on stdout (GDK-1446); the envelope
					// row below says ok with nothing changed.
					return nil
				}
				return err
			}
			wrote = true
			if err := syncer.RefreshIssue(ctx, cfg, db, key, src); err != nil {
				return err
			}
			return verifyEditLanded(pre, lookupOne(db, key), ch)
		})
		if err != nil {
			return batchAfterWrite(key, wrote, err)
		}
		return batchOK(key, true)
	})
}

func overlayEditJSON(base editChange, obj map[string]json.RawMessage) (editChange, error) {
	ch := base
	if err := foldBatchSingulars(obj); err != nil {
		return ch, err
	}
	if s, ok, err := jsonStringField(obj, "summary"); err != nil {
		return ch, err
	} else if ok {
		if strings.TrimSpace(s) == "" {
			return ch, usageError("edit", editUsage)
		}
		ch.hasSummary = true
		ch.summary = s
	}
	if s, ok, err := jsonStringField(obj, "description"); err != nil {
		return ch, err
	} else if ok {
		ch.hasM = true
		ch.body = s
	}
	if v, ok, err := jsonStringArrayField(obj, "labels"); err != nil {
		return ch, err
	} else if ok {
		ops, err := labelUpdateOps(v)
		if err != nil {
			return ch, err
		}
		ch.hasLabel = true
		ch.labels = v
		ch.labelOps = ops
	}
	if v, ok, err := jsonStringArrayField(obj, "components"); err != nil {
		return ch, err
	} else if ok {
		ops, err := componentUpdateOps(v)
		if err != nil {
			return ch, err
		}
		ch.hasComponent = true
		ch.components = v
		ch.componentOps = ops
	}
	if v, ok, err := jsonStringArrayField(obj, "fix_versions"); err != nil {
		return ch, err
	} else if ok {
		if _, err = signedUpdateOps("--fix-version", v, func(op, name string) any {
			return nil
		}); err != nil {
			return ch, err
		}
		ch.hasFixVersion = true
		ch.fixVersions = v
	}
	if s, ok, err := jsonStringField(obj, "type"); err != nil {
		return ch, err
	} else if ok {
		if strings.TrimSpace(s) == "" {
			return ch, usageError("edit", editUsage)
		}
		ch.hasType = true
		ch.typeWant = s
	}
	if s, ok, err := jsonStringField(obj, "priority"); err != nil {
		return ch, err
	} else if ok {
		ch.hasPriority = true
		ch.priority = s
	}
	if s, ok, err := jsonStringField(obj, "due"); err != nil {
		return ch, err
	} else if ok {
		if strings.TrimSpace(s) == "none" {
			ch.hasDue = true
			ch.clearDue = true
			ch.dueDate = ""
		} else {
			dueDate, derr := parseDueDate(s, "edit")
			if derr != nil {
				return ch, derr
			}
			if dueDate == "" {
				return ch, usageError("edit", editUsage)
			}
			ch.hasDue = true
			ch.clearDue = false
			ch.dueDate = dueDate
		}
	}
	if s, ok, err := jsonStringField(obj, "parent"); err != nil {
		return ch, err
	} else if ok {
		if strings.TrimSpace(s) == "none" {
			ch.hasParent = true
			ch.clearParent = true
			ch.parentKey = ""
		} else {
			parentKey, perr := parseParentKey(s, "edit")
			if perr != nil {
				return ch, perr
			}
			if parentKey == "" {
				return ch, usageError("edit", editUsage)
			}
			ch.hasParent = true
			ch.clearParent = false
			ch.parentKey = parentKey
		}
	}
	if v, ok, err := jsonObjectField(obj, "fields"); err != nil {
		return ch, err
	} else if ok {
		merged := mergeFieldRaws(ch.fieldRaws, v)
		cfg := ch.fieldCfg
		if cfg == nil {
			var lerr error
			cfg, lerr = config.Load()
			if lerr != nil {
				return ch, lerr
			}
		}
		if err := checkConfiguredAliases(cfg, merged); err != nil {
			return ch, err
		}
		ch.hasField = true
		ch.fieldRaws = merged
		ch.fieldCfg = cfg
	}
	return ch, nil
}

// labelUpdateOps turns --label +x / --label -y into Jira update verbs.
// A value that does not start with + or - is refused so we never guess
// add-vs-replace and wipe the existing set. The comma warning rides here so
// the flag path and the batch JSON path cannot drift (GDK-1245).
func labelUpdateOps(labels []string) ([]any, error) {
	warnCommaLabel(labels)
	return signedUpdateOps("--label", labels, func(op, name string) any {
		return map[string]string{op: name}
	})
}

// componentUpdateOps is the components sibling of labelUpdateOps. Jira's
// update op value is {"name": X}, not a bare string.
func componentUpdateOps(values []string) ([]any, error) {
	return signedUpdateOps("--component", values, func(op, name string) any {
		return map[string]any{op: map[string]string{"name": name}}
	})
}

type signedToken struct {
	op, token string
}

// fixVersionUpdateOps turns --fix-version +v2.5 / --fix-version -10012 into
// Jira update verbs keyed by version id. All-digit tokens are ids and skip
// the catalog; names resolve against GET /project/{key}/versions once.
// An unmatched +name becomes {"name": token} when the origin mints versions
// by name (issuetap); Cloud Jira still refuses (GDK-678).
func fixVersionUpdateOps(ctx context.Context, c origin.Writer, issueKey string, values []string) ([]any, error) {
	parsed, err := signedUpdateOps("--fix-version", values, func(op, name string) any {
		return signedToken{op: op, token: name}
	})
	if err != nil {
		return nil, err
	}
	needCatalog := false
	for _, p := range parsed {
		if !fields.AllASCIIDigits(p.(signedToken).token) {
			needCatalog = true
			break
		}
	}
	var catalog []jira.Version
	if needCatalog {
		pk := projectKeyFromIssueKey(issueKey)
		if pk == "" {
			return nil, fmt.Errorf("cannot derive project key from %q", issueKey)
		}
		vc, err := origin.AsVersionCatalog(c)
		if err != nil {
			return nil, err
		}
		catalog, err = vc.ProjectVersions(ctx, pk)
		if err != nil {
			return nil, err
		}
	}
	createByName := origin.CreatesVersionsByName(c)
	ops := make([]any, 0, len(parsed))
	for _, p := range parsed {
		tok := p.(signedToken)
		ref, err := resolveFixVersionRef(tok.op, tok.token, catalog, createByName)
		if err != nil {
			return nil, err
		}
		ops = append(ops, map[string]any{tok.op: ref})
	}
	return ops, nil
}

// exitDescriptionStale: the description moved on the origin since the cache's
// copy was read. The claim and assign refusals' code, for the same reading.
const exitDescriptionStale = exitClaimConflict

// descriptionEdit is what an edit sends as the description; nil clears, and
// send is false when the origin already holds the text. The body on the
// origin is read first — never the cache's, this is a decision about the
// write's next instant — and a text the cache did not have refuses the whole
// command (origin.CheckDescription, GDK-2159). --force-plain replaces the
// body without that read.
func descriptionEdit(ctx context.Context, cfg *config.Config, db *store.DB, src string, ch editChange, dryRun bool) (doc json.RawMessage, send bool, err error) {
	key, next := ch.key, ch.body
	if ch.adfRaw != nil {
		next = origin.SentDescriptionSource(cfg, src, ch.adfRaw)
	}
	var check origin.DescriptionCheck
	if !ch.forcePlain {
		check, err = origin.CheckDescription(ctx, cfg, db, src, key, nil, next, false)
		if err != nil {
			// "Could not verify" is not "nothing to destroy".
			return nil, false, fmt.Errorf("refusing to change %s's description without reading it first: %w", key, err)
		}
	}
	if check.Verdict == origin.DescriptionChanged {
		return nil, false, staleDescription(ctx, cfg, db, src, ch, dryRun)
	}
	if ch.adfRaw != nil {
		return ch.adfRaw, true, nil // equal text can still differ in attributes
	}
	if check.Verdict == origin.DescriptionSame {
		return nil, false, nil
	}
	clearing := strings.TrimSpace(ch.body) == ""
	// A draft that carries placeholders is not a plain replace: its
	// preserved nodes go back in descriptionFromMarkdown (GDK-1396).
	if !ch.forcePlain && !adf.HasPlaceholders(ch.body) {
		if err := guardDescriptionReplace(cfg, src, key, check.Raw, clearing); err != nil {
			return nil, false, err
		}
	}
	if clearing {
		return nil, true, nil
	}
	doc, err = descriptionFromMarkdown(cfg, src, key, ch.body, check.Raw, ch.forcePlain)
	return doc, err == nil, err
}

// staleDescription is the refusal. The real run refreshes the row, so
// `gadak issue` shows the text to edit from; a dry run leaves the cache
// alone, or the run it rehearses would no longer refuse.
func staleDescription(ctx context.Context, cfg *config.Config, db *store.DB, src string, ch editChange, dryRun bool) error {
	key := ch.key
	msg := fmt.Sprintf("%s: somebody changed the description at the origin after this copy was read. Nothing was written, no other field of this command either. ", key)
	if dryRun {
		msg = "dry run: " + msg + fmt.Sprintf("Run `gadak sync --issue %s`, read `gadak issue %s` and edit from that text", key, key)
	} else {
		if err := syncer.RefreshIssue(ctx, cfg, db, key, src); err != nil {
			fmt.Fprintf(os.Stderr, "warning: refreshing %s failed (run `gadak sync`): %v\n", key, err)
		}
		msg += fmt.Sprintf("Read `gadak issue %s` and edit from that text; the same command again replaces it", key)
	}
	if ch.hasM {
		msg += ", and so does --force-plain, which also drops formatting markdown cannot carry"
	}
	return &exitCodeError{code: exitDescriptionStale, msg: msg}
}

// guardDescriptionReplace is GDK-1001's data-loss gate: edit -m writes plain
// text, so the edit is refused when cur, the origin's description now,
// carries formatting a markdown replace would destroy. --force-plain
// callers skip this entirely. A Linear or Jira Server description (GDK-1637)
// is the typed text end to end, and replacing it destroys nothing.
func guardDescriptionReplace(cfg *config.Config, src, key string, cur json.RawMessage, clearing bool) error {
	if src == "linear" || origin.BodyDialect(cfg) == adf.DialectWiki {
		return nil
	}
	loss := adf.FormatLoss(string(cur))
	if len(loss) == 0 {
		return nil
	}
	if clearing {
		return fmt.Errorf("description of %s has formatting markdown cannot carry (%s) that -m '' would destroy — re-run with --force-plain to clear it anyway",
			key, strings.Join(loss, ", "))
	}
	return fmt.Errorf("description of %s has formatting markdown cannot carry (%s) that -m would destroy — `gadak issue %s` prints it with placeholders; edit that text and keep the markers, or re-run with --force-plain to replace it anyway",
		key, strings.Join(loss, ", "), key)
}

// descriptionFromMarkdown builds the body an `edit -m` sends (GDK-1396). The
// preserved nodes of cur — what `gadak issue` printed as placeholders — go
// back where the markers stand; a draft that carries none of them while the
// body has some is the plain replace GDK-1001 refuses
// (guardDescriptionReplace ran already unless forcePlain). Deleted markers
// delete their nodes, and stderr says which. With --force-plain and on
// Linear a marker has nothing behind it and is refused rather than written
// as text. A Jira Server origin is verbatim end to end (GDK-1637): the typed
// characters are the body, so none of that machinery runs there.
func descriptionFromMarkdown(cfg *config.Config, src, key, body string, cur json.RawMessage, forcePlain bool) (json.RawMessage, error) {
	if origin.BodyDialect(cfg) == adf.DialectWiki {
		return origin.BodyValue(cfg, body, nil), nil
	}
	if src == "linear" || forcePlain {
		if adf.HasPlaceholders(body) {
			if src == "linear" {
				return nil, fmt.Errorf("edit %s: the text carries placeholders, and a Linear body has no preserved nodes to put behind them — drop the markers", key)
			}
			return nil, fmt.Errorf("edit %s: the text carries placeholders; --force-plain replaces the body without reading it, so drop the flag to keep them (or drop the markers)", key)
		}
		if src == "linear" {
			return origin.TypedBody(body), nil // markdown there too (GDK-2157)
		}
		return origin.BodyValue(cfg, body, jira.Doc(body, nil)), nil
	}
	if len(adf.Preserved(cur)) == 0 {
		if adf.HasPlaceholders(body) {
			return nil, fmt.Errorf("edit %s: the text carries placeholders but the current description has no preserved nodes — drop the markers", key)
		}
		return origin.BodyValue(cfg, body, jira.Doc(body, nil)), nil
	}
	doc, dropped, err := adf.FromMarkdownWith(body, cur)
	if err != nil {
		return nil, fmt.Errorf("edit %s: %w", key, err)
	}
	if len(dropped) > 0 {
		fmt.Fprintf(os.Stderr, "edit %s: dropped %s\n", key, describeKept(dropped))
	}
	return doc, nil
}

// describeKept is "panel #1, mention #3" — what a dropped-node notice names.
func describeKept(ks []adf.Kept) string {
	parts := make([]string, 0, len(ks))
	for _, k := range ks {
		parts = append(parts, fmt.Sprintf("%s #%d", k.Type, k.N))
	}
	return strings.Join(parts, ", ")
}

func projectKeyFromIssueKey(key string) string {
	i := strings.LastIndex(key, "-")
	if i <= 0 {
		return ""
	}
	return key[:i]
}

// resolveFixVersionRef turns one +/- token into the Jira update value.
// Catalog hits and all-digit ids stay {"id": …}. An unmatched add becomes
// {"name": token} only when createByName is true (GDK-678).
func resolveFixVersionRef(op, token string, catalog []jira.Version, createByName bool) (map[string]string, error) {
	if fields.AllASCIIDigits(token) {
		return map[string]string{"id": token}, nil
	}
	var hits []jira.Version
	for _, v := range catalog {
		if strings.EqualFold(v.Name, token) {
			hits = append(hits, v)
		}
	}
	switch len(hits) {
	case 1:
		return map[string]string{"id": hits[0].ID}, nil
	case 0:
		if createByName && op == "add" {
			return map[string]string{"name": token}, nil
		}
		return nil, fmt.Errorf("no fix version matching %q — available: %s; creates versions by name: %t", token, formatVersionCatalog(catalog), createByName)
	default:
		ids := make([]string, 0, len(hits))
		for _, h := range hits {
			ids = append(ids, h.ID)
		}
		return nil, fmt.Errorf("fix version %q is ambiguous — matches: %s", token, strings.Join(ids, ", "))
	}
}

func formatVersionCatalog(list []jira.Version) string {
	named := make([]jira.NamedID, 0, len(list))
	for _, v := range list {
		named = append(named, jira.NamedID{ID: v.ID, Name: v.Name})
	}
	return transition.FormatNamedIDs(named)
}

// signedUpdateOps is the shared +name / -name parser for edit's set-valued
// update flags. wrap builds one Jira update verb; the flag name is for the
// refusal so --label and --component never share an error that names the
// other flag.
func signedUpdateOps(flag string, values []string, wrap func(op, name string) any) ([]any, error) {
	ops := make([]any, 0, len(values))
	for _, raw := range values {
		if raw == "" || (raw[0] != '+' && raw[0] != '-') {
			return nil, fmt.Errorf("%s needs +name or -name (add or remove); got %q", flag, raw)
		}
		name := strings.TrimSpace(raw[1:])
		if name == "" {
			return nil, fmt.Errorf("%s needs +name or -name (add or remove); got %q", flag, raw)
		}
		op := "add"
		if raw[0] == '-' {
			op = "remove"
		}
		ops = append(ops, wrap(op, name))
	}
	return ops, nil
}

// withComponentHint appends editmeta's component names when an edit that
// sent --component failed. The GET runs only on that failure path; a
// missing components field, empty allowedValues, or a failed GET leaves
// the origin error unchanged (GDK-517, same shape as withParentHint).
func withComponentHint(ctx context.Context, c origin.Writer, key string, err error, asked bool) error {
	if err == nil || !asked {
		return err
	}
	names := componentHintNames(ctx, c, key)
	if len(names) == 0 {
		return err
	}
	return fmt.Errorf("%w\navailable components: %s", err, strings.Join(names, ", "))
}

func componentHintNames(ctx context.Context, c origin.Writer, key string) []string {
	meta, err := c.EditMeta(ctx, key)
	if err != nil {
		return nil
	}
	field, ok := meta["components"]
	if !ok {
		return nil
	}
	out := make([]string, 0, len(field.AllowedValues))
	for _, v := range field.AllowedValues {
		name := v.Name
		if name == "" {
			name = v.Value
		}
		if name == "" {
			continue
		}
		out = append(out, name)
	}
	return out
}

// parseAliasFieldRaws turns --field alias=value into JSON payloads.
// The split/parse rule is parseFieldFlagItem's, shared with transition:
// JSON if valid, otherwise a string. Re-marshal so fields.FieldValue can
// consume json.RawMessage.
//
// Repeating the flag for one alias collects the values into a JSON array
// (GDK-18) — the multi-value idiom --label/--component/--attach already
// use, rather than a separator invented for this flag alone (a comma is an
// ordinary character inside an option name, which is why warnCommaLabel is
// a warning and not a split). The last value silently winning was the
// alternative, and this repo refuses silent drops. Collecting here and not
// at the kind means the refusal for a single-valued kind is one message in
// wrapAliasValue, spoken with the kind in hand.
func parseAliasFieldRaws(raw []string) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	order := make([]string, 0, len(raw))
	vals := make(map[string][]any, len(raw))
	for _, item := range raw {
		key, v, err := parseFieldFlagItem(item)
		if err != nil {
			return nil, err
		}
		if _, seen := vals[key]; !seen {
			order = append(order, key)
		}
		vals[key] = append(vals[key], v)
	}
	out := make(map[string]json.RawMessage, len(order))
	for _, key := range order {
		vs := vals[key]
		var (
			b   []byte
			err error
		)
		if len(vs) == 1 {
			b, err = json.Marshal(vs[0])
		} else {
			b, err = json.Marshal(vs)
		}
		if err != nil {
			return nil, err
		}
		out[key] = b
	}
	return out, nil
}

func checkConfiguredAliases(cfg *config.Config, raws map[string]json.RawMessage) error {
	allow := fields.EditableAliases(cfg)
	for alias := range raws {
		if _, ok := allow[alias]; !ok {
			return unknownFieldAliasError(alias, allow)
		}
	}
	return nil
}

func unknownFieldAliasError(alias string, allow map[string]fields.EditableAlias) error {
	names := slices.Sorted(maps.Keys(allow))
	if len(names) == 0 {
		return fmt.Errorf("unknown field alias %q — no configured aliases; run `gadak fields --apply`, then `gadak issue KEY --editmeta`", alias)
	}
	return fmt.Errorf("unknown field alias %q — configured: %s; run `gadak fields --apply`, then `gadak issue KEY --editmeta`", alias, strings.Join(names, ", "))
}

func resolveEditAliasFields(ctx context.Context, c origin.Writer, src string, cfg *config.Config, meta map[string]jira.FieldMeta, raws map[string]json.RawMessage, key string) (map[string]any, error) {
	allow := fields.EditableAliases(cfg)
	out := make(map[string]any, len(raws))
	for alias, raw := range raws {
		ea := allow[alias]
		id, kind, present := jirafields.ResolveEditable(ea.IDs, meta, ea.Kind)
		if !present {
			return nil, fmt.Errorf("field %q is not editable on %s — `gadak issue %s --editmeta`", alias, key, key)
		}
		val, err := wrapAliasValue(ctx, c, src, kind, raw, meta[id])
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", alias, err)
		}
		out[id] = val
	}
	return out, nil
}

func resolveCreateAliasFields(ctx context.Context, c origin.Writer, src string, cfg *config.Config, list []jira.CreateFieldMeta, raws map[string]json.RawMessage) (map[string]any, error) {
	meta := make(map[string]jira.FieldMeta, len(list))
	for _, f := range list {
		meta[f.FieldID] = jirafields.FieldMetaFromCreate(f)
	}
	allow := fields.EditableAliases(cfg)
	out := make(map[string]any, len(raws))
	for alias, raw := range raws {
		ea := allow[alias]
		id, kind, present := jirafields.ResolveEditable(ea.IDs, meta, ea.Kind)
		if !present {
			return nil, fmt.Errorf("field %q is not available for this project and type — `gadak issue KEY --editmeta`", alias)
		}
		val, err := wrapAliasValue(ctx, c, src, kind, raw, meta[id])
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", alias, err)
		}
		out[id] = val
	}
	return out, nil
}

func wrapAliasValue(ctx context.Context, c origin.Writer, src, kind string, raw json.RawMessage, meta jira.FieldMeta) (any, error) {
	// Arity first, so a repeated flag on a single-valued field is refused
	// by name on every kind — including user, whose branch below returns
	// before the option mapping and would otherwise reach the origin
	// encoder with a list and fail there as a type error.
	if kind != "" {
		shaped, err := shapeForArity(kind, raw)
		if err != nil {
			return nil, err
		}
		raw = shaped
	}
	if kind == "user" {
		if len(raw) == 0 || string(raw) == "null" {
			return fields.FieldValue(kind, raw)
		}
		tok, ok := scalarToken(raw)
		if !ok {
			return fields.FieldValue(kind, raw)
		}
		id, err := resolveAccount(ctx, c, tok, src)
		if err != nil {
			return nil, err
		}
		return fields.ValueFromIDs("user", []string{id}), nil
	}
	if kind == "" {
		var v any
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		return v, nil
	}
	mapped, err := mapAllowedRaw(raw, meta)
	if err != nil {
		return nil, err
	}
	return fields.FieldValue(kind, mapped)
}

// shapeForArity reconciles what --field was given with what the kind holds
// (GDK-18). A multi-valued kind takes one value as a one-element list, so
// `--field platforms=iOS` works and repeating the flag adds to it. A
// single-valued kind given more than one value is refused naming the alias
// and the arity — the caller repeated a flag the field cannot hold, and
// picking one of the values for them is the silent drop this repo refuses.
func shapeForArity(kind string, raw json.RawMessage) (json.RawMessage, error) {
	var list []json.RawMessage
	isList := json.Unmarshal(raw, &list) == nil
	if fields.IsMultiKind(kind) {
		if isList {
			return raw, nil
		}
		if len(raw) == 0 || string(raw) == "null" {
			return raw, nil
		}
		return json.Marshal([]json.RawMessage{raw})
	}
	if isList && len(list) > 1 {
		return nil, fmt.Errorf("takes a single value but was given %d — repeat --field only for multi-valued fields", len(list))
	}
	if isList && len(list) == 1 {
		return list[0], nil
	}
	return raw, nil
}

func mapAllowedRaw(raw json.RawMessage, meta jira.FieldMeta) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" || len(meta.AllowedValues) == 0 {
		return raw, nil
	}
	var tokens []string
	if err := json.Unmarshal(raw, &tokens); err == nil {
		ids := make([]string, len(tokens))
		for i, tok := range tokens {
			id, err := matchAllowedID(tok, meta)
			if err != nil {
				return nil, err
			}
			ids[i] = id
		}
		return json.Marshal(ids)
	}
	tok, ok := scalarToken(raw)
	if !ok {
		return raw, nil
	}
	id, err := matchAllowedID(tok, meta)
	if err != nil {
		return nil, err
	}
	return json.Marshal(id)
}

func scalarToken(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String(), true
	}
	return "", false
}

// matchAllowedID resolves one token against the field's allowedValues. The
// id is tried first and exactly; the display label is matched case- and
// whitespace-insensitively, because an option's label is localized by
// nature and is the only handle a user has for it (the same trap as
// keying a status on 'In Progress'). Two labels matching is refused with
// the candidates — never the first hit — and each candidate carries its id
// so the refusal names the way out.
func matchAllowedID(token string, meta jira.FieldMeta) (string, error) {
	token = strings.TrimSpace(token)
	var (
		hitIDs     []string
		candidates []string
	)
	for _, v := range meta.AllowedValues {
		if v.ID == token {
			return v.ID, nil
		}
		label := allowedLabel(v.ID, v.Value, v.Name)
		if strings.EqualFold(strings.TrimSpace(label), token) {
			hitIDs = append(hitIDs, v.ID)
			candidates = append(candidates, fmt.Sprintf("%s (%s)", label, v.ID))
		}
	}
	switch len(hitIDs) {
	case 1:
		return hitIDs[0], nil
	case 0:
		return "", fmt.Errorf("no value matching %q — available: %s", token, formatAllowedValues(meta))
	default:
		return "", fmt.Errorf("field value %q is ambiguous — matches: %s; pass the id", token, strings.Join(candidates, ", "))
	}
}

// allowedLabel is the display text of one allowedValues entry: value, else
// name, else the id. Single owner for matchAllowedID and the "available:"
// list, so the label a refusal prints is the one it would have matched.
func allowedLabel(id, value, name string) string {
	if value != "" {
		return value
	}
	if name != "" {
		return name
	}
	return id
}

func formatAllowedValues(meta jira.FieldMeta) string {
	parts := make([]string, 0, len(meta.AllowedValues))
	for _, v := range meta.AllowedValues {
		parts = append(parts, allowedLabel(v.ID, v.Value, v.Name))
	}
	return strings.Join(parts, ", ")
}

// readADFFile reads --adf-file for edit and comment (GDK-1395): a JSON file
// whose root is an ADF document. Only the root is checked — the origin is the
// authority on the rest of the schema, and a wrong node fails there with the
// origin's message rather than a second, weaker validator's here.
func readADFFile(path string) (json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var root struct {
		Type string `json:"type"`
	}
	if !json.Valid(b) || json.Unmarshal(b, &root) != nil || root.Type != "doc" {
		return nil, fmt.Errorf("%s is not an ADF document (a JSON object with \"type\": \"doc\")", path)
	}
	return json.RawMessage(bytes.TrimSpace(b)), nil
}
