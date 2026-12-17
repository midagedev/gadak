package originbind

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/midagedev/gadak/internal/config"
)

// SiteBoundError is returned when a connected workspace is asked to bind a
// different site. Issue keys are not globally unique; changing origin means
// a new workspace (package comment). Error() is the CLI/HTTP sentence.
type SiteBoundError struct {
	Bound string
}

func (e *SiteBoundError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("this workspace is bound to %s — create a new workspace: gadak --workspace <name> init", e.Bound)
}

// CanonicalSite is the compare key for site rebind: scheme + host, no path,
// no trailing slash. Scheme-less input is treated as https, matching
// internal/server.normalizeSite.
func CanonicalSite(raw string) string {
	v := strings.TrimRight(strings.TrimSpace(raw), "/")
	if v == "" {
		return ""
	}
	if !strings.Contains(v, "://") {
		v = "https://" + v
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// ServerBase normalizes a self-hosted Jira's base URL: CanonicalSite, plus the
// path. A Data Center instance is often served under one (https://host/jira),
// and dropping it asks whatever else lives on that host.
func ServerBase(raw string) string {
	site := CanonicalSite(raw)
	if site == "" {
		return ""
	}
	v := strings.TrimSpace(raw)
	if !strings.Contains(v, "://") {
		v = "https://" + v
	}
	u, err := url.Parse(v)
	if err != nil {
		return ""
	}
	return site + strings.TrimRight(u.Path, "/")
}

// SettleServerBase follows an http:// address to where the server sends it, so
// the workspace is bound to the address that takes writes. It asks without a
// credential, stays on the same host name, and returns base on any doubt.
func SettleServerBase(ctx context.Context, base string) string {
	if !strings.HasPrefix(base, "http://") {
		return base
	}
	const probe = "/rest/api/2/serverInfo"
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+probe, nil)
	if err != nil {
		return base
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return base
	}
	res.Body.Close()
	final := *res.Request.URL
	final.RawQuery, final.Fragment = "", ""
	settled, ok := strings.CutSuffix(final.String(), probe)
	if !ok || final.Hostname() != req.URL.Hostname() {
		return base
	}
	return settled
}

// RefuseSiteRebind stops a connected init / onboarding connect from silently
// re-pointing a workspace at a different site. Empty cfg.Site is first bind
// (or built-in/paired with no site) and is allowed. Same site after
// CanonicalSite is token rotation and is allowed. A self-hosted Jira is named
// by its path too: https://host/jira-prod and https://host/jira-test are two
// trackers with the same keys.
func RefuseSiteRebind(cfg *config.Config, newSite string) error {
	if cfg == nil {
		return nil
	}
	canon := CanonicalSite
	if cfg.OriginType() == config.OriginJiraServer {
		canon = ServerBase
	}
	bound := canon(cfg.Site)
	if bound == "" {
		return nil
	}
	next := canon(newSite)
	if next == "" {
		return nil
	}
	if bound != next {
		return &SiteBoundError{Bound: bound}
	}
	return nil
}
