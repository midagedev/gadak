package sync

import (
	"context"
	"encoding/json"

	"github.com/midagedev/gadak/internal/config"
	"github.com/midagedev/gadak/internal/jira"
	"github.com/midagedev/gadak/internal/jql"
	"github.com/midagedev/gadak/internal/store"
)

// importFilters pulls the account's owned and starred Jira filters and
// compiles each JQL into a ViewConfig. Failure is logged and the previous
// rows stay — a filter-list 500 must not undo a finished issue pass.
func importFilters(ctx context.Context, c *jira.Client, cfg *config.Config, db *store.DB, opts Options) {
	filters, err := c.MyFilters(ctx)
	if err != nil {
		opts.logf("filters: skipped (%v)", err)
		return
	}
	out := make([]store.SourceQuery, 0, len(filters))
	for _, f := range filters {
		q := store.SourceQuery{
			ID:         SourceID + ":" + f.ID,
			SourceID:   SourceID,
			ExternalID: f.ID,
			Name:       f.Name,
			QueryText:  f.JQL,
			Favourite:  f.Favourite,
			Owner:      f.Owner,
		}
		q.Config, q.Applied, q.Unsupported = compileFilter(ctx, db, f.JQL, IdentityFromConfig(cfg))
		out = append(out, q)
	}
	if err := db.ReplaceSourceQueries(ctx, SourceID, out); err != nil {
		opts.logf("filters: store failed (%v)", err)
		return
	}
	// The which-tracker question (GDK-1793's audit): a paired workspace's
	// filters come from the serve's issuetap, so the "from Jira" attribution
	// stays off it exactly as for a locally held one.
	if cfg == nil || cfg.OriginType() != config.OriginGadak {
		opts.logf("filters: %d from Jira", len(out))
	}
}

// IdentityFromConfig is the JQL identity (email / account id) cfg carries —
// the "me" of currentUser() wherever JQL is compiled (GDK-619). The person is
// config.ResolveWhoAmI's; the built-in tracker writes an actor's slug where the
// others write an account id, so only there the slug stands in for one.
func IdentityFromConfig(cfg *config.Config) jql.Identity {
	if cfg == nil {
		return jql.Identity{}
	}
	who := config.ResolveWhoAmI(cfg)
	me := jql.Identity{Email: who.Email, AccountID: who.AccountID}
	if me.AccountID == "" && cfg.OriginType() == config.OriginGadak {
		me.AccountID = who.ActorSlug
	}
	return me
}

func compileFilter(ctx context.Context, db *store.DB, jqlText string, me jql.Identity) (json.RawMessage, []string, []string) {
	parsed := jql.Parse(jqlText, jql.Opts{Email: me.Email, AccountID: me.AccountID})
	if parsed.Error != "" {
		return emptyViewConfig(), nil, []string{parsed.Message}
	}
	if err := db.ResolveJQL(ctx, &parsed, me); err != nil {
		return emptyViewConfig(), nil, []string{err.Error()}
	}
	type display struct {
		GroupBy string `json:"group_by"`
		Sort    string `json:"sort,omitempty"`
		Dir     string `json:"dir,omitempty"`
	}
	d := display{GroupBy: "status_category"}
	if parsed.Display.Sort != "" {
		d.Sort = parsed.Display.Sort
		d.Dir = parsed.Display.Dir
	}
	body, err := json.Marshal(struct {
		Filters jql.Filter `json:"filters"`
		Display display    `json:"display"`
	}{Filters: parsed.Filters, Display: d})
	if err != nil {
		return emptyViewConfig(), parsed.Applied, parsed.Unsupported
	}
	return body, parsed.Applied, parsed.Unsupported
}

func emptyViewConfig() json.RawMessage {
	return json.RawMessage(`{"filters":{},"display":{"group_by":"status_category"}}`)
}
