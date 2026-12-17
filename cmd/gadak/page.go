package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/confluence"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
	syncer "github.com/midagedev/gadak/internal/sync"
)

// cmdPage is the wiki surface: mirror reads (get, list) and writes
// through the owning origin (GDK-380) — connected Confluence or the in-process
// issuetap — via origin.Wiki, never the mirror.
func cmdPage(args []string) error {
	if len(args) == 0 || wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", nil))
		return nil
	}
	switch args[0] {
	case "get":
		return cmdPageGet(args[1:])
	case "list":
		return cmdPageList(args[1:])
	case "create":
		return cmdPageCreate(args[1:])
	case "edit":
		return cmdPageEdit(args[1:])
	case "comment":
		return cmdPageComment(args[1:])
	case "attach":
		return cmdPageAttach(args[1:])
	default:
		return fmt.Errorf("page: unknown subcommand %q (try `gadak page get|list|create|edit|comment|attach`)", args[0])
	}
}

// cmdPageGet reads one page from the local mirror — the read-side sibling of
// the write verbs. Same shape as `gadak issue KEY`: no origin
// call, the detail document comes from the store, and the text form follows
// printIssue's rhythm so a session that knows one knows the other.
//
// --storage (GDK-1303) prints the body's storage document — the raw ADF the
// origin handed the mirror, verbatim — and nothing else, so it can be piped
// to a file. That file is what `page edit --storage-file` takes back whole:
// the lossless round trip for bodies whose formatting markdown cannot carry
// (panels, layouts, embeds). The mirror's copy is a sync-time snapshot; an
// edit built on it should pin --version from the same read, exactly like any
// other replace.
func cmdPageGet(args []string) error {
	fs := newFlagSet("page get")
	asJSON := fs.Bool("json", false, "emit JSON (the page detail document)")
	storage := fs.Bool("storage", false, "print the raw storage (ADF) document only — the verbatim body `page edit --storage-file` replaces; lossless round trip")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", fs))
		return nil
	}
	rest, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("page get: exactly one page id (usage: gadak page get <ID> [--json|--storage]; ids: gadak page list)")
	}
	if *storage && *asJSON {
		return fmt.Errorf("page get: --storage already prints only the storage document — pick one of --storage, --json")
	}
	db, err := openStore()
	if err != nil {
		return err
	}
	defer db.Close()
	warnIfStale(db)
	p, err := db.PageDetail(context.Background(), rest[0])
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("no page %s in the mirror — check the id, or list them: gadak page list", rest[0])
	}
	if *storage {
		body := strings.TrimSpace(string(p.BodyADF))
		if body == "" {
			return fmt.Errorf("page get: %s holds no storage body in the mirror — it was created empty or synced without one", rest[0])
		}
		fmt.Println(body)
		return nil
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(p)
	}
	printPage(*p)
	return nil
}

// printPage is the text form of a page detail: kv header, the body as an
// indented section, then comments — printIssue's shapes, with the GDK-1020
// empty markers so an absent section is an answer, not a truncation.
func printPage(p store.PageDetail) {
	fmt.Printf("%s\t%s\n", p.Key, p.Title)
	kv := func(label, value string) {
		if value != "" {
			fmt.Printf("%-13s %s\n", label, value)
		}
	}
	if p.SpaceName != "" {
		kv("space", fmt.Sprintf("%s (%s)", p.SpaceKey, p.SpaceName))
	} else {
		kv("space", p.SpaceKey)
	}
	if p.Version > 0 {
		kv("version", fmt.Sprintf("%d", p.Version))
	}
	kv("updated", p.UpdatedAt)
	if len(p.Labels) > 0 {
		kv("labels", strings.Join(p.Labels, ", "))
	}
	// The markdown source, placeholders included (GDK-1394/1396): what this
	// prints is what `page edit -m -` takes back.
	if body := strings.TrimSpace(p.BodyMD); body != "" {
		fmt.Printf("\nbody\n%s\n", indent(body))
	} else {
		fmt.Printf("\nbody (none)\n")
	}
	if len(p.Comments) > 0 {
		fmt.Printf("\ncomments (%d)\n", len(p.Comments))
		for _, c := range p.Comments {
			fmt.Printf("  %s  %s\n%s\n", c.CreatedAt, c.Author, indent(strings.TrimSpace(c.BodyText)))
		}
	} else {
		fmt.Printf("\ncomments (0)\n")
	}
}

// cmdPageList answers "which id do I pass to page get/edit/comment"
// — mirrored pages newest first, list.go's shape: openReadOnly so a typo
// cannot write, writeSQLQuery for the shared --json/--csv/--no-header rows.
func cmdPageList(args []string) error {
	fs := newFlagSet("page list")
	space := fs.String("space", "", "only pages in this space key")
	limit := fs.Int("limit", defaultListLimit, "maximum rows to list")
	asJSON := fs.Bool("json", false, "emit one JSON object per row")
	asCSV := fs.Bool("csv", false, "emit CSV with a header row")
	noHeader := fs.Bool("no-header", false, "omit the TSV/CSV header row (no-op with --json)")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", fs))
		return nil
	}
	rest, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return fmt.Errorf("page list: unexpected argument %q (usage: gadak page list [--space K] [--limit N] [--json|--csv|--no-header])", rest[0])
	}
	if *limit <= 0 {
		return fmt.Errorf("page list: --limit must be 1 or more")
	}
	db, err := openReadOnly()
	if err != nil {
		return err
	}
	defer db.Close()
	warnIfStale(db)
	var n int
	if err := db.QueryRow("select count(*)" + pageListWhere(*space)).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		// views-list stance (GDK-1020): one parenthesized, tab-free stdout
		// line instead of a bare header — but only for the TSV form; --json
		// and --csv keep their zero-row stream contracts (no objects, or the
		// header row alone) because those are parsed, not read.
		if !*asJSON && !*asCSV {
			fmt.Println("(no pages in the mirror — sync first, or create one: gadak page create --space K --title T -m TEXT)")
		}
		return nil
	}
	q := "select it.key as id, p.space_key as space, it.title, it.updated_at as updated_at" +
		pageListWhere(*space) + fmt.Sprintf(" order by it.updated_at desc limit %d", *limit)
	return writeSQLQuery(db, q, sqlOutput{JSON: *asJSON, CSV: *asCSV, NoHeader: *noHeader})
}

// pageListWhere is the shared filter of the count and the row query so the
// empty-state check and the listing can never disagree. Space matching is
// case-insensitive like the space catalog lookup in formatPageSpaceError —
// keys are uppercase by convention, and a wrong case returning zero rows
// silently is the display-name trap in miniature.
func pageListWhere(space string) string {
	q := " from pages p join items it on it.id = p.item_id where it.kind = 'page'"
	if s := strings.TrimSpace(space); s != "" {
		q += " and p.space_key = " + sqlLiteral(s) + " collate nocase"
	}
	return q
}

// sqlLiteral quotes s as a SQLite string literal. Values here come from CLI
// arguments (--space) and similar user input, so the quoting is not optional.
func sqlLiteral(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// errNoPageCredential is the empty-home refusal the page write verbs share
// (GDK-943): a workspace with no origin cannot edit pages. Sentence owner
// is config.ErrNotConfigured; the addendum is the wiki's, because a page
// write that cannot reach an origin is not a local edit. A workspace whose
// origin exists but lacks site+email+token keeps origin.Wiki's
// errNeedCredential instead.
var errNoPageCredential = config.NotConfiguredWith("wiki pages go to the origin, not to the mirror")

func cmdPageCreate(args []string) error {
	fs := newFlagSet("page create")
	space := fs.String("space", "", "space key (required)")
	title := fs.String("title", "", "page title (required)")
	parent := fs.String("parent", "", "parent page id (omitted = space root)")
	text := fs.String("m", "", "body as markdown; `-` reads stdin")
	adfFile := fs.String("adf-file", "", "body as an ADF JSON document file; wins over -m")
	docFile := fs.String("doc-file", "", "older name of --adf-file, still accepted")
	asJSON := fs.Bool("json", false, "emit JSON")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", fs))
		return nil
	}
	rest, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 0 {
		return fmt.Errorf("page create: unexpected argument %q (usage: gadak page create --space KEY --title T [-m <text|->|--adf-file F] [--parent ID])", rest[0])
	}
	if err := foldDocFileAlias("page create", adfFile, *docFile); err != nil {
		return err
	}
	if *space == "" || *title == "" {
		return fmt.Errorf("page create: --space and --title are required")
	}
	warnWorkspaceIfEnv()
	body := *text
	if body == "-" {
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		body = string(buf)
	}
	doc := ""
	if *adfFile != "" {
		b, err := os.ReadFile(*adfFile)
		if err != nil {
			return err
		}
		if !json.Valid(b) {
			return fmt.Errorf("page create: %s is not valid JSON (an ADF document)", *adfFile)
		}
		doc = string(b)
	}
	if doc == "" {
		if err := adf.RefusePlaceholders(body); err != nil {
			return fmt.Errorf("page create: %w", err)
		}
		doc = string(jira.Doc(body, nil))
	}

	created, detail, mirrorStale, err := createPageViaOrigin("page create", *space, *title, doc, *parent)
	if err != nil {
		return err
	}
	if mirrorStale {
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"id":           created.ID,
				"mirror_stale": true,
			})
		}
		fmt.Printf("%s\t%s\n", created.ID, created.Title)
		return nil
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"page": detail})
	}
	fmt.Printf("%s\t%s\n", created.ID, created.Title)
	return nil
}

// createPageViaOrigin is the one page-create write path every verb shares
// (page create, memory add): config → origin.Wiki → CreatePage → the
// mirror refresh from that same origin. Sharing the function is what keeps
// memory add from drifting into a second write path. verb is the ledger
// name (GDK-1440) — the row local.agent_writes gets, keyed by the new page
// id. The returned detail is the refreshed mirror row (nil when
// mirrorStale — there may be no row to read). mirrorStale means the write
// applied at the origin but the refresh did not land; the warning is
// already on stderr by then.
func createPageViaOrigin(verb, space, title, adfBody, parent string) (created confluence.Page, detail *store.PageDetail, mirrorStale bool, err error) {
	cfg, err := config.Load()
	if err != nil {
		return confluence.Page{}, nil, false, err
	}
	if !cfg.HasOrigin() {
		return confluence.Page{}, nil, false, errNoPageCredential
	}
	wc, err := origin.Wiki(cfg)
	if err != nil {
		return confluence.Page{}, nil, false, err
	}
	ctx := context.Background()
	created, err = wc.CreatePage(ctx, space, title, adfBody, parent)
	if err != nil {
		return confluence.Page{}, nil, false, formatPageSpaceError(ctx, wc, space, err)
	}
	db, err := openStore()
	if err != nil {
		return created, nil, false, err
	}
	defer db.Close()
	recordAgentWrite(ctx, db, created.ID, verb)
	if err := syncer.RefreshPage(ctx, cfg, db, created.ID); err != nil {
		warnWriteAppliedMirrorStale(created.ID, err)
		return created, nil, true, nil
	}
	detail, err = db.PageDetail(ctx, created.ID)
	if err != nil {
		return created, nil, false, err
	}
	return created, detail, false, nil
}

// formatPageSpaceError replaces a missing-space 400 JSON dump with the
// same catalog sentence --type uses (GDK-467). A space that is in the
// catalog keeps the origin error (the 400 is then about something else).
func formatPageSpaceError(ctx context.Context, wc *confluence.Client, space string, err error) error {
	if wc == nil || err == nil {
		return err
	}
	spaces, serr := wc.Spaces(ctx)
	if serr != nil {
		return err
	}
	want := strings.TrimSpace(space)
	keys := make([]string, 0, len(spaces))
	found := false
	for _, s := range spaces {
		k := strings.TrimSpace(s.Key)
		if k == "" {
			continue
		}
		keys = append(keys, k)
		if strings.EqualFold(k, want) {
			found = true
		}
	}
	if found || len(keys) == 0 {
		return err
	}
	return fmt.Errorf("no space matching %q — available: %s", space, strings.Join(keys, ", "))
}

func cmdPageComment(args []string) error {
	fs := newFlagSet("page comment")
	text := fs.String("m", "", "comment body as markdown; `-` reads stdin")
	adfFile := fs.String("adf-file", "", "comment body as an ADF JSON document file; wins over -m")
	docFile := fs.String("doc-file", "", "older name of --adf-file, still accepted")
	asJSON := fs.Bool("json", false, "emit JSON")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", fs))
		return nil
	}
	rest, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if err := foldDocFileAlias("page comment", adfFile, *docFile); err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("page comment: exactly one page id (usage: gadak page comment <ID> -m <text|-> | --adf-file F)")
	}
	id := rest[0]
	body := *text
	if body == "-" {
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		body = string(buf)
	}
	doc := ""
	if *adfFile != "" {
		b, err := os.ReadFile(*adfFile)
		if err != nil {
			return err
		}
		if !json.Valid(b) {
			return fmt.Errorf("page comment: %s is not valid JSON (an ADF document)", *adfFile)
		}
		doc = string(b)
	}
	if doc == "" {
		if body == "" {
			return fmt.Errorf("page comment: nothing to post — pass -m or --adf-file")
		}
		if err := adf.RefusePlaceholders(body); err != nil {
			return fmt.Errorf("page comment: %w", err)
		}
		doc = string(jira.Doc(body, nil))
	}
	warnWorkspaceIfEnv()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.HasOrigin() {
		return errNoPageCredential
	}
	wc, err := origin.Wiki(cfg)
	if err != nil {
		return err
	}
	ctx := context.Background()
	cm, err := wc.AddPageComment(ctx, id, doc)
	if err != nil {
		return err
	}

	db, err := openStore()
	if err != nil {
		return err
	}
	defer db.Close()
	recordAgentWrite(ctx, db, id, "page comment")
	if err := syncer.RefreshPage(ctx, cfg, db, id); err != nil {
		warnWriteAppliedMirrorStale(id, err)
		if *asJSON {
			return json.NewEncoder(os.Stdout).Encode(map[string]any{
				"comment":      cm,
				"mirror_stale": true,
			})
		}
		fmt.Printf("%s\tcomment %s added\n", id, cm.ID)
		return nil
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"comment": cm})
	}
	fmt.Printf("%s\tcomment %s added\n", id, cm.ID)
	return nil
}

func cmdPageEdit(args []string) error {
	fs := newFlagSet("page edit")
	title := fs.String("title", "", "new page title (omitted = keep)")
	text := fs.String("m", "", "new body as markdown; `-` reads stdin. REPLACES the whole body; refused when the page holds formatting markdown cannot carry unless --force (use --adf-file to keep it)")
	appendBody := fs.Bool("append", false, "append -m's paragraphs to the current body instead of replacing it (keeps formatting, works on rich pages)")
	adfFile := fs.String("adf-file", "", "new body as an ADF JSON document file; wins over -m")
	storageFile := fs.String("storage-file", "", "new body as the storage document `page get --storage` prints; REPLACES the whole body verbatim (the lossless round trip); wins over -m")
	version := fs.Int("version", 0, "base version for optimistic lock (the mirror's pages.version); omit to last-write-wins from origin HEAD")
	force := fs.Bool("force", false, "replace a rich page with -m anyway")
	asJSON := fs.Bool("json", false, "emit JSON")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", fs))
		return nil
	}
	rest, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("page edit: exactly one page id (usage: gadak page edit <ID> [--title T] [-m <text|-> [--append]|--adf-file F|--storage-file F] [--version N] [--force])")
	}
	id := rest[0]
	body := *text
	if body == "-" {
		buf, err := io.ReadAll(os.Stdin)
		if err != nil {
			return err
		}
		body = string(buf)
	}
	if *adfFile != "" && *storageFile != "" {
		return fmt.Errorf("page edit: --adf-file and --storage-file both replace the whole body — pick one")
	}
	var fileADF string
	replaceFlag := *adfFile
	if *storageFile != "" {
		replaceFlag = *storageFile
	}
	if replaceFlag != "" {
		b, err := os.ReadFile(replaceFlag)
		if err != nil {
			return err
		}
		if !json.Valid(b) {
			return fmt.Errorf("page edit: %s is not valid JSON (an ADF document)", replaceFlag)
		}
		fileADF = string(b)
	}
	if *title == "" && body == "" && fileADF == "" {
		return fmt.Errorf("page edit: nothing to change — pass --title, -m, --adf-file, or --storage-file")
	}
	if *appendBody && fileADF != "" {
		return fmt.Errorf("page edit: --append takes -m text and --adf-file replaces the whole body — pick one")
	}
	if *appendBody && body == "" {
		return fmt.Errorf("page edit: --append needs -m (the paragraphs to append)")
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.HasOrigin() {
		return errNoPageCredential
	}
	wc, err := origin.Wiki(cfg)
	if err != nil {
		return err
	}
	ctx := context.Background()
	cur, err := wc.Page(ctx, id)
	if err != nil {
		return err
	}
	newTitle := cur.Title
	if *title != "" {
		newTitle = *title
	}
	newADF := ""
	if cur.Body.AtlasDocFormat != nil {
		newADF = cur.Body.AtlasDocFormat.Value
	}
	switch {
	case fileADF != "":
		newADF = fileADF
	case body != "" && *appendBody:
		merged, aerr := appendParagraphs(newADF, body)
		if aerr != nil {
			return aerr
		}
		newADF = merged
	case body != "":
		doc, dropped, err := bodyFromMarkdown(body, newADF, *force)
		if err != nil {
			return fmt.Errorf("page edit: %w", err)
		}
		if len(dropped) > 0 {
			fmt.Fprintf(os.Stderr, "page edit %s: dropped %s\n", id, describeKept(dropped))
		}
		newADF = doc
	}
	next := cur.Version.Number + 1
	if *version > 0 {
		next = *version + 1
	}
	if _, err := wc.UpdatePage(ctx, id, newTitle, newADF, next); err != nil {
		return err
	}

	db, err := openStore()
	if err != nil {
		return err
	}
	defer db.Close()
	recordAgentWrite(ctx, db, id, "page edit")
	if err := syncer.RefreshPage(ctx, cfg, db, id); err != nil {
		warnWriteAppliedMirrorStale(id, err)
		detail, _ := db.PageDetail(ctx, id)
		if *asJSON {
			body := map[string]any{"id": id, "mirror_stale": true}
			if detail != nil {
				body["page"] = detail
			}
			return json.NewEncoder(os.Stdout).Encode(body)
		}
		if detail != nil {
			fmt.Printf("%s\t%s\n", id, detail.Title)
		} else {
			fmt.Printf("%s edited (row not in the mirrored spaces)\n", id)
		}
		return nil
	}
	detail, err := db.PageDetail(ctx, id)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"page": detail})
	}
	if detail != nil {
		fmt.Printf("%s\t%s\n", id, detail.Title)
	} else {
		fmt.Printf("%s edited (row not in the mirrored spaces)\n", id)
	}
	return nil
}

// appendParagraphs grafts the note's paragraphs (jira.Doc's one-paragraph-
// per-line shape) onto the end of the current ADF body. Append is not a
// replace: a rich page keeps its headings, lists, and marks — that is the
// whole point of --append, and why it needs no --force. A current body
// that does not parse is refused, never guessed at (--adf-file can still
// replace it whole).
func appendParagraphs(curADF, text string) (string, error) {
	doc := map[string]any{"type": "doc", "version": 1}
	if strings.TrimSpace(curADF) != "" {
		if err := json.Unmarshal([]byte(curADF), &doc); err != nil || doc == nil {
			return "", fmt.Errorf("page edit: --append can't read the current body as ADF — replace it whole with --adf-file, or -m --force")
		}
	}
	content, _ := doc["content"].([]any)
	var add struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := adf.RefusePlaceholders(text); err != nil {
		return "", err
	}
	// jira.Doc always emits a valid document; the unmarshal is a guard, not
	// a reachable branch.
	if err := json.Unmarshal([]byte(string(jira.Doc(text, nil))), &add); err != nil {
		return "", err
	}
	for _, raw := range add.Content {
		var node any
		if err := json.Unmarshal(raw, &node); err != nil {
			return "", err
		}
		content = append(content, node)
	}
	doc["content"] = content
	out, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// bodyFromMarkdown is a page's `-m` body as ADF (GDK-1396): the current
// body's preserved nodes go back where the text's placeholders stand; a text
// with no placeholders over a body that has preserved nodes is the whole-
// body replace that is refused without --force.
func bodyFromMarkdown(text, current string, force bool) (string, []adf.Kept, error) {
	if len(adf.Preserved(json.RawMessage(current))) == 0 {
		if adf.HasPlaceholders(text) {
			return "", nil, fmt.Errorf("the text carries placeholders but the current body has no preserved nodes — drop the markers")
		}
		return string(jira.Doc(text, nil)), nil, nil
	}
	if !adf.HasPlaceholders(text) {
		if !force {
			return "", nil, fmt.Errorf("-m replaces the whole body and would drop this page's formatting; `gadak page get` prints it with placeholders — keep the markers, pass --adf-file, or --force to replace it")
		}
		return string(jira.Doc(text, nil)), nil, nil
	}
	doc, dropped, err := adf.FromMarkdownWith(text, json.RawMessage(current))
	if err != nil {
		return "", nil, err
	}
	return string(doc), dropped, nil
}

// foldDocFileAlias folds the older --doc-file spelling into --adf-file
// (GDK-2066). page create and page comment shipped --doc-file while page
// edit, issue edit and issue comment take --adf-file, and the page help
// taught --adf-file for all three — so `page create --adf-file` was refused
// by a binary whose own help suggested it. Both names stay accepted; giving
// both with different files is refused rather than picking one.
func foldDocFileAlias(verb string, adfFile *string, docFile string) error {
	if docFile == "" {
		return nil
	}
	if *adfFile != "" && *adfFile != docFile {
		return fmt.Errorf("%s: --adf-file and --doc-file name the same input — pass one", verb)
	}
	*adfFile = docFile
	return nil
}
