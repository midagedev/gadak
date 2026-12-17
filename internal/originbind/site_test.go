package originbind

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/midagedev/gadak/internal/config"
)

func TestRefuseSiteRebindAllowsFirstBindAndSameSite(t *testing.T) {
	if err := RefuseSiteRebind(nil, "https://a.example"); err != nil {
		t.Fatalf("nil cfg: %v", err)
	}
	empty := &config.Config{}
	if err := RefuseSiteRebind(empty, "https://a.example"); err != nil {
		t.Fatalf("unbound workspace: %v", err)
	}
	bound := &config.Config{Site: "https://a.example/"}
	if err := RefuseSiteRebind(bound, "https://a.example"); err != nil {
		t.Fatalf("same site (slash/normalize): %v", err)
	}
	if err := RefuseSiteRebind(bound, "a.example"); err != nil {
		t.Fatalf("same site (scheme-less): %v", err)
	}
}

func TestRefuseSiteRebindNamesBoundSite(t *testing.T) {
	bound := &config.Config{Site: "https://old.example"}
	err := RefuseSiteRebind(bound, "https://new.example")
	if err == nil {
		t.Fatal("different site must be refused")
	}
	var refused *SiteBoundError
	if !errors.As(err, &refused) {
		t.Fatalf("err type %T, want *SiteBoundError", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, "https://old.example") {
		t.Fatalf("bound site missing from %q", msg)
	}
	if !strings.Contains(msg, "gadak --workspace") || !strings.Contains(msg, "init") {
		t.Fatalf("want create-a-new-workspace sentence, got %q", msg)
	}
}

// Two Jiras on one host are two trackers with the same keys.
func TestRefuseSiteRebindReadsAServerPath(t *testing.T) {
	bound := &config.Config{Kind: config.OriginJiraServer, Site: "https://h.example/jira-prod"}
	if err := RefuseSiteRebind(bound, "https://h.example/jira-prod/"); err != nil {
		t.Errorf("same site: %v", err)
	}
	if err := RefuseSiteRebind(bound, "https://h.example/jira-test"); err == nil {
		t.Error("another Jira on the same host was accepted")
	}
}

func TestSettleServerBaseFollowsTheRedirect(t *testing.T) {
	mux := http.NewServeMux()
	var auth string
	mux.HandleFunc("/old/rest/api/2/serverInfo", func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		http.Redirect(w, r, "/jira/rest/api/2/serverInfo", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/jira/rest/api/2/serverInfo", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "", http.StatusUnauthorized) })
	mux.HandleFunc("/away/rest/api/2/serverInfo", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/login", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	for in, want := range map[string]string{
		srv.URL + "/old":     srv.URL + "/jira",
		srv.URL + "/jira":    srv.URL + "/jira",
		srv.URL + "/away":    srv.URL + "/away", // a login page is not an address
		"https://h.example/": "https://h.example/",
		"http://127.0.0.1:1": "http://127.0.0.1:1",
	} {
		if got := SettleServerBase(context.Background(), in); got != want {
			t.Errorf("SettleServerBase(%q) = %q, want %q", in, got, want)
		}
	}
	if auth != "" {
		t.Error("the probe carried a credential")
	}
}
