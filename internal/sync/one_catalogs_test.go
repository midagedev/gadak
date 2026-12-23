package sync

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/jira"
)

// TestSyncIssueReadsCatalogsSideBySide: the three catalog reads behind every
// write do not wait for each other (GDK-937). Each is held until all three
// have arrived, so reading them in a row times out at the gate.
func TestSyncIssueReadsCatalogsSideBySide(t *testing.T) {
	site := newSite(t, "en")
	var waiting gosync.WaitGroup
	waiting.Add(3)
	all := make(chan struct{})
	go func() { waiting.Wait(); close(all) }()
	srv := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/status", "/rest/api/3/priority", "/rest/api/3/field":
			waiting.Done()
			select {
			case <-all:
			case <-time.After(3 * time.Second):
				http.Error(w, "read alone", http.StatusBadRequest)
				return
			}
		}
		site.ServeHTTP(w, r)
	})))
	t.Cleanup(srv.Close)
	c := jira.New(srv.URL, "someone@example.com", "secret-token")
	c.Retries, c.Backoff = 1, 0
	db := newMirror(t)
	if err := SyncIssue(context.Background(), testConfig(), db.DB, "NMB-1", Options{Client: c}); err != nil {
		t.Fatal(err)
	}
	if n := lagRows(t, db, "NMB-1"); n != 1 {
		t.Errorf("rows = %d, want 1", n)
	}
}

// TestSyncIssueCatalogFailureNamesItself: one catalog failing cancels the
// other reads, and what comes back is that failure, not the cancellation.
func TestSyncIssueCatalogFailureNamesItself(t *testing.T) {
	site := newSite(t, "en")
	srv := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/api/3/priority":
			http.Error(w, `{"errorMessages":["no priorities for you"]}`, http.StatusForbidden)
			return
		case "/rest/api/3/status":
			select {
			case <-r.Context().Done():
			case <-time.After(3 * time.Second):
			}
		}
		site.ServeHTTP(w, r)
	})))
	t.Cleanup(srv.Close)
	c := jira.New(srv.URL, "someone@example.com", "secret-token")
	c.Retries, c.Backoff = 1, 0
	start := time.Now()
	err := SyncIssue(context.Background(), testConfig(), newMirror(t).DB, "NMB-1", Options{Client: c})
	if err == nil || !strings.Contains(err.Error(), "/priority/search?") || !strings.Contains(err.Error(), "jira: credential rejected") {
		t.Fatalf("err = %v, want the priority catalog's refusal", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v: the status read was not cancelled", d)
	}
}
