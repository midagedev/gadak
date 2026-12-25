package main

import (
	"context"
	"fmt"
	"github.com/midagedev/gadak/internal/fields"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/origin"
	"github.com/midagedev/gadak/internal/store"
)

const attachUsage = "usage: gadak attach <KEY> <file>... [--json] | gadak attach get <KEY> <filename|id> [--out DIR]"

// attachedFile is the JSON/extra row emitAfterWrite carries as "attached".
type attachedFile struct {
	ID       string `json:"id"`
	Filename string `json:"filename"`
}

// attachPartialError is a mid-list upload failure. The writes that landed
// already happened; the caller must not retry them.
type attachPartialError struct {
	landed    []string
	failed    string
	remaining []string
	err       error
}

func (e *attachPartialError) Error() string {
	not := append([]string{e.failed}, e.remaining...)
	if len(e.landed) == 0 {
		return fmt.Sprintf("attaching %s failed: %v", e.failed, e.err)
	}
	return fmt.Sprintf("attaching %s failed: %v (landed: %s; not attached: %s)",
		e.failed, e.err, strings.Join(e.landed, ", "), strings.Join(not, ", "))
}

func (e *attachPartialError) Unwrap() error { return e.err }

func cmdAttach(args []string) error {
	// Reading is a subcommand of the same verb, routed before this
	// command's flags parse — `get`'s flags (--out, --force) are unknown
	// here and would die as mistyped flags before any subcommand check ran.
	// The precedent is workspace_cmd.go's `rm`. No issue key is "get", so
	// `attach KEY file...` is untouched.
	if len(args) > 0 && args[0] == "get" {
		return cmdAttachGet(args[1:])
	}
	fs := newFlagSet("attach")
	asJSON := fs.Bool("json", false, "emit JSON")
	if wantsHelp(args) {
		fmt.Fprint(os.Stdout, formatHelp("attach", fs))
		return nil
	}
	pos, err := parseAround(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 2 {
		return usageError("attach", attachUsage)
	}
	if isPageID(pos[0]) {
		return fmt.Errorf("attach: %s is a wiki page id, not an issue key — use `gadak page attach %s <file>...`", pos[0], pos[0])
	}
	key := fields.CanonicalKey(pos[0])
	paths := pos[1:]
	if err := validateAttachPaths(paths); err != nil {
		return err
	}
	return withKeyWriteSession(key, func(ctx context.Context, cfg *config.Config, db *store.DB, c origin.Writer, src string) error {
		attached, err := uploadAttachPaths(paths, issueUpload(ctx, c, key))
		if err != nil {
			if len(attached) > 0 {
				recordPartialWrite(ctx, cfg, db, src, key, "attach")
			}
			return err
		}
		recordAgentWrite(ctx, db, key, "attach")
		if err := emitAfterWrite(ctx, cfg, db, src, key, *asJSON, map[string]any{"attached": attached}); err != nil {
			return err
		}
		if !*asJSON {
			for _, a := range attached {
				fmt.Printf("  + %s\n", a.Filename)
			}
		}
		return nil
	})
}

// validateAttachPaths checks every path exists and is a regular file (Stat
// follows a symlink) before any upload starts.
func validateAttachPaths(paths []string) error {
	var errs []string
	for _, p := range paths {
		fi, err := os.Stat(p)
		switch {
		case err != nil:
			errs = append(errs, err.Error())
		case !fi.Mode().IsRegular():
			errs = append(errs, fmt.Sprintf("%s: not a regular file", p))
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return fmt.Errorf("cannot attach: %s", strings.Join(errs, "; "))
}

func issueUpload(ctx context.Context, c origin.Writer, key string) func(string, io.Reader) ([]attachedFile, error) {
	return func(name string, file io.Reader) ([]attachedFile, error) {
		atts, err := c.Upload(ctx, key, name, file)
		out := make([]attachedFile, 0, len(atts))
		for _, a := range atts {
			out = append(out, attachedFile{ID: a.ID, Filename: a.Filename})
		}
		return out, err
	}
}

// uploadAttachPaths sends each file through upload in order, streaming it from
// the open path. An issue and a wiki page differ only in that function.
func uploadAttachPaths(paths []string, upload func(name string, file io.Reader) ([]attachedFile, error)) ([]attachedFile, error) {
	attached := make([]attachedFile, 0, len(paths))
	landed := make([]string, 0, len(paths))
	for i, path := range paths {
		file, err := os.Open(path)
		if err != nil {
			return attached, &attachPartialError{
				landed: landed, failed: path, remaining: append([]string{}, paths[i+1:]...), err: err,
			}
		}
		atts, err := upload(filepath.Base(path), file)
		_ = file.Close()
		if err != nil {
			return attached, &attachPartialError{
				landed: landed, failed: path, remaining: append([]string{}, paths[i+1:]...), err: err,
			}
		}
		for _, a := range atts {
			name := a.Filename
			if name == "" {
				name = filepath.Base(path)
			}
			attached = append(attached, attachedFile{ID: a.ID, Filename: name})
			landed = append(landed, name)
		}
	}
	return attached, nil
}
