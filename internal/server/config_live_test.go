package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/midagedev/gadak/internal/cloudtest"
	"github.com/midagedev/gadak/internal/config"
)

// storedWorkspace is a server over a config.json, the way serve runs, plus a
// function that changes the file the way another process does.
func storedWorkspace(t *testing.T, site string) (http.Handler, func(func(*config.Config))) {
	t.Helper()
	t.Setenv("GADAK_HOME", t.TempDir())
	db, _ := fixture(t)
	first, err := config.LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	first.Site, first.Email, first.Token = site, "hc@example.com", "first-token"
	first.Projects = []string{"NMB"}
	if err := first.Save(); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	return New(db, cfg), func(change func(*config.Config)) {
		t.Helper()
		other, err := config.LoadFor("")
		if err != nil {
			t.Fatal(err)
		}
		change(other)
		if err := other.Save(); err != nil {
			t.Fatal(err)
		}
	}
}

func stored(t *testing.T) *config.Config {
	t.Helper()
	c, err := config.LoadFor("")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// GDK-2189: every writer of the server saved the document it had read at
// start, so a token replaced on the command line came back as the old one.
func TestServerWritesKeepWhatAnotherProcessChanged(t *testing.T) {
	jiraServer := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"accountId":"acc-hc","displayName":"Kim"}`))
	})))
	t.Cleanup(jiraServer.Close)
	shell := func(c *config.Config) {
		c.Token = "second-token"
		c.SprintIntervalSec = 321
		c.DefaultProject = "FROM-CLI"
	}
	for name, write := range map[string]func(t *testing.T, h http.Handler) *httptest.ResponseRecorder{
		"settings": func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return send(t, h, http.MethodPut, apiBase+"settings/", `{"projects":["NMB"],"staleThresholdHours":7}`)
		},
		"credential": func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return send(t, h, http.MethodPut, apiBase+"credential/", `{"jira_email":"hc@example.com","api_token":"second-token"}`)
		},
		"connect": func(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
			return send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
				`{"site":"`+jiraServer.URL+`","jira_email":"hc@example.com","api_token":"second-token"}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, elsewhere := storedWorkspace(t, jiraServer.URL)
			elsewhere(shell)
			if rec := write(t, h); rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			got := stored(t)
			if got.Token != "second-token" || got.SprintIntervalSec != 321 || got.DefaultProject != "FROM-CLI" {
				t.Fatalf("the change made elsewhere is gone: token kept=%v sprint=%d defaultProject=%q",
					got.Token == "second-token", got.SprintIntervalSec, got.DefaultProject)
			}
		})
	}
}

// GDK-2189: a running server answered from the configuration it started with.
func TestRunningServerUsesTheConfigurationOnDisk(t *testing.T) {
	var auth atomic.Value
	auth.Store("")
	jiraServer := httptest.NewServer(cloudtest.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"values":[],"isLast":true}`))
	})))
	t.Cleanup(jiraServer.Close)
	h, elsewhere := storedWorkspace(t, jiraServer.URL)

	ask := func() string {
		t.Helper()
		if rec := get(t, h, apiBase+"projects/available/", nil); rec.Code != http.StatusOK {
			t.Fatalf("projects: %d %s", rec.Code, rec.Body.String())
		}
		return auth.Load().(string)
	}
	before := ask()
	elsewhere(func(c *config.Config) { c.Token = "second-token"; c.StaleThresholdHours = 99 })
	if after := ask(); after == before {
		t.Fatal("the next request still carries the replaced token")
	}
	var doc struct {
		Stale int `json:"staleThresholdHours"`
	}
	rec := get(t, h, apiBase+"settings/", nil)
	if err := json.NewDecoder(bytes.NewReader(rec.Body.Bytes())).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Stale != 99 {
		t.Fatalf("staleThresholdHours = %d, want the 99 on disk", doc.Stale)
	}
}
