package workspace

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/midagedev/gadak/internal/config"
)

const spaBody = "the app"

// noticeRegistry is a registry over one workspace. pending stands in for the
// size and version of its cache file; opening it reports on started and then
// waits for release.
func noticeRegistry(t *testing.T, pending func() bool) (h http.Handler, reg *Registry, started chan struct{}, release func()) {
	t.Helper()
	setupHome(t)
	seedProfile(t, "alpha", &config.Config{Site: "http://127.0.0.1:1"})
	reg = New()
	started = make(chan struct{}, 8)
	hold := make(chan struct{})
	release = sync.OnceFunc(func() { close(hold) })
	realPending := rewritePending
	rewritePending = func(string) bool { return pending() }
	testBeforeConstruct = func(string) {
		started <- struct{}{}
		<-hold
	}
	t.Cleanup(func() {
		release()
		reg.Close()
		testBeforeConstruct = nil
		rewritePending = realPending
	})
	spa := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, spaBody) })
	return reg.Handler(spa, "test"), reg, started, release
}

func page(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/w/alpha/", nil)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() { h.ServeHTTP(rec, req); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the page load waits for the cache to be reorganised")
	}
	return rec
}

func isNotice(rec *httptest.ResponseRecorder) bool {
	return rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "location.reload()")
}

// Switching to a workspace whose cache is reorganised once answers at once
// with the notice, and the same page is the app when that is done (GDK-2110).
func TestPageLoadDuringReorganisationAnswersTheNotice(t *testing.T) {
	h, reg, started, release := noticeRegistry(t, func() bool { return true })
	for i := 0; i < 3; i++ {
		if rec := page(t, h); !isNotice(rec) {
			t.Fatalf("load %d: %d %q, want the notice", i, rec.Code, rec.Body.String())
		}
	}
	<-started
	if n := len(started); n != 0 {
		t.Fatalf("the cache was opened %d more times", n)
	}
	release()
	if _, err := reg.Get("alpha"); err != nil {
		t.Fatal(err)
	}
	if rec := page(t, h); rec.Body.String() != spaBody {
		t.Fatalf("after the open: %d %q, want the app", rec.Code, rec.Body.String())
	}
}

// Background sync opens workspaces too. A page that arrives while it holds
// the open gets the notice, also once the file already carries the new
// version and only the compaction is left.
func TestPageLoadDuringABackgroundOpenAnswersTheNotice(t *testing.T) {
	var asked atomic.Int32
	h, reg, started, release := noticeRegistry(t, func() bool { return asked.Add(1) == 1 })
	opened := make(chan error, 1)
	go func() { _, err := reg.Get("alpha"); opened <- err }()
	<-started
	if rec := page(t, h); !isNotice(rec) {
		t.Fatalf("%d %q, want the notice", rec.Code, rec.Body.String())
	}
	release()
	if err := <-opened; err != nil {
		t.Fatal(err)
	}
	if rec := page(t, h); rec.Body.String() != spaBody {
		t.Fatalf("after the open: %d %q, want the app", rec.Code, rec.Body.String())
	}
}

// A cache that cannot be opened must not say "reorganising" for ever.
func TestFailedReorganisationIsReported(t *testing.T) {
	h, reg, started, release := noticeRegistry(t, func() bool { return true })
	path, err := config.DBPathFor("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := page(t, h); !isNotice(rec) {
		t.Fatalf("%d %q, want the notice", rec.Code, rec.Body.String())
	}
	<-started
	release()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		reg.mu.Lock()
		failed := reg.rewriteFailed["alpha"]
		reg.mu.Unlock()
		if failed {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the failure was not recorded")
		}
	}
	if rec := page(t, h); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("after a failed open: %d %q, want 503", rec.Code, rec.Body.String())
	}
}
