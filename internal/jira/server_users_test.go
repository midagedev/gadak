package jira

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GDK-2166: a Jira Server names a user by name, not accountId, in every write
// that carries fields. The custom user field is the sibling of the assignee.
func TestUserFieldsFollowTheDeployment(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		_, _ = w.Write([]byte(`{"key":"NMB-1"}`))
	}))
	defer srv.Close()
	for _, tc := range []struct {
		c          *Client
		want, none string
	}{
		{NewServer(srv.URL, "tok"), `{"name":"dana"}`, "accountId"},
		{New(srv.URL, "a@example.com", "tok"), `{"accountId":"dana"}`, `"name"`},
	} {
		fields := func() map[string]any {
			return map[string]any{
				"assignee":          map[string]string{"accountId": "dana"},
				"customfield_10007": map[string]any{"accountId": "dana"},
				"customfield_10008": nil,
			}
		}
		for name, write := range map[string]func() error{
			"create": func() error { _, err := tc.c.CreateIssue(context.Background(), fields()); return err },
			"update": func() error { return tc.c.UpdateFields(context.Background(), "NMB-1", fields()) },
			"edit":   func() error { return tc.c.EditIssue(context.Background(), "NMB-1", fields(), nil) },
		} {
			if err := write(); err != nil {
				t.Fatal(err)
			}
			if strings.Count(body, tc.want) != 2 || strings.Contains(body, tc.none) || !strings.Contains(body, `"customfield_10008":null`) {
				t.Errorf("%s: sent %s, want both users as %s", name, body, tc.want)
			}
		}
	}
}
