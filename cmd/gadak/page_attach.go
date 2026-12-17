package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	syncer "github.com/midagedev/gadak/internal/sync"
)

const pageAttachUsage = "usage: gadak page attach <ID> <file>... [--json]"

// isPageID reports whether s is shaped like a wiki page id. An issue key
// always carries a letter, so the two cannot be confused.
func isPageID(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// cmdPageAttach uploads files to a Confluence page, then re-reads the page
// (GDK-2065). The built-in wiki has no attachment route, so it is refused
// here by origin type rather than by the 501 it would answer.
func cmdPageAttach(args []string) error {
	fs := newFlagSet("page attach")
	asJSON := fs.Bool("json", false, "emit JSON")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("page", fs))
		return nil
	}
	pos, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usageError("page", pageAttachUsage)
	}
	id, paths := pos[0], pos[1:]
	if !isPageID(id) {
		return fmt.Errorf("page attach: %q is not a page id — `gadak page list` prints them; files go on an issue with `gadak attach <KEY> <file>...`", id)
	}
	if err := validateAttachPaths(paths); err != nil {
		return err
	}
	warnWorkspaceIfEnv()

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if !cfg.HasOrigin() {
		return errNoPageCredential
	}
	if cfg.OriginType() == config.OriginGadak {
		return fmt.Errorf("page attach: the built-in tracker's wiki does not hold files — attach them to an issue with `gadak attach <KEY> <file>...`")
	}
	wc, err := origin.Wiki(cfg)
	if err != nil {
		return err
	}
	db, err := openStore()
	if err != nil {
		return err
	}
	defer db.Close()

	ctx := context.Background()
	attached, uploadErr := uploadAttachPaths(paths, func(name string, file io.Reader) ([]attachedFile, error) {
		atts, err := wc.UploadAttachment(ctx, id, name, file)
		out := make([]attachedFile, 0, len(atts))
		for _, a := range atts {
			out = append(out, attachedFile{ID: a.ID, Filename: a.Title})
		}
		return out, err
	})
	if len(attached) == 0 {
		return uploadErr
	}
	// Some files landed even when a later one failed: the mirror follows what
	// the page holds now.
	recordAgentWrite(ctx, db, id, "page attach")
	doc := map[string]any{"page": id, "attached": attached}
	if err := syncer.RefreshPage(ctx, cfg, db, id); err != nil {
		warnWriteAppliedMirrorStale(id, err)
		doc["mirror_stale"] = true
	}
	if uploadErr != nil {
		return uploadErr
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(doc)
	}
	for _, a := range attached {
		fmt.Printf("%s\t+ %s\n", id, a.Filename)
	}
	return nil
}
