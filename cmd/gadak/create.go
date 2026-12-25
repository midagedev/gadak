package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/create"
	"github.com/midagedev/gadak/internal/fields"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/parenthint"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
)

const createUsage = "usage: gadak create [--] <SUMMARY> | --batch - [--project KEY] [--type NAME-or-id] [--priority NAME-or-id] [--due YYYY-MM-DD] [--parent KEY] [--label L]... [--attach FILE]... [-m <text|->] [--field alias=value]... [--dry-run] [--json]"

// createBatchShape is the one-line reminder printed when a --batch line is
// not an object we can file. Field names match createBatchLine.
const createBatchShape = `{"summary": "...", "type"?: "...", "project"?: "...", "labels"?: [...], "description"?: "markdown", "attach"?: ["path", ...], "priority"?: "...", "parent"?: "ABC-1", "due"?: "YYYY-MM-DD", "fields"?: {"alias": value}}`

// labelFlags collects repeated --label values.
type labelFlags []string

func (l *labelFlags) String() string { return strings.Join(*l, ", ") }

func (l *labelFlags) Set(v string) error {
	*l = append(*l, v)
	return nil
}

func cmdCreate(args []string) error {
	fs := newFlagSet("create")
	projectFlag := fs.String("project", "", "project key; omitted uses the configured default, else the sole configured project")
	typeFlag := fs.String("type", "", "issue type name or id from createmeta; omitted uses the configured default id, else the project's only type")
	priorityFlag := fs.String("priority", "", "priority name or id")
	dueFlag := fs.String("due", "", "due date (YYYY-MM-DD)")
	parentFlag := fs.String("parent", "", "parent issue key")
	var labels labelFlags
	fs.Var(&labels, "label", "label (repeatable)")
	var attachFiles labelFlags
	fs.Var(&attachFiles, "attach", "file to upload after create (repeatable)")
	text := fs.String("m", "", "description as markdown; `-` reads it from stdin")
	var fieldFlags labelFlags
	fs.Var(&fieldFlags, "field", fieldFlagUsage)
	asJSON := fs.Bool("json", false, "emit JSON")
	dryRun := fs.Bool("dry-run", false, "print the request this create would send and exit; nothing reaches the origin")
	batch := fs.String("batch", "", "JSON lines from stdin (`-` only); each object needs summary, and may set type, project, labels, description, attach, priority, parent, due, fields")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("create", fs))
		return nil
	}
	// Flags may sit before, after, or between summary words. parseAround keeps
	// an unquoted multi-word summary intact the way cmdTransition joins a
	// status name. An unknown dash-token is rejected; a summary that starts
	// with `-` goes after `--`.
	pos, err := parseAround(fs, args)
	if err != nil {
		return err
	}

	if *batch != "" {
		if *batch != "-" {
			return fmt.Errorf("--batch only accepts - (JSON lines on stdin)")
		}
		if *text == "-" {
			return fmt.Errorf("--batch - already reads stdin; -m - cannot be used together")
		}
		if strings.TrimSpace(strings.Join(pos, " ")) != "" {
			return usageError("create", "usage: gadak create: --batch and a summary are mutually exclusive")
		}
		fieldRaws, ferr := parseAliasFieldRaws(fieldFlags)
		if ferr != nil {
			return ferr
		}
		if err := refuseSignedCreateLabels(labels); err != nil {
			return err
		}
		return cmdCreateBatch(*projectFlag, *typeFlag, *text, *priorityFlag, *parentFlag, *dueFlag, []string(labels), []string(attachFiles), fieldRaws, *asJSON, *dryRun)
	}

	summary := strings.TrimSpace(strings.Join(pos, " "))
	if summary == "" {
		return usageError("create", createUsage)
	}
	if err := refuseProjectKeyedSummary(pos, *projectFlag); err != nil {
		return err
	}
	if err := refuseSignedCreateLabels(labels); err != nil {
		return err
	}
	if _, err := parseParentKey(*parentFlag, "create"); err != nil {
		return err
	}
	if _, err := parseDueDate(*dueFlag, "create"); err != nil {
		return err
	}

	body := *text
	if body == "-" {
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		body = string(buf)
	}
	if len(attachFiles) > 0 {
		if err := validateAttachPaths(attachFiles); err != nil {
			return err
		}
	}
	fieldRaws, err := parseAliasFieldRaws(fieldFlags)
	if err != nil {
		return err
	}

	return withCreateSession(*projectFlag, func(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src string) error {
		key, extra, err := createOn(ctx, cfg, db, c, src, *projectFlag, *typeFlag, summary, body, *priorityFlag, *parentFlag, *dueFlag, []string(labels), attachFiles, fieldRaws, *dryRun)
		if errors.Is(err, errDryRun) {
			return nil
		}
		if err != nil {
			if key != "" {
				recordPartialWrite(ctx, cfg, db, src, key, "create")
			}
			return err
		}
		recordAgentWrite(ctx, db, key, "create")
		err = emitAfterWrite(ctx, cfg, db, src, key, *asJSON, extra)
		var missed writeNotMirroredError
		if errors.As(err, &missed) {
			// The write landed; the new key is outside what this mirror lists.
			// Print it and exit 0 — retrying would create a second issue.
			fmt.Fprintf(os.Stderr, "warning: %s\n", missed.Error())
			if *asJSON {
				body := map[string]any{"key": key, "created": map[string]string{"key": key}}
				if att, ok := extra["attached"]; ok {
					body["attached"] = att
				}
				if res, ok := extra["resolved"]; ok {
					body["resolved"] = res
				}
				return json.NewEncoder(os.Stdout).Encode(body)
			}
			fmt.Println(key)
			return nil
		}
		return err
	})
}

// createBatchLine is one stdin object for --batch -. Absent optional fields
// fall back to the matching flag; a present empty labels/attach array is an
// override (no labels / no files), not a fall-through. Empty priority and
// parent fall through the same way type and project do.
type createBatchLine struct {
	Summary     string                     `json:"summary"`
	Type        string                     `json:"type"`
	Project     string                     `json:"project"`
	Labels      *[]string                  `json:"labels"`
	Description string                     `json:"description"`
	Attach      *[]string                  `json:"attach"`
	Priority    string                     `json:"priority"`
	Parent      string                     `json:"parent"`
	Due         string                     `json:"due"`
	Fields      map[string]json.RawMessage `json:"fields"`
}

// createBatchFields adds to createBatchLine's names the two the sibling
// batches use for the same thing: edit's label and comment's body.
var createBatchFields = []string{"summary", "type", "project", "labels", "label", "description", "body", "attach", "priority", "parent", "due", "fields"}

func parseCreateBatchLine(raw string) (rec createBatchLine, err error) {
	obj, err := decodeBatchObject(raw, createBatchFields)
	if err != nil {
		return rec, err
	}
	if err := foldBatchSingulars(obj); err != nil {
		return rec, err
	}
	if body, ok := obj["body"]; ok {
		if _, both := obj["description"]; both {
			return rec, errors.New("body and description name the same thing — send one")
		}
		obj["description"] = body
		delete(obj, "body")
	}
	line, err := json.Marshal(obj)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(line, &rec); err != nil {
		return rec, fmt.Errorf("invalid JSON: %w", err)
	}
	return rec, nil
}

func cmdCreateBatch(projectFlag, typeFlag, defaultBody, defaultPriority, defaultParent, defaultDue string, defaultLabels, defaultAttach []string, defaultFields map[string]json.RawMessage, asJSON, dryRun bool) error {
	return withCreateSession(projectFlag, func(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src string) error {
		if !asJSON {
			// Every batch form opens with a header naming its columns —
			// comment/transition/edit do; create's row is the created issue,
			// not an envelope, but the header's presence is the same contract
			// (GDK-1487).
			fmt.Println("key\tsummary")
		}
		sc := newBatchScanner(os.Stdin)
		lineNo := 0
		for sc.Scan() {
			lineNo++
			raw := strings.TrimSpace(sc.Text())
			if raw == "" {
				continue
			}
			rec, err := parseCreateBatchLine(raw)
			if err != nil {
				return fmt.Errorf("line %d: %w\nexpected %s", lineNo, err, createBatchShape)
			}
			summary := strings.TrimSpace(rec.Summary)
			if summary == "" {
				return fmt.Errorf("line %d: missing summary\nexpected %s", lineNo, createBatchShape)
			}
			projectWant := rec.Project
			if strings.TrimSpace(projectWant) == "" {
				projectWant = projectFlag
			}
			typeWant := rec.Type
			if strings.TrimSpace(typeWant) == "" {
				typeWant = typeFlag
			}
			labels := defaultLabels
			if rec.Labels != nil {
				labels = *rec.Labels
			}
			body := rec.Description
			if strings.TrimSpace(body) == "" {
				body = defaultBody
			}
			attach := defaultAttach
			if rec.Attach != nil {
				attach = *rec.Attach
			}
			priorityWant := rec.Priority
			if strings.TrimSpace(priorityWant) == "" {
				priorityWant = defaultPriority
			}
			parentWant := rec.Parent
			if strings.TrimSpace(parentWant) == "" {
				parentWant = defaultParent
			}
			dueWant := rec.Due
			if strings.TrimSpace(dueWant) == "" {
				dueWant = defaultDue
			}
			fieldRaws := mergeFieldRaws(defaultFields, rec.Fields)
			w, lineSrc := c, src
			if want := strings.TrimSpace(projectWant); want != "" {
				if routed, rerr := origin.ResolveCreateSource(ctx, cfg, db, want); rerr != nil {
					return fmt.Errorf("line %d: %w", lineNo, rerr)
				} else if routed != src {
					nw, werr := writerForAgentWrite(cfg, routed)
					if werr != nil {
						return fmt.Errorf("line %d: %w", lineNo, werr)
					}
					w, lineSrc = nw, routed
				}
			}
			key, extra, err := createOn(ctx, cfg, db, w, lineSrc, projectWant, typeWant, summary, body, priorityWant, parentWant, dueWant, labels, attach, fieldRaws, dryRun)
			if errors.Is(err, errDryRun) {
				continue
			}
			if err != nil {
				if key != "" {
					recordPartialWrite(ctx, cfg, db, lineSrc, key, "create")
				}
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
			recordAgentWrite(ctx, db, key, "create")
			if err := emitBatchLine(ctx, cfg, db, lineSrc, key, summary, asJSON, extra); err != nil {
				return fmt.Errorf("line %d: %w", lineNo, err)
			}
		}
		if err := sc.Err(); err != nil {
			return batchReadError(lineNo+1, err)
		}
		return nil
	})
}

// refuseProjectKeyedSummary is the GDK-594 choke: `gadak create GDK title`
// used to join the project key into the summary. Unquoted multi-word
// summaries ("Fix the flaky gate") stay valid because "Fix" is not the
// uppercase key shape. A quoted summary is one positional. --project set
// means the first word is intentional summary text.
//
// The shape alone is not enough to refuse on (lead 2026-08-24, GDK-594):
// "API timeout on sync", "CLI help is wrong", "SQL join drops rows" all wear
// it, and turning a legitimate filing away costs the user more than filing a
// summary they can edit. So only a key this workspace actually knows is
// refused, and an unreadable workspace fails open.
func refuseProjectKeyedSummary(pos []string, projectFlag string) error {
	if strings.TrimSpace(projectFlag) != "" || len(pos) < 2 {
		return nil
	}
	first := strings.TrimSpace(pos[0])
	if !config.LooksLikeProjectKey(first) {
		return nil
	}
	known := knownProjectKeys()
	if !known[first] {
		return nil
	}
	msg := fmt.Sprintf("gadak create takes a summary, not a project key — %q is a project key here; pass --project %s (or quote the whole summary)", first, first)
	if cfg, err := config.Load(); err == nil && len(cfg.Projects) > 0 {
		msg += "; this workspace: " + strings.Join(cfg.Projects, ", ")
	}
	return fmt.Errorf("%s", msg)
}

// knownProjectKeys is this workspace's own key vocabulary: the configured
// scope, the default project, and whatever the mirror already holds. Opened
// lazily — an argv that is not already key-shaped never pays for it, so
// `gadak create Fix the flaky gate` still touches no database.
func knownProjectKeys() map[string]bool {
	out := map[string]bool{}
	add := func(s string) {
		if k := strings.ToUpper(strings.TrimSpace(s)); k != "" {
			out[k] = true
		}
	}
	if cfg, err := config.Load(); err == nil && cfg != nil {
		for _, p := range cfg.Projects {
			add(p)
		}
		add(cfg.DefaultProject)
	}
	if db, err := openStore(); err == nil {
		defer db.Close()
		if keys, err := mirrorProjectKeys(db); err == nil {
			for _, k := range keys {
				add(k)
			}
		}
	}
	return out
}

// createOne resolves project/type/priority/parent, POSTs the issue, and uploads
// attachments. Attach paths and the parent key shape are validated before any
// Jira call. The caller prints / refreshes.
func refuseSignedCreateLabels(labels []string) error {
	for _, l := range labels {
		if l != "" && (l[0] == '+' || l[0] == '-') {
			return fmt.Errorf("create takes plain label names; +/- add/remove syntax belongs to gadak edit")
		}
	}
	return nil
}

// warnCommaLabel says on stderr when a --label value carries a comma
// (GDK-1245): Jira accepts a comma inside one label name, so `--label
// "a,b"` is the single label "a,b" — not two labels. A warning, not a split
// or a refusal, because the value is legal and the comma may be exactly
// what the user meant; the mistake this catches is shell habit from tools
// that take comma lists. Not in labelFlags.Set: --attach and --field share
// that flag type for values where a comma is ordinary. Create's owner is
// createOne (every source — flag default and batch JSON line — funnels
// there); edit's owner is labelUpdateOps.
func warnCommaLabel(labels []string) {
	for _, l := range labels {
		if strings.Contains(l, ",") {
			fmt.Fprintf(os.Stderr, "warning: label %q holds a comma — Jira stores it as one label; repeat --label for separate labels\n", l)
		}
	}
}

func createOn(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src, projectWant, typeWant, summary, body, priorityWant, parentWant, dueWant string, labels, attach []string, fieldRaws map[string]json.RawMessage, dryRun bool) (string, map[string]any, error) {
	if projRes, err := create.Project(projectWant, cfg); err == nil {
		if err := refuseUnmirroredProject(ctx, db, cfg, projRes.Value); err != nil {
			return "", nil, err
		}
	}
	if src == "linear" {
		return createLinearOne(ctx, cfg, c, projectWant, typeWant, summary, body, priorityWant, parentWant, dueWant, labels, attach, fieldRaws, dryRun)
	}
	return createOne(ctx, cfg, db, c, projectWant, typeWant, summary, body, priorityWant, parentWant, dueWant, labels, attach, fieldRaws, dryRun)
}

// refuseUnmirroredProject is the CLI pre-check matching REST's
// project_not_mirrored gate. Both surfaces delegate the decision to
// Config.ProjectMirrored — the single owner of the empty-list semantics
// (empty is "no explicit scope", not a deny-all: paired workspaces carry no
// local Projects copy, GDK-467; the split was GDK-1034). The post-write
// writeNotMirroredError path stays as the race fallback.
//
// GDK-973: the verdict is config-scope, so the message must be too. "not
// mirrored" sent the diagnosis backwards — a config key stale after an
// upstream rename (config DI, origin D1) made the refusal deny the one key
// the mirror actually holds. When the mirror holds the key's issues, say so
// and hand over the fix; the verdict itself never changes.
func refuseUnmirroredProject(ctx context.Context, db *store.DB, cfg *config.Config, project string) error {
	if cfg.ProjectMirrored(project) {
		return nil
	}
	msg := fmt.Sprintf("project %q is not in the projects config — configured: %s", project, strings.Join(cfg.Projects, ", "))
	// Best-effort enrichment over the caller's session handle (a second open
	// would double any diagnostic the open path prints — GDK-314): a nil db
	// or a failed count keeps the base sentence.
	if db != nil {
		if counts, err := db.ProjectIssueCounts(ctx, syncer.SourceID); err == nil && counts[project] > 0 {
			msg += fmt.Sprintf("; %q is mirrored (%d issues), which the config does not list — a renamed Jira project key? fix with: gadak config set projects '[\"%s\", ...]'",
				project, counts[project], project)
		}
	}
	return fmt.Errorf("%s", msg)
}

func createLinearOne(ctx context.Context, cfg *config.Config, c origin.Writer, projectWant, typeWant, summary, body, priorityWant, parentWant, dueWant string, labels, attach []string, fieldRaws map[string]json.RawMessage, dryRun bool) (string, map[string]any, error) {
	if err := refuseSignedCreateLabels(labels); err != nil {
		return "", nil, err
	}
	if len(labels) > 0 {
		return "", nil, fmt.Errorf("linear: field %q is not supported on create", "labels")
	}
	if len(fieldRaws) > 0 {
		return "", nil, fmt.Errorf("linear: custom fields are not supported on create")
	}
	if len(attach) > 0 {
		if err := validateAttachPaths(attach); err != nil {
			return "", nil, err
		}
	}
	parentKey, err := parseParentKey(parentWant, "create")
	if err != nil {
		return "", nil, err
	}
	if parentKey != "" {
		return "", nil, fmt.Errorf("linear: field %q is not supported on create", "parent")
	}
	due, err := parseDueDate(dueWant, "create")
	if err != nil {
		return "", nil, err
	}
	projRes, err := create.Project(projectWant, cfg)
	if err != nil {
		catalog, cerr := c.CreateMeta(ctx, createMetaScope(cfg))
		if cerr == nil {
			// Same ladder as the Jira path, minus --parent (Linear create
			// refuses it above): the sole catalog project is the paired-
			// workspace default (GDK-1733), then the refusal lists the keys.
			if res, ok := create.SoleCatalogProject(catalog); ok {
				projRes, err = res, nil
			} else {
				err = create.FillNeedProject(err, catalog)
			}
		}
		if err != nil {
			return "", nil, formatCreateError(err)
		}
	}
	meta, err := c.CreateMeta(ctx, []string{projRes.Value})
	if err != nil {
		return "", nil, err
	}
	proj, types, err := create.MetaFor(meta, projRes.Value, cfg)
	if err != nil && create.FormatProjectKeys(meta) == "" {
		if catalog, cerr := c.CreateMeta(ctx, nil); cerr == nil && len(catalog) > 0 {
			proj, types, err = create.MetaFor(catalog, projRes.Value, cfg)
		}
	}
	if err != nil {
		return "", nil, err
	}
	typeRes := create.Resolved{Value: "issue", Source: create.SourceSole}
	if strings.TrimSpace(typeWant) != "" {
		typeRes, err = create.Type(typeWant, types, cfg, projRes.Value)
		if err != nil {
			return "", nil, formatCreateError(err)
		}
	}
	fields := map[string]any{
		"project": map[string]any{"key": proj.Key},
		"summary": summary,
	}
	if strings.TrimSpace(body) != "" {
		// A wiki origin carries the typed characters verbatim (GDK-1637):
		// markers there are literal, not placeholders standing for nodes.
		if err := origin.RefuseBodyPlaceholders(cfg, body); err != nil {
			return "", nil, fmt.Errorf("create: %w", err)
		}
		fields["description"] = origin.BodyValue(cfg, body, jira.Doc(body, nil))
	}
	if p, err := priorityField(ctx, c, priorityWant); err != nil {
		return "", nil, err
	} else if p != nil {
		fields["priority"] = p
	}
	if due != "" {
		fields["duedate"] = due
	}
	return finishCreate(ctx, c, fields, projRes, typeRes, parentKey, attach, dryRun)
}

// finishCreate is the tail createOne and createLinearOne shared by hand
// before it had a name: the dry-run emit (a CLI stdout contract, so one
// owner), the origin create, the --json extra map, and the partial-failure
// attachment upload. parentKey only shapes a parent-rejection hint
// (withParentHint returns the error untouched when it is empty — the Linear
// path refuses --parent long before this point).
func finishCreate(ctx context.Context, c origin.Writer, fields map[string]any, projRes, typeRes create.Resolved, parentKey string, attach []string, dryRun bool) (string, map[string]any, error) {
	if dryRun {
		if err := emitDryRun("create", map[string]any{"fields": fields}); err != nil {
			return "", nil, err
		}
		return "", nil, errDryRun
	}
	key, err := c.CreateIssue(ctx, fields)
	if err != nil {
		return "", nil, withParentHint(ctx, err, parentKey)
	}
	extra := map[string]any{
		// Top-level "key" beside "created.key": the first extractor a script
		// writes is ["key"], and it must find the new issue (GDK-1716).
		"key":     key,
		"created": map[string]string{"key": key},
		"resolved": map[string]any{
			"project":    projRes,
			"issue_type": typeRes,
		},
	}
	if len(attach) > 0 {
		attached, err := uploadAttachPaths(attach, issueUpload(ctx, c, key))
		if err != nil {
			return key, extra, fmt.Errorf("created %s, but %w", key, err)
		}
		extra["attached"] = attached
	}
	return key, extra, nil
}

// priorityField resolves --priority against the origin's catalog into the
// fields["priority"] value both create paths set; nil (leave the field
// unset) when the flag is empty. Refusals keep their CLI flag sentences
// through formatCreateError.
func priorityField(ctx context.Context, c origin.Writer, want string) (any, error) {
	p := strings.TrimSpace(want)
	if p == "" {
		return nil, nil
	}
	list, err := c.PriorityCatalog(ctx)
	if err != nil {
		return nil, err
	}
	id, err := create.Priority(p, list)
	if err != nil {
		return nil, formatCreateError(err)
	}
	return create.PriorityField(id), nil
}

func createOne(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, projectWant, typeWant, summary, body, priorityWant, parentWant, dueWant string, labels, attach []string, fieldRaws map[string]json.RawMessage, dryRun bool) (string, map[string]any, error) {
	if err := refuseSignedCreateLabels(labels); err != nil {
		return "", nil, err
	}
	warnCommaLabel(labels)
	if len(attach) > 0 {
		if err := validateAttachPaths(attach); err != nil {
			return "", nil, err
		}
	}
	parentKey, err := parseParentKey(parentWant, "create")
	if err != nil {
		return "", nil, err
	}
	due, err := parseDueDate(dueWant, "create")
	if err != nil {
		return "", nil, err
	}
	projRes, err := create.Project(projectWant, cfg)
	if err != nil {
		// NeedProjectError is local config ambiguity. CreateMeta is the
		// origin probe so a pairing/dial failure is not relabeled as a
		// missing --project (GDK-453). A reachable origin that still cannot
		// resolve a project keeps the flag sentence, and an empty configured
		// list is filled from createmeta so a paired workspace can print
		// origin keys (GDK-467) without copying home defaults into this
		// profile.
		//
		// Before refusing, two origins of truth can answer the question the
		// flag would: the catalog, when --parent's key already names the
		// project the child must live in (GDK-1620), and a createmeta that
		// offers exactly one createable project (GDK-1733). Both record
		// themselves in resolved.source so --json still says why.
		catalog, cerr := c.CreateMeta(ctx, createMetaScope(cfg))
		if cerr != nil && origin.IsPairingFailure(cerr) {
			return "", nil, cerr
		}
		if cerr == nil {
			if res, ok := create.ParentCatalogProject(parentKey, catalog); ok {
				projRes, err = res, nil
			} else if res, ok := create.SoleCatalogProject(catalog); ok {
				projRes, err = res, nil
			} else {
				err = create.FillNeedProject(err, catalog)
			}
		}
		if err != nil {
			return "", nil, formatCreateError(err)
		}
	}
	meta, err := c.CreateMeta(ctx, []string{projRes.Value})
	if err != nil {
		return "", nil, err
	}
	proj, types, err := create.MetaForWithCatalog(ctx, c, meta, projRes.Value, cfg)
	if err != nil {
		return "", nil, err
	}
	typeRes, err := create.Type(typeWant, types, cfg, projRes.Value)
	if err != nil {
		// One display name over two catalog ids is the admin-duplicated-type
		// shape (GDK-1458). The mirror's own rows for this project are the
		// tiebreaker the catalog lacks: exactly one id in use settles on it.
		if settled, ok := settleAmbiguousTypeByMirror(db, projRes.Value, err); ok {
			typeRes = settled
		} else {
			return "", nil, formatCreateError(err)
		}
	}

	fields := map[string]any{
		"project":   map[string]string{"key": proj.Key},
		"issuetype": map[string]string{"id": typeRes.Value},
		"summary":   summary,
	}
	if strings.TrimSpace(body) != "" {
		// A wiki origin carries the typed characters verbatim (GDK-1637):
		// markers there are literal, not placeholders standing for nodes.
		if err := origin.RefuseBodyPlaceholders(cfg, body); err != nil {
			return "", nil, fmt.Errorf("create: %w", err)
		}
		fields["description"] = origin.BodyValue(cfg, body, jira.Doc(body, nil))
	}
	if len(labels) > 0 {
		fields["labels"] = labels
	}
	if p, err := priorityField(ctx, c, priorityWant); err != nil {
		return "", nil, err
	} else if p != nil {
		fields["priority"] = p
	}
	if parentKey != "" {
		fields["parent"] = map[string]string{"key": parentKey}
	}
	if due != "" {
		fields["duedate"] = due
	}
	if len(fieldRaws) > 0 {
		if err := checkConfiguredAliases(cfg, fieldRaws); err != nil {
			return "", nil, err
		}
		cf, err := origin.AsCreateFieldCatalog(c)
		if err != nil {
			return "", nil, err
		}
		list, err := cf.CreateFields(ctx, proj.Key, typeRes.Value)
		if err != nil {
			return "", nil, err
		}
		custom, err := resolveCreateAliasFields(ctx, c, "", cfg, list, fieldRaws)
		if err != nil {
			return "", nil, err
		}
		for id, v := range custom {
			fields[id] = v
		}
	}

	return finishCreate(ctx, c, fields, projRes, typeRes, parentKey, attach, dryRun)
}

func mergeFieldRaws(base, overlay map[string]json.RawMessage) map[string]json.RawMessage {
	if len(base) == 0 && len(overlay) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

// settleAmbiguousTypeByMirror closes GDK-1458: one display name over two
// catalog ids, but this mirror's rows for that project/name use exactly one
// id — the site's own answer, already recorded. Zero ids in use (a brand-new
// project) or both in use keeps the refusal: the mirror is a witness, never
// a tiebreaker.
func settleAmbiguousTypeByMirror(db *store.DB, project string, err error) (create.Resolved, bool) {
	var amb *create.AmbiguousTypeError
	if db == nil || !errors.As(err, &amb) {
		return create.Resolved{}, false
	}
	rows, qerr := db.Query(`SELECT issue_type_id, COUNT(*) AS uses
		FROM issues WHERE project_key = ? AND issue_type = ? AND issue_type_id != ''
		GROUP BY issue_type_id`, project, amb.Want)
	if qerr != nil {
		return create.Resolved{}, false
	}
	defer rows.Close()
	var id string
	var uses, distinct int
	for rows.Next() {
		if serr := rows.Scan(&id, &uses); serr != nil {
			return create.Resolved{}, false
		}
		distinct++
	}
	if rerr := rows.Err(); rerr != nil || distinct != 1 {
		return create.Resolved{}, false
	}
	fmt.Fprintf(os.Stderr, "gadak: issue type %q matches %s; using id %s — the only one this mirror's %s rows use\n",
		amb.Want, create.FormatTypes(amb.Hits), id, project)
	return create.Resolved{Value: id, Source: create.SourceMirror}, true
}

// formatCreateError turns shared Need* catalogue data into the CLI flag +
// catalog sentences. The shared package must not compose those flags itself.
func formatCreateError(err error) error {
	var np *create.NeedProjectError
	if errors.As(err, &np) {
		if len(np.Configured) == 0 {
			return fmt.Errorf("pass --project")
		}
		return fmt.Errorf("pass --project, configured: %s", strings.Join(np.Configured, ", "))
	}
	var nt *create.NeedTypeError
	if errors.As(err, &nt) {
		// The config escape belongs in the refusal: a paired workspace has no
		// recorded type default, and paying --type on every create is exactly
		// the friction that made the workspace hard to script (GDK-1593 pt 2).
		return fmt.Errorf("pass --type, available: %s — or set a workspace default: gadak config set defaultIssueTypeId <id>", create.FormatTypes(nt.Available))
	}
	var npri *create.NeedPriorityError
	if errors.As(err, &npri) {
		return fmt.Errorf("pass --priority, available: %s", create.FormatTypes(npri.Available))
	}
	return err
}

// createMetaScope is the createmeta projectKeys filter: the profile list
// when set, otherwise empty so the origin returns every createable project
// (paired workspaces have no local Projects copy — GDK-467).
func createMetaScope(cfg *config.Config) []string {
	if cfg == nil || len(cfg.Projects) == 0 {
		return nil
	}
	return cfg.Projects
}

// emitBatchLine refreshes the new key the same way emitAfterWrite does.
// Text is KEY<tab>summary (batch contract); --json reuses emitAfterWrite.
func emitBatchLine(ctx context.Context, cfg *config.Config, db *store.DB, src, key, summary string, asJSON bool, extra map[string]any) error {
	if asJSON {
		err := emitAfterWrite(ctx, cfg, db, src, key, true, extra)
		var missed writeNotMirroredError
		if errors.As(err, &missed) {
			fmt.Fprintf(os.Stderr, "warning: %s\n", missed.Error())
			body := map[string]any{"key": key, "created": map[string]string{"key": key}}
			if att, ok := extra["attached"]; ok {
				body["attached"] = att
			}
			if res, ok := extra["resolved"]; ok {
				body["resolved"] = res
			}
			return json.NewEncoder(os.Stdout).Encode(body)
		}
		return err
	}
	if err := syncer.RefreshIssue(ctx, cfg, db, key, src); err != nil {
		warnWriteAppliedMirrorStale(key, err)
		fmt.Printf("%s\t%s\n", key, summary)
		return nil
	}
	lites, err := lookup(db, []string{key})
	if err != nil {
		return err
	}
	if len(lites) == 0 {
		fmt.Fprintf(os.Stderr, "warning: %s\n", writeNotMirroredError{Key: key}.Error())
		fmt.Printf("%s\t%s\n", key, summary)
		return nil
	}
	fmt.Printf("%s\t%s\n", lites[0].IssueKey, lites[0].Summary)
	return nil
}

// parseParentKey accepts a Jira issue key (ABC-123). Empty means omitted.
// The wording matches gadak_show issue (internal/mcp/tools.go).
// parseDueDate accepts a calendar date YYYY-MM-DD. Empty means omitted.
// Callers that accept the clear sentinel (`none`) must branch before this.
func parseDueDate(raw, cmd string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if !fields.DateOnlyLiteral(s) {
		return "", fmt.Errorf("gadak %s --due %q is not a date (want YYYY-MM-DD)", cmd, raw)
	}
	return s, nil
}

func parseParentKey(raw, cmd string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	if !looksLikeIssueKey(raw) {
		return "", fmt.Errorf("gadak %s --parent %q is not a Jira key (want ABC-123)", cmd, raw)
	}
	return fields.CanonicalKey(raw), nil
}

// withParentHint is the CLI adapter over internal/parenthint, the single
// owner shared with REST. The CLI opens its own read-only handle (gadak
// sql's openReadOnly); REST passes the server's existing *store.DB.
func withParentHint(_ context.Context, err error, parentKey string) error {
	if err == nil || parentKey == "" || !parenthint.Rejection(err) {
		return err
	}
	db, openErr := openReadOnly()
	if openErr != nil {
		return err
	}
	defer db.Close()
	return parenthint.Wrap(err, parentKey, db)
}
