package server

import (
	"encoding/json"
	"github.com/midagedev/gadak/internal/config"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newServerJira is a Data Center stand-in under a context path: Bearer only,
// REST v2 only, and a serverInfo that says what it is.
func newServerJira(t *testing.T, token string) *httptest.Server {
	t.Helper()
	f := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/jira/rest/api/2/myself":
			_, _ = w.Write([]byte(`{"name":"dana","key":"JIRAUSER10000","displayName":"Dana Whitfield"}`))
		case "/jira/rest/api/2/serverInfo":
			_, _ = w.Write([]byte(`{"deploymentType":"Server","version":"10.3.1"}`))
		case "/jira/rest/api/2/project":
			_, _ = w.Write([]byte(`[{"key":"OPS","name":"Operations","projectTypeKey":"business"},{"key":"NMB","name":"Nimbus","projectTypeKey":"software"}]`))
		default:
			// Includes /project/search, which Server reads as a project key.
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// GDK-1828: the app connects a self-hosted Jira with a base URL and a token,
// and the stored workspace is the one `gadak init --server` writes.
func TestConnectSelfHostedJira(t *testing.T) {
	_, h, home := onboarding(t)
	dc := newServerJira(t, "pat-1")

	for _, tc := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"no token", `{"site":"` + dc.URL + `/jira","server":true}`, 400, "token_required"},
		{"wrong token", `{"site":"` + dc.URL + `/jira","server":true,"api_token":"nope"}`, 401, "credential_rejected_server"},
	} {
		rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/", tc.body)
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: %d %s, want %d %s", tc.name, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}

	rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+dc.URL+`/jira/","server":true,"api_token":"pat-1"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "pat-1") ||
		!strings.Contains(rec.Body.String(), `"server":true`) || !strings.Contains(rec.Body.String(), "Dana Whitfield") {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
	saved := savedConfig(t, home)
	if saved["kind"] != "jira-server" || saved["site"] != dc.URL+"/jira" || saved["token"] != "pat-1" {
		t.Fatalf("stored kind %v site %v", saved["kind"], saved["site"])
	}
	if e, _ := saved["email"].(string); e != "" {
		t.Fatalf("a self-hosted workspace stored an email: %q", e)
	}
	if e := saved["tokenExpiresAt"]; e != nil {
		t.Fatalf("an unstated expiry was invented for a self-hosted token: %v", e)
	}

	// Step 2 of the same wizard.
	rec = send(t, h, http.MethodGet, apiBase+"projects/available/", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `[{"key":"NMB"`) || !strings.Contains(rec.Body.String(), `"OPS"`) {
		t.Fatalf("projects: %d %s", rec.Code, rec.Body.String())
	}
}

// The same workspace's token is replaced from Settings. This answered
// email_and_token_required for every self-hosted workspace.
func TestReplaceSelfHostedToken(t *testing.T) {
	_, h, home := onboarding(t)
	dc := newServerJira(t, "pat-1")
	if rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+dc.URL+`/jira","server":true,"api_token":"pat-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
	if rec := send(t, h, http.MethodPut, apiBase+"credential/", `{"api_token":"typo"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a rejected token: %d %s", rec.Code, rec.Body.String())
	}
	rec := send(t, h, http.MethodPut, apiBase+"credential/", `{"api_token":"pat-1","token_expires_at":"2027-03-01"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body.String())
	}
	saved := savedConfig(t, home)
	if saved["kind"] != "jira-server" || saved["tokenExpiresAt"] != "2027-03-01T00:00:00.000Z" {
		t.Fatalf("stored kind %v expires %v", saved["kind"], saved["tokenExpiresAt"])
	}
}

// The wrong door names the right one instead of blaming the token.
func TestConnectNamesTheOtherDeployment(t *testing.T) {
	_, h, _ := onboarding(t)
	for _, tc := range []struct{ deployment, body, code string }{
		{"Server", `"jira_email":"d@example.com","api_token":"t"`, "site_is_server"},
		{"Cloud", `"server":true,"api_token":"t"`, "site_is_cloud"},
	} {
		f := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/serverInfo") {
				_, _ = w.Write([]byte(`{"deploymentType":"` + tc.deployment + `"}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(f.Close)
		rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/", `{"site":"`+f.URL+`",`+tc.body+`}`)
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"`+tc.code+`"`) {
			t.Errorf("%s: %d %s, want 409 %s", tc.deployment, rec.Code, rec.Body.String(), tc.code)
		}
	}
}

// With no email the account id is who you are. An empty string read as nobody,
// and My Issues asked a connected workspace for a credential.
func TestMeOnSelfHostedJiraIsTheAccount(t *testing.T) {
	_, h, _ := onboarding(t)
	dc := newServerJira(t, "pat-1")
	if rec := send(t, h, http.MethodPut, apiBase+"onboarding/connect/",
		`{"site":"`+dc.URL+`/jira","server":true,"api_token":"pat-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
	rec := send(t, h, http.MethodGet, "/api/v1/auth/me/", "")
	var me struct {
		Email     *string `json:"email"`
		AccountID *string `json:"account_id"`
		Name      string  `json:"name"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.Email != nil || me.AccountID == nil || *me.AccountID == "" || me.Name != "Dana Whitfield" {
		t.Errorf("auth/me = %s", rec.Body.String())
	}
}

// A workspace connected before the user id was stored gets it on the first
// auth/me, and keeps it.
func TestMeBackfillsAnOlderSelfHostedWorkspace(t *testing.T) {
	t.Setenv("GADAK_HOME", t.TempDir())
	db, cfg := fixture(t)
	dc := newServerJira(t, "pat-1")
	cfg.Kind, cfg.Site, cfg.Email, cfg.Token, cfg.AccountID = config.OriginJiraServer, dc.URL+"/jira", "", "pat-1", ""
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	h := New(db, cfg)
	rec := send(t, h, http.MethodGet, "/api/v1/auth/me/", "")
	if !strings.Contains(rec.Body.String(), `"account_id":"dana"`) {
		t.Fatalf("auth/me = %s", rec.Body.String())
	}
	saved, err := config.LoadFor("")
	if err != nil || saved.AccountID != "dana" || saved.TokenOwner != "Dana Whitfield" {
		t.Fatalf("saved = %+v, %v", saved, err)
	}
}
