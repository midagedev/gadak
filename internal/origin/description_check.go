package origin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/midagedev/gadak/internal/adf"
	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/store"
)

// The description save's preflight (GDK-2159), the sibling of the assign
// one (assign_check.go): the body on the origin is read right before the
// write and compared with the one the person started from, because the cache
// they read may be older than somebody else's edit. Text is compared, not
// JSON — both sides go through adf.Present, the function the detail answers
// with, so two reads that spell one document differently are equal.
// The server's description route and `gadak edit` both decide here.

// DescriptionVerdict is what the preflight decided.
type DescriptionVerdict int

const (
	// DescriptionWrite sends the save.
	DescriptionWrite DescriptionVerdict = iota
	// DescriptionSame: the origin already holds this text, nothing to send.
	DescriptionSame
	// DescriptionChanged: the origin's text is not the one the save started
	// from. The caller refuses (CLI exit 75, REST 409 description_changed).
	DescriptionChanged
)

// DescriptionCheck is the verdict and the body it was reached on.
type DescriptionCheck struct {
	Verdict DescriptionVerdict
	// Raw is the origin's body now — what a draft's placeholders resolve
	// against. Empty on Linear, whose body is Source itself.
	Raw json.RawMessage
	// Source is that body as an editor opens it.
	Source string
}

// CheckDescription reads key's description at the origin and judges a save
// of next against it. base is the text the editor was opened with, as
// description_md came; nil compares with the cache's copy instead. A row the
// cache does not have, with no base, leaves nothing to compare and writes.
func CheckDescription(ctx context.Context, cfg *config.Config, db *store.DB, src, key string, base *string, next string, force bool) (DescriptionCheck, error) {
	raw, text, found, err := currentDescription(ctx, cfg, src, key)
	if err != nil {
		return DescriptionCheck{}, err
	}
	if !found {
		// The write that follows is the authority on whether the issue exists.
		return DescriptionCheck{Verdict: DescriptionWrite}, nil
	}
	cur := DescriptionCheck{Raw: raw, Source: descriptionSource(cfg, src, raw, text)}
	// Spaces before the first line are an indent (GDK-2157), so an edit of
	// those alone is still something to send.
	if sameDescription(cur.Source, next) && indent(cur.Source) == indent(next) {
		cur.Verdict = DescriptionSame
		return cur, nil
	}
	if force {
		return cur, nil
	}
	seen, known := "", base != nil
	if known {
		seen = *base
	}
	d, err := db.DetailWithDialect(ctx, key, BodyDialect(cfg))
	switch {
	case err == nil:
		// body_text also carries the body-role custom fields, and it is what
		// the detail falls back to without a document: a base that is the
		// cache's own copy stands for the cached description alone.
		if base == nil || sameDescription(*base, d.DescriptionMD) {
			seen, known = descriptionSource(cfg, src, d.DescriptionADF, d.DescriptionText), true
		}
	case !errors.Is(err, store.ErrNotFound):
		return DescriptionCheck{}, err
	}
	if known && !sameDescription(seen, cur.Source) {
		cur.Verdict = DescriptionChanged
	}
	return cur, nil
}

// SentDescriptionSource is how a body just sent reads back in an editor: the
// base of the next save, before the detail has been read again.
func SentDescriptionSource(cfg *config.Config, src string, doc json.RawMessage) string {
	return descriptionSource(cfg, src, doc, adf.Markdown(doc))
}

// descriptionSource presents one description. text is the body on Linear,
// which has no document.
func descriptionSource(cfg *config.Config, src string, raw json.RawMessage, text string) string {
	if src == "linear" {
		return text
	}
	return adf.Present(raw, adf.PlainText(raw), BodyDialect(cfg)).Source
}

// sameDescription ignores what no one can see: the whitespace around the
// body, which a save trims, and the line endings a textarea rewrites.
func sameDescription(a, b string) bool {
	norm := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return norm(a) == norm(b)
}

func indent(s string) string { return s[:len(s)-len(strings.TrimLeft(s, " \t"))] }

// currentDescription reads key's description as the origin holds it right
// now — never the cache, which is stale by definition while a write is being
// decided, and never search, whose index lags a write on Cloud. On Linear
// the body is text; everywhere else it is raw.
func currentDescription(ctx context.Context, cfg *config.Config, src, key string) (raw json.RawMessage, text string, found bool, err error) {
	if src == "linear" {
		lc, err := Linear(cfg)
		if err != nil {
			return nil, "", false, err
		}
		iss, err := lc.Issue(ctx, key)
		if err != nil {
			return nil, "", false, err
		}
		return nil, iss.Description, true, nil
	}
	c, err := Client(cfg)
	if err != nil {
		return nil, "", false, err
	}
	iss, err := c.Issue(ctx, key, []string{"description"})
	var apiErr *jira.APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	return iss.Fields.Description, "", true, nil
}
