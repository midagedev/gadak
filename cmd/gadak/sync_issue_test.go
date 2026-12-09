package main

import (
	"errors"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
)

// Both refusals return before any origin call, so the test needs no site.
func TestSyncIssueRefusesWithoutSite(t *testing.T) {
	meHome(t)
	_, err := capture(t, func() error { return cmdSync([]string{"--issue", "PROJ-123"}) })
	if !errors.Is(err, config.ErrNotConfigured) {
		t.Fatalf("sync --issue on an unconfigured workspace = %v, want ErrNotConfigured", err)
	}
}

func TestSyncIssueRefusesPassFlags(t *testing.T) {
	meHome(t)
	for _, extra := range [][]string{{"--full"}, {"--watch"}, {"--if-stale", "1m"}, {"--source", "jira"}} {
		args := append([]string{"--issue", "PROJ-123"}, extra...)
		_, err := capture(t, func() error { return cmdSync(args) })
		if err == nil || !strings.Contains(err.Error(), "--issue cannot be combined") {
			t.Errorf("sync %v = %v, want the --issue combination refusal", args, err)
		}
	}
}
